package sdk

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/auth"
	"github.com/sayari-analytics/sayari-go/generated/go/client"
)

const (
	refreshLeadTime = time.Hour
	// minRefreshDelay stops a server returning a very short expiry from causing a tight refresh loop.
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
	// after is time.After in production; tests replace it to drive token refreshes.
	after func(time.Duration) <-chan time.Time
}

// tokenStore lets a refresh swap the bearer token in place, so the generated clients keep their base URL and headers.
type tokenStore struct {
	mu    sync.RWMutex
	token string
}

func (s *tokenStore) set(token string) {
	s.mu.Lock()
	s.token = token
	s.mu.Unlock()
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
	if req.Header.Get("Authorization") != "" {
		return a.base.Do(req)
	}
	authed := req.Clone(req.Context())
	authed.Header.Set("Authorization", a.tokens.current())
	return a.base.Do(authed)
}

// replayingClient gives each attempt a fresh body because the generated retrier re-sends the same *http.Request, whose body is already drained.
type replayingClient struct {
	base core.HTTPClient
}

func (r *replayingClient) Do(req *http.Request) (*http.Response, error) {
	if req.Body == nil || req.Body == http.NoBody || req.GetBody == nil {
		return r.base.Do(req)
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	replay := req.Clone(req.Context())
	replay.Body = body
	return r.base.Do(replay)
}

func authorizedTransport(base core.HTTPClient, tokens *tokenStore) core.HTTPClient {
	return &replayingClient{base: &authorizer{base: base, tokens: tokens}}
}

// WithHTTPClient sends one request through client with the connection's current token; option.WithHTTPClient bypasses the token.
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

	tokens := &tokenStore{token: tokenResponse.AccessToken}
	connection := &Connection{
		Client: client.NewClient(
			option.WithHTTPHeader(map[string][]string{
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

// Tokens living under two refresh lead times are refreshed half way to expiry instead of one lead time before it.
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

// A failed refresh is retried rather than fatal because the current token normally stays valid for refreshLeadTime longer.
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
