package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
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

// maxTokenHistory bounds how many superseded tokens are remembered. A token older than that expired long ago.
const maxTokenHistory = 16

type tokenStore struct {
	mu    sync.RWMutex
	token string
	// initial is the token the connection started with. It stays baked into the client headers for the life of the
	// connection, so it must stay recognizable however many refreshes follow; history alone would forget it.
	initial string
	history []string
}

func (s *tokenStore) set(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initial == "" {
		s.initial = token
	}
	s.token = token
	s.history = append(s.history, token)
	if len(s.history) > maxTokenHistory {
		s.history = s.history[len(s.history)-maxTokenHistory:]
	}
}

func (s *tokenStore) current() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.token
}

// issued reports whether value is a token this connection obtained, current or superseded.
func (s *tokenStore) issued(value string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if value != "" && value == s.initial {
		return true
	}
	for _, token := range s.history {
		if token == value {
			return true
		}
	}
	return false
}

// authorizer sends every request with the connection's current token. An Authorization header the caller set
// explicitly (option.WithHTTPHeader) wins; the connection's own initial token, which is also baked into the client
// headers so that a request-scoped option.WithHTTPClient still authenticates, is replaced by the current one.
type authorizer struct {
	base   core.HTTPClient
	tokens *tokenStore
}

func (a *authorizer) Do(req *http.Request) (*http.Response, error) {
	if existing := req.Header.Get("Authorization"); existing != "" && !a.tokens.issued(existing) {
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

// A 429 proves the request was not processed only when the rate limiter answered the request itself. When the client
// followed a redirect (for example a write that redirects to a read after committing), the 429 belongs to another
// request and says nothing about whether the original write was applied.
func replaySafe(req *http.Request, previous *sentBody) bool {
	if previous.status == http.StatusTooManyRequests && !previous.redirected {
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

// sentBody replaces the body of the caller's request once it has been sent, which is how a later attempt with the same
// *http.Request is recognized as a retry. Only the clone handed to the base client ever carries a real body, so the
// marker never reaches the wire.
type sentBody struct {
	status     int
	redirected bool
	// original is the request's own body before the marker replaced it: nil or http.NoBody for a bodiless request.
	original io.ReadCloser
	hasBody  bool
}

func (*sentBody) Read([]byte) (int, error) { return 0, io.EOF }

func (*sentBody) Close() error { return nil }

// replayingClient gives each attempt a fresh body because the generated retrier re-sends the same *http.Request, whose
// body is already drained. It also remembers the previous attempt's outcome on that request, with or without a body,
// so a write the server may already have applied is not sent again.
type replayingClient struct {
	base core.HTTPClient
}

func (r *replayingClient) Do(req *http.Request) (*http.Response, error) {
	previous, retried := req.Body.(*sentBody)
	if retried && !replaySafe(req, previous) {
		return nil, &ReplayRefusedError{Method: req.Method, Path: req.URL.Path, PreviousStatus: previous.status}
	}

	original, hasBody := req.Body, req.Body != nil && req.Body != http.NoBody
	if retried {
		original, hasBody = previous.original, previous.hasBody
	}
	if hasBody && req.GetBody == nil {
		// a body that cannot be rewound cannot be tracked or replayed either; the first attempt goes through as it is
		return r.base.Do(req)
	}

	// each hop of a redirect chain answers with its own first response byte, which is what tells a redirected 429
	// from a direct one even when the chain ends back at the original method and URL
	var responses atomic.Int32
	ctx := httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotFirstResponseByte: func() { responses.Add(1) },
	})
	replay := req.Clone(ctx)
	replay.Body = original
	if hasBody {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		replay.Body = body
	}
	resp, err := r.base.Do(replay)
	if err != nil {
		return nil, err
	}
	req.Body = &sentBody{
		status:     resp.StatusCode,
		redirected: responses.Load() > 1 || wasRedirected(replay, resp),
		original:   original,
		hasBody:    hasBody,
	}
	return resp, nil
}

func wasRedirected(sent *http.Request, resp *http.Response) bool {
	final := resp.Request
	return final != nil && (final.Method != sent.Method || final.URL.String() != sent.URL.String())
}

func authorizedTransport(base core.HTTPClient, tokens *tokenStore) core.HTTPClient {
	return &replayingClient{base: &authorizer{base: base, tokens: tokens}}
}

// WithHTTPClient sends one request through client with the connection's current token. A bare option.WithHTTPClient
// sends the token the connection started with, which stops working once that token expires and is refreshed.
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

	tokens := &tokenStore{}
	tokens.set(tokenResponse.AccessToken)
	connection := &Connection{
		Client: client.NewClient(
			option.WithHTTPHeader(map[string][]string{
				// The token as of connecting: it lets a request-scoped option.WithHTTPClient authenticate until that token
				// expires. The authorizer replaces it with the live token, so a refresh only reaches requests that go
				// through the connection's transport or Connection.WithHTTPClient.
				"Authorization":      {tokenResponse.AccessToken},
				"X-Fern-Language":    {"Go"},
				"X-Fern-SDK-Version": {"0.0.1"},
			}),
			option.WithBaseURL(baseURL),
			option.WithHTTPClient(authorizedTransport(http.DefaultClient, tokens)),
		),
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

// getToken returns as soon as timeout expires. The generated retrier sleeps through its backoff without watching the
// request context, so a retryable auth response near the deadline would otherwise hold the caller (and ConnectTo, and
// the refresh loop) for up to one more backoff. The abandoned call finishes on its own: after the sleep the retrier
// sees the expired context and issues no further request.
func getToken(id, secret, baseURL string, timeout time.Duration) (*sayari.AuthResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	authClient := auth.NewClient(
		option.WithBaseURL(baseURL),
		option.WithHTTPClient(&replayingClient{base: http.DefaultClient}),
	)
	type result struct {
		response *sayari.AuthResponse
		err      error
	}
	finished := make(chan result, 1)
	go func() {
		response, err := authClient.GetToken(ctx, &sayari.GetToken{
			ClientId:     id,
			ClientSecret: secret,
		})
		finished <- result{response, err}
	}()

	var tokenResponse *sayari.AuthResponse
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-finished:
		if res.err != nil {
			// a deadline that expired during a backoff can surface as the earlier API error
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, res.err
		}
		tokenResponse = res.response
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
		wait = refreshDelay(tokenResponse.ExpiresIn)
	}
}
