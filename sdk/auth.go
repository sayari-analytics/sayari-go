package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/auth"
	"github.com/sayari-analytics/sayari-go/generated/go/client"
)

const (
	refreshLeadTime     = time.Hour
	minRefreshDelay     = 10 * time.Second
	refreshRetryDelay   = time.Minute
	tokenRequestTimeout = 30 * time.Second
)

var ErrEmptyAccessToken = errors.New("auth endpoint returned an empty access token")

type Connection struct {
	*client.Client
	id      string
	secret  string
	baseURL string

	tokens       *tokenStore
	tokenTimeout time.Duration
	after        func(time.Duration) <-chan time.Time
}

type tokenStore struct {
	mu     sync.RWMutex
	token  string
	issued map[string]struct{}
}

func newTokenStore(token string) *tokenStore {
	s := &tokenStore{}
	s.set(token)
	return s
}

func (s *tokenStore) set(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.issued == nil {
		s.issued = make(map[string]struct{})
	}
	s.token = token
	s.issued[token] = struct{}{}
}

func (s *tokenStore) wasIssued(token string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.issued[token]
	return ok
}

func (s *tokenStore) current() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.token
}

type authorizer struct {
	base   core.HTTPClient
	tokens *tokenStore
}

func (a *authorizer) Do(req *http.Request) (*http.Response, error) {
	// Client headers carry an issued token for bare option.WithHTTPClient requests, so only a value this connection never issued is explicit.
	if header := req.Header.Get("Authorization"); header != "" && !a.tokens.wasIssued(header) {
		return a.base.Do(req)
	}
	authed := req.Clone(req.Context())
	authed.Header.Set("Authorization", a.tokens.current())
	return a.base.Do(authed)
}

type ReplayRefusedError struct {
	Method         string
	Path           string
	PreviousStatus int
}

func (e *ReplayRefusedError) Error() string {
	return fmt.Sprintf("not retrying %s %s: the previous attempt returned %d and may already have been applied", e.Method, e.Path, e.PreviousStatus)
}

func (e *ReplayRefusedError) Unwrap() error {
	return core.NewAPIError(e.PreviousStatus, nil)
}

var readOnlyPOSTPaths = []string{
	"/oauth/token",
	"/v1/resolution",
	"/v1/search/entity",
	"/v1/search/record",
	"/v1/trade/search/shipments",
	"/v1/trade/search/suppliers",
	"/v1/trade/search/buyers",
}

func replaySafe(req *http.Request, previousStatus int) bool {
	if previousStatus == http.StatusTooManyRequests {
		return true
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	case http.MethodPost:
		for _, path := range readOnlyPOSTPaths {
			if strings.HasSuffix(req.URL.Path, path) {
				return true
			}
		}
	}
	return false
}

type sentBody struct {
	status int
}

func (*sentBody) Read([]byte) (int, error) { return 0, io.EOF }

func (*sentBody) Close() error { return nil }

// replayingClient gives each attempt a fresh body because the generated retrier re-sends the same *http.Request, whose body is already drained.
type replayingClient struct {
	base core.HTTPClient
}

func (r *replayingClient) Do(req *http.Request) (*http.Response, error) {
	if req.Body == nil || req.Body == http.NoBody || req.GetBody == nil {
		return r.base.Do(req)
	}
	if previous, retried := req.Body.(*sentBody); retried && !replaySafe(req, previous.status) {
		return nil, &ReplayRefusedError{Method: req.Method, Path: req.URL.Path, PreviousStatus: previous.status}
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	replay := req.Clone(req.Context())
	replay.Body = body
	resp, err := r.base.Do(replay)
	if err != nil {
		return nil, err
	}
	req.Body = &sentBody{status: resp.StatusCode}
	return resp, nil
}

func authorizedTransport(base core.HTTPClient, tokens *tokenStore) core.HTTPClient {
	return &replayingClient{base: &authorizer{base: base, tokens: tokens}}
}

// WithHTTPClient sends one request through client with the connection's current token; a bare option.WithHTTPClient sends the token current when the client was last rebuilt.
func (c *Connection) WithHTTPClient(client core.HTTPClient) option.RequestOption {
	return option.WithHTTPClient(authorizedTransport(client, c.tokens))
}

// Connect generates a connection to the production Sayari API
func Connect(id, secret string) (*Connection, error) {
	return ConnectTo(id, secret, sayari.Environments.Production)
}

// ConnectTo generates a connection to the specified instance of the Sayari API
func ConnectTo(id, secret, baseURL string) (*Connection, error) {
	return connect(id, secret, baseURL, time.After, tokenRequestTimeout)
}

func connect(id, secret, baseURL string, after func(time.Duration) <-chan time.Time, tokenTimeout time.Duration) (*Connection, error) {
	// Connect to auth endpoint and get a token
	tokenResponse, err := getToken(id, secret, baseURL, tokenTimeout)
	if err != nil {
		return nil, err
	}

	tokens := newTokenStore(tokenResponse.AccessToken)
	connection := &Connection{
		Client:       newAPIClient(baseURL, tokenResponse.AccessToken, tokens),
		id:           id,
		secret:       secret,
		baseURL:      baseURL,
		tokens:       tokens,
		tokenTimeout: tokenTimeout,
		after:        after,
	}

	// Maintain the token
	go connection.maintainToken(tokenResponse.ExpiresIn)

	return connection, nil
}

func newAPIClient(baseURL, token string, tokens *tokenStore) *client.Client {
	return client.NewClient(
		option.WithHTTPHeader(map[string][]string{
			"Authorization":      {token},
			"X-Fern-Language":    {"Go"},
			"X-Fern-SDK-Version": {"0.0.1"},
		}),
		option.WithBaseURL(baseURL),
		option.WithHTTPClient(authorizedTransport(http.DefaultClient, tokens)),
	)
}

func getToken(id, secret, baseURL string, timeout time.Duration) (*sayari.AuthResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	authClient := auth.NewClient(
		option.WithBaseURL(baseURL),
		option.WithHTTPClient(&replayingClient{base: http.DefaultClient}),
	)
	tokenResponse, err := authClient.GetToken(ctx, &sayari.GetToken{
		ClientId:     id,
		ClientSecret: secret,
	})
	if err != nil {
		return nil, err
	}
	if tokenResponse == nil || tokenResponse.AccessToken == "" {
		return nil, ErrEmptyAccessToken
	}
	return tokenResponse, nil
}

func refreshDelay(expiresIn int) time.Duration {
	lifetime := time.Duration(expiresIn) * time.Second
	delay := lifetime - refreshLeadTime
	if lifetime < 2*refreshLeadTime {
		delay = lifetime / 2
	}
	if delay < minRefreshDelay {
		delay = minRefreshDelay
	}
	return delay
}

func (c *Connection) maintainToken(expiresIn int) {
	wait := refreshDelay(expiresIn)
	for {
		<-c.after(wait)

		tokenResponse, err := getToken(c.id, c.secret, c.baseURL, c.tokenTimeout)
		if err != nil {
			log.Printf("Error maintaining token, retrying in %v. Err: %v", refreshRetryDelay, err)
			wait = refreshRetryDelay
			continue
		}

		c.tokens.set(tokenResponse.AccessToken)
		// Swapping the client, as before the token transport, lets bare option.WithHTTPClient requests follow the refresh; it is not synchronized with callers.
		c.Client = newAPIClient(c.baseURL, tokenResponse.AccessToken, c.tokens)
		wait = refreshDelay(tokenResponse.ExpiresIn)
	}
}
