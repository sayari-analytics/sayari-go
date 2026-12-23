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
	// refreshLeadTime is how long before expiry the token is refreshed.
	refreshLeadTime = time.Hour
	// minRefreshDelay bounds how often the token can be refreshed, so a
	// server returning a very short expiry cannot cause a tight refresh loop.
	minRefreshDelay = 10 * time.Second
	// refreshRetryDelay is how long to wait before retrying a failed refresh.
	refreshRetryDelay = time.Minute
)

// ErrEmptyAccessToken is returned when the auth endpoint responds without a token.
var ErrEmptyAccessToken = errors.New("auth endpoint returned an empty access token")

type Connection struct {
	*client.Client
	id      string
	secret  string
	baseURL string

	auth *authorizer
	// after returns a channel that fires once the given duration has elapsed.
	// It is time.After in production and replaced in tests.
	after func(time.Duration) <-chan time.Time
}

// authorizer is a core.HTTPClient that sets the current bearer token on every
// request. Refreshing the token only swaps the stored value, so the generated
// clients (and their base URL and headers) are never rebuilt.
type authorizer struct {
	base  core.HTTPClient
	mu    sync.RWMutex
	token string
}

func (a *authorizer) setToken(token string) {
	a.mu.Lock()
	a.token = token
	a.mu.Unlock()
}

func (a *authorizer) currentToken() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.token
}

// Do implements core.HTTPClient.
func (a *authorizer) Do(req *http.Request) (*http.Response, error) {
	authed := req.Clone(req.Context())
	authed.Header.Set("Authorization", a.currentToken())
	return a.base.Do(authed)
}

// replayingClient is a core.HTTPClient that gives every attempt a fresh copy of
// the request body. The generated retrier re-sends the same *http.Request on
// 408/429/5xx responses, and without this the second attempt of any request
// with a body fails with "ContentLength=N with Body length 0".
type replayingClient struct {
	base core.HTTPClient
}

// Do implements core.HTTPClient.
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

// Connect generates a connection to the production Sayari API
func Connect(id, secret string) (*Connection, error) {
	return ConnectTo(id, secret, sayari.Environments.Production)
}

// ConnectTo generates a connection to the specified instance of the Sayari API
func ConnectTo(id, secret, baseURL string) (*Connection, error) {
	return connect(id, secret, baseURL, time.After)
}

func connect(id, secret, baseURL string, after func(time.Duration) <-chan time.Time) (*Connection, error) {
	// Connect to auth endpoint and get a token
	tokenResponse, err := getToken(id, secret, baseURL)
	if err != nil {
		return nil, err
	}

	authz := &authorizer{base: &replayingClient{base: http.DefaultClient}, token: tokenResponse.AccessToken}
	connection := &Connection{
		Client: client.NewClient(
			option.WithHTTPHeader(map[string][]string{
				"X-Fern-Language":    {"Go"},
				"X-Fern-SDK-Version": {"0.0.1"},
			}),
			option.WithBaseURL(baseURL),
			option.WithHTTPClient(authz),
		),
		id:      id,
		secret:  secret,
		baseURL: baseURL,
		auth:    authz,
		after:   after,
	}

	// Maintain the token
	go connection.maintainToken(tokenResponse.ExpiresIn)

	return connection, nil
}

func getToken(id, secret, baseURL string) (*sayari.AuthResponse, error) {
	authClient := auth.NewClient(
		option.WithBaseURL(baseURL),
		option.WithHTTPClient(&replayingClient{base: http.DefaultClient}),
	)
	tokenResponse, err := authClient.GetToken(context.Background(), &sayari.GetToken{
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

// refreshDelay returns how long to wait before refreshing a token that expires
// in expiresIn seconds: one hour before expiry, or half way to expiry for
// tokens that live less than two hours, but never less than minRefreshDelay.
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

// maintainToken refreshes the bearer token before it expires, forever. A
// failed refresh is logged and retried, since the current token normally
// remains valid for up to refreshLeadTime longer.
func (c *Connection) maintainToken(expiresIn int) {
	wait := refreshDelay(expiresIn)
	for {
		<-c.after(wait)

		tokenResponse, err := getToken(c.id, c.secret, c.baseURL)
		if err != nil {
			log.Printf("Error maintaining token, retrying in %v. Err: %v", refreshRetryDelay, err)
			wait = refreshRetryDelay
			continue
		}

		c.auth.setToken(tokenResponse.AccessToken)
		wait = refreshDelay(tokenResponse.ExpiresIn)
	}
}
