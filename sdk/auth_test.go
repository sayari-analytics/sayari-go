package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

const summaryBody = `{"id":"ent-1","label":"Acme Corp","degree":3,"closed":false,"entity_url":"/v1/entity/ent-1","pep":false,"psa_count":0,"sanctioned":false,"type":"company","identifiers":[],"countries":[],"addresses":[],"relationship_count":{},"risk":{}}`

func TestConnectTo_RequestsTokenWithClientCredentials(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 86400))

	_, err := ConnectTo("my-id", "my-secret", api.URL())
	require.NoError(t, err)

	reqs := api.recorded("/oauth/token")
	require.Len(t, reqs, 1)
	assert.Equal(t, http.MethodPost, reqs[0].Method)
	assert.Equal(t, map[string]interface{}{
		"client_id":     "my-id",
		"client_secret": "my-secret",
		"audience":      "sayari.com",
		"grant_type":    "client_credentials",
	}, reqs[0].Body)
}

func TestConnectTo_AuthorizesAPICallsAgainstConfiguredBaseURL(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 86400))
	api.summary = func(_ string) reply { return okJSON(summaryBody) }

	conn, err := ConnectTo("id", "secret", api.URL())
	require.NoError(t, err)
	assert.Equal(t, api.URL(), conn.baseURL)

	summary, err := conn.Entity.EntitySummary(context.Background(), "ent-1")
	require.NoError(t, err)
	assert.Equal(t, "ent-1", summary.Id)
	assert.Equal(t, "Acme Corp", summary.Label)

	reqs := api.recorded("/v1/entity_summary/")
	require.Len(t, reqs, 1)
	assert.Equal(t, "/v1/entity_summary/ent-1", reqs[0].Path)
	assert.Equal(t, "token-1", reqs[0].Header.Get("Authorization"))
	assert.Equal(t, "Go", reqs[0].Header.Get("X-Fern-Language"))
	assert.Equal(t, "0.0.1", reqs[0].Header.Get("X-Fern-SDK-Version"))
}

func TestConnectTo_TokenEndpointErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		reply     reply
		wantCalls int
		check     func(t *testing.T, err error)
	}{
		{
			name:      "401 is a typed Unauthorized error and is not retried",
			reply:     reply{status: http.StatusUnauthorized, body: `{"status":401,"message":["bad credentials"],"success":false}`},
			wantCalls: 1,
			check: func(t *testing.T, err error) {
				var unauthorized *sayari.Unauthorized
				require.ErrorAs(t, err, &unauthorized)
				assert.Equal(t, http.StatusUnauthorized, unauthorized.StatusCode)
			},
		},
		{
			name:      "400 is a typed BadRequest error",
			reply:     reply{status: http.StatusBadRequest, body: `{"status":400,"message":["missing client_id"],"success":false}`},
			wantCalls: 1,
			check: func(t *testing.T, err error) {
				var badRequest *sayari.BadRequest
				require.ErrorAs(t, err, &badRequest)
				assert.Equal(t, http.StatusBadRequest, badRequest.StatusCode)
				body, ok := badRequest.Body.(map[string]interface{})
				require.True(t, ok, "BadRequest body should decode the JSON payload, got %T", badRequest.Body)
				assert.Equal(t, []interface{}{"missing client_id"}, body["message"])
			},
		},
		{
			name:      "500 is retried, then surfaces as InternalServerError",
			reply:     reply{status: http.StatusInternalServerError, body: `{"status":500,"message":["boom"],"success":false}`},
			wantCalls: 2,
			check: func(t *testing.T, err error) {
				var internal *sayari.InternalServerError
				require.ErrorAs(t, err, &internal)
				assert.Equal(t, http.StatusInternalServerError, internal.StatusCode)
			},
		},
		{
			name:      "200 without an access token is rejected",
			reply:     okJSON(`{"access_token":"","expires_in":86400,"token_type":"Bearer"}`),
			wantCalls: 1,
			check: func(t *testing.T, err error) {
				assert.ErrorIs(t, err, ErrEmptyAccessToken)
			},
		},
		{
			name:      "200 with a null body is rejected",
			reply:     okJSON(`null`),
			wantCalls: 1,
			check: func(t *testing.T, err error) {
				assert.ErrorIs(t, err, ErrEmptyAccessToken)
			},
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := newFakeAPI(t, tc.reply)
			conn, err := ConnectTo("id", "secret", api.URL())
			require.Error(t, err)
			assert.Nil(t, conn)
			tc.check(t, err)
			assert.Len(t, api.recorded("/oauth/token"), tc.wantCalls)
		})
	}
}

func TestConnectTo_UnreachableServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	baseURL := srv.URL
	srv.Close()

	conn, err := ConnectTo("id", "secret", baseURL)
	require.Error(t, err)
	assert.Nil(t, conn)
	var apiErr *core.APIError
	assert.False(t, errors.As(err, &apiErr), "a transport failure must not look like an API response: %v", err)
}

func stallingTokenServer(t *testing.T, answered int32) *httptest.Server {
	t.Helper()
	var calls int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) <= answered {
			_, _ = w.Write([]byte(`{"access_token":"token-1","expires_in":86400,"token_type":"Bearer"}`))
			return
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

func TestConnectTo_StalledTokenRequestTimesOut(t *testing.T) {
	srv := stallingTokenServer(t, 0)

	start := time.Now()
	conn, err := connect("id", "secret", srv.URL, time.After, 50*time.Millisecond)
	require.Error(t, err)
	assert.Nil(t, conn)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}

// The generated retrier sleeps 500ms or more between attempts without watching the context; the token request must
// still give up when its own deadline passes instead of riding out the backoff.
func TestConnectTo_TokenDeadlineCutsRetryBackoffShort(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":503,"message":["unavailable"],"success":false}`))
	}))
	t.Cleanup(srv.Close)

	start := time.Now()
	conn, err := connect("id", "secret", srv.URL, time.After, 100*time.Millisecond)
	elapsed := time.Since(start)
	require.Error(t, err)
	assert.Nil(t, conn)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, elapsed, 400*time.Millisecond, "returned only after the retry backoff")

	// the abandoned call must not issue another request once its backoff ends
	time.Sleep(1200 * time.Millisecond)
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls))
}

func TestMaintainToken_StalledRefreshIsRetried(t *testing.T) {
	srv := stallingTokenServer(t, 1)
	timer := newFakeTimer()
	conn, err := connect("id", "secret", srv.URL, timer.after, 50*time.Millisecond)
	require.NoError(t, err)

	assert.Equal(t, 23*time.Hour, timer.nextWait(t))
	timer.fire <- time.Now()
	assert.Equal(t, refreshRetryDelay, timer.nextWait(t), "a stalled refresh must give up and schedule a retry")
	assert.Equal(t, "token-1", conn.tokens.current())
}

func TestMaintainToken_RefreshesTokenKeepingBaseURLAndHeaders(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 7200), tokenReply("token-2", 86400))
	api.summary = func(_ string) reply { return okJSON(summaryBody) }

	conn, timer := connectFake(t, api)
	assert.Equal(t, time.Hour, timer.nextWait(t), "a 2h token is refreshed one hour before expiry")

	timer.fire <- time.Now()
	assert.Equal(t, 23*time.Hour, timer.nextWait(t))
	assert.Equal(t, "token-2", conn.tokens.current())

	_, err := conn.Entity.EntitySummary(context.Background(), "ent-1")
	require.NoError(t, err)
	reqs := api.recorded("/v1/entity_summary/")
	require.Len(t, reqs, 1, "after a refresh, calls must still reach the configured base URL")
	assert.Equal(t, "token-2", reqs[0].Header.Get("Authorization"))
	assert.Equal(t, "Go", reqs[0].Header.Get("X-Fern-Language"))
	assert.Equal(t, "0.0.1", reqs[0].Header.Get("X-Fern-SDK-Version"))

	tokenReqs := api.recorded("/oauth/token")
	require.Len(t, tokenReqs, 2)
	assert.Equal(t, "test-id", tokenReqs[1].Body["client_id"])
	assert.Equal(t, "test-secret", tokenReqs[1].Body["client_secret"])
}

func TestMaintainToken_FailedRefreshKeepsTokenAndRetries(t *testing.T) {
	api := newFakeAPI(t,
		tokenReply("token-1", 86400),
		reply{status: http.StatusUnauthorized, body: `{"status":401,"message":["revoked"],"success":false}`},
		tokenReply("token-3", 86400),
	)

	conn, timer := connectFake(t, api)
	assert.Equal(t, 23*time.Hour, timer.nextWait(t))

	timer.fire <- time.Now()
	assert.Equal(t, refreshRetryDelay, timer.nextWait(t), "a failed refresh is retried after refreshRetryDelay")
	assert.Equal(t, "token-1", conn.tokens.current(), "a failed refresh must keep the current token")

	timer.fire <- time.Now()
	assert.Equal(t, 23*time.Hour, timer.nextWait(t))
	assert.Equal(t, "token-3", conn.tokens.current())
	assert.Len(t, api.recorded("/oauth/token"), 3)
}

func TestRefreshDelay(t *testing.T) {
	tests := []struct {
		expiresIn int
		want      time.Duration
	}{
		{expiresIn: 86400, want: 23 * time.Hour},
		{expiresIn: 7200, want: time.Hour},
		{expiresIn: 7199, want: 7199 * time.Second / 2},
		{expiresIn: 3600, want: 30 * time.Minute},
		{expiresIn: 30, want: 15 * time.Second},
		{expiresIn: 10, want: minRefreshDelay},
		{expiresIn: 0, want: minRefreshDelay},
		{expiresIn: -5, want: minRefreshDelay},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, refreshDelay(tc.expiresIn), "expiresIn=%d", tc.expiresIn)
	}
}

func TestAuthorizer_SetsCurrentTokenWithoutMutatingRequest(t *testing.T) {
	seen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	tokens := &tokenStore{}
	tokens.set("current")
	authz := &authorizer{base: http.DefaultClient, tokens: tokens}
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	resp, err := authz.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, "current", <-seen)
	assert.Empty(t, req.Header.Get("Authorization"), "the caller's request must not be mutated")

	tokens.set("rotated")
	assert.Equal(t, "rotated", tokens.current())
}

func TestConnection_ExplicitAuthorizationHeaderWins(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 86400))
	api.summary = func(_ string) reply { return okJSON(summaryBody) }
	conn, _ := connectFake(t, api)

	_, err := conn.Entity.EntitySummary(context.Background(), "ent-1",
		option.WithHTTPHeader(http.Header{"Authorization": {"other-identity"}}))
	require.NoError(t, err)
	_, err = conn.Entity.EntitySummary(context.Background(), "ent-1")
	require.NoError(t, err)

	reqs := api.recorded("/v1/entity_summary/")
	require.Len(t, reqs, 2)
	assert.Equal(t, "other-identity", reqs[0].Header.Get("Authorization"))
	assert.Equal(t, "token-1", reqs[1].Header.Get("Authorization"))
}

type countingClient struct {
	calls int32
}

func (c *countingClient) Do(req *http.Request) (*http.Response, error) {
	atomic.AddInt32(&c.calls, 1)
	return http.DefaultClient.Do(req)
}

func TestConnection_WithHTTPClientKeepsLiveToken(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 86400), tokenReply("token-2", 86400))
	api.summary = func(_ string) reply { return okJSON(summaryBody) }
	conn, timer := connectFake(t, api)
	custom := &countingClient{}

	_, err := conn.Entity.EntitySummary(context.Background(), "ent-1", conn.WithHTTPClient(custom))
	require.NoError(t, err)

	timer.nextWait(t)
	timer.fire <- time.Now()
	timer.nextWait(t)

	_, err = conn.Entity.EntitySummary(context.Background(), "ent-1", conn.WithHTTPClient(custom))
	require.NoError(t, err)

	assert.Equal(t, int32(2), atomic.LoadInt32(&custom.calls), "the caller's transport must send the request")
	reqs := api.recorded("/v1/entity_summary/")
	require.Len(t, reqs, 2)
	assert.Equal(t, "token-1", reqs[0].Header.Get("Authorization"))
	assert.Equal(t, "token-2", reqs[1].Header.Get("Authorization"))
}

func TestConnection_BareHTTPClientOptionStillAuthenticates(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 86400))
	api.summary = func(_ string) reply { return okJSON(summaryBody) }
	conn, _ := connectFake(t, api)
	custom := &countingClient{}

	_, err := conn.Entity.EntitySummary(context.Background(), "ent-1", option.WithHTTPClient(custom))
	require.NoError(t, err)

	assert.Equal(t, int32(1), atomic.LoadInt32(&custom.calls), "the caller's transport must send the request")
	reqs := api.recorded("/v1/entity_summary/")
	require.Len(t, reqs, 1)
	assert.Equal(t, "token-1", reqs[0].Header.Get("Authorization"))
}

func TestConnection_ExplicitHeaderWinsOverBareHTTPClientToken(t *testing.T) {
	api := newFakeAPI(t, tokenReply("token-1", 86400))
	api.summary = func(_ string) reply { return okJSON(summaryBody) }
	conn, _ := connectFake(t, api)

	_, err := conn.Entity.EntitySummary(context.Background(), "ent-1",
		option.WithHTTPClient(&countingClient{}),
		option.WithHTTPHeader(http.Header{"Authorization": {"other-identity"}}))
	require.NoError(t, err)
	assert.Equal(t, "other-identity", api.recorded("/v1/entity_summary/")[0].Header.Get("Authorization"))
}

func TestAuthorizer_ReplacesSupersededConnectionTokensButNotForeignOnes(t *testing.T) {
	seen := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	tokens := &tokenStore{}
	tokens.set("old")
	tokens.set("new")
	authz := &authorizer{base: http.DefaultClient, tokens: tokens}

	for _, sent := range []string{"old", "new", "foreign"} {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", sent)
		resp, err := authz.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	assert.Equal(t, []string{"new", "new", "foreign"}, []string{<-seen, <-seen, <-seen})
}

func TestTokenStore_RemembersOnlyRecentTokens(t *testing.T) {
	tokens := &tokenStore{}
	for i := 0; i < maxTokenHistory+3; i++ {
		tokens.set(fmt.Sprintf("t%d", i))
	}
	assert.False(t, tokens.issued("t1"), "superseded tokens are forgotten once the history is full")
	assert.True(t, tokens.issued("t0"), "the connection's initial token stays baked into its client headers")
	assert.True(t, tokens.issued(fmt.Sprintf("t%d", maxTokenHistory+2)))
	assert.False(t, tokens.issued(""))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConnect_TargetsProduction(t *testing.T) {
	var requestedURLs []string
	orig := http.DefaultClient.Transport
	http.DefaultClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requestedURLs = append(requestedURLs, r.URL.Scheme+"://"+r.URL.Host+r.URL.Path)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"access_token":"prod-token","expires_in":86400,"token_type":"Bearer"}`)),
			Request:    r,
		}, nil
	})
	t.Cleanup(func() { http.DefaultClient.Transport = orig })

	conn, err := Connect("id", "secret")
	require.NoError(t, err)
	assert.Equal(t, sayari.Environments.Production, conn.baseURL)
	assert.Equal(t, []string{"https://api.sayari.com/oauth/token"}, requestedURLs)
	assert.Equal(t, "prod-token", conn.tokens.current())
}

func TestConnection_RetriedPOSTResendsTheFullBody(t *testing.T) {
	type attempt struct {
		auth string
		body string
	}
	attempts := make(chan attempt, 4)
	var calls int32
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":86400,"token_type":"Bearer"}`))
	})
	mux.HandleFunc("/v1/resolution", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		attempts <- attempt{auth: r.Header.Get("Authorization"), body: string(body)}
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"fields":{"name":["Acme"]},"data":[{"entity_id":"ent-9","label":"Acme","profile":"corporate","score":91.5,"type":"company"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	conn, err := ConnectTo("id", "secret", srv.URL)
	require.NoError(t, err)

	resp, err := conn.Resolution.ResolutionPost(context.Background(), &sayari.ResolutionPost{
		Body: &sayari.ResolutionBody{Name: []string{"Acme"}, Address: []string{"1 Main St"}},
	})
	require.NoError(t, err)
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "ent-9", resp.Data[0].EntityId)

	require.Len(t, attempts, 2, "the 503 must be retried exactly once")
	first, second := <-attempts, <-attempts
	assert.JSONEq(t, `{"name":["Acme"],"address":["1 Main St"]}`, first.body)
	assert.Equal(t, first.body, second.body, "the retry must carry the same body")
	assert.Equal(t, "tok", first.auth)
	assert.Equal(t, "tok", second.auth)
}

func createProjectServer(t *testing.T, statuses ...int) (*Connection, *int32) {
	t.Helper()
	var calls int32
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":86400,"token_type":"Bearer"}`))
	})
	mux.HandleFunc("/v1/projects", func(w http.ResponseWriter, _ *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if int(n) <= len(statuses) {
			w.WriteHeader(statuses[n-1])
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := connect("id", "secret", srv.URL, newFakeTimer().after, tokenRequestTimeout)
	require.NoError(t, err)
	return conn, &calls
}

func TestConnection_AmbiguousWriteFailureIsNotReplayed(t *testing.T) {
	conn, calls := createProjectServer(t, http.StatusServiceUnavailable)

	_, err := conn.Project.CreateProject(context.Background(), &sayari.CreateProjectRequest{Label: "p"})

	var refused *ReplayRefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, http.MethodPost, refused.Method)
	assert.Equal(t, "/v1/projects", refused.Path)
	assert.Equal(t, http.StatusServiceUnavailable, refused.PreviousStatus)
	var apiErr *core.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
	assert.Equal(t, int32(1), atomic.LoadInt32(calls), "a write the server may have applied must not be sent again")
}

func TestConnection_RateLimitedWriteIsReplayed(t *testing.T) {
	conn, calls := createProjectServer(t, http.StatusTooManyRequests)

	_, err := conn.Project.CreateProject(context.Background(), &sayari.CreateProjectRequest{Label: "p"})

	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(calls))
}

func TestConnection_RateLimitAfterRedirectedWriteIsNotReplayed(t *testing.T) {
	var creates, reads int32
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":86400,"token_type":"Bearer"}`))
	})
	mux.HandleFunc("/v1/projects", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&creates, 1)
		http.Redirect(w, r, "/v1/projects/created", http.StatusSeeOther)
	})
	mux.HandleFunc("/v1/projects/created", func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&reads, 1)
		w.WriteHeader(http.StatusTooManyRequests)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := connect("id", "secret", srv.URL, newFakeTimer().after, tokenRequestTimeout)
	require.NoError(t, err)

	_, err = conn.Project.CreateProject(context.Background(), &sayari.CreateProjectRequest{Label: "p"})

	var refused *ReplayRefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, http.StatusTooManyRequests, refused.PreviousStatus)
	assert.Equal(t, int32(1), atomic.LoadInt32(&creates), "the committed write must not be sent again")
	assert.Equal(t, int32(1), atomic.LoadInt32(&reads))
}

func TestReplayingClient(t *testing.T) {
	bodies := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	client := &replayingClient{base: http.DefaultClient}

	t.Run("read-only POST sent twice carries its body both times", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/search/entity", strings.NewReader(`{"a":1}`))
		require.NoError(t, err)
		for i := 0; i < 2; i++ {
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, `{"a":1}`, <-bodies)
		}
	})

	t.Run("idempotent PUT sent twice carries its body both times", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPut, srv.URL+"/v1/thing", strings.NewReader(`{"b":2}`))
		require.NoError(t, err)
		for i := 0; i < 2; i++ {
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, `{"b":2}`, <-bodies)
		}
	})

	t.Run("bodiless request passes through", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "", <-bodies)
	})

	t.Run("GetBody failure is returned without sending", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("x"))
		require.NoError(t, err)
		wantErr := errors.New("cannot rewind")
		req.GetBody = func() (io.ReadCloser, error) { return nil, wantErr }
		_, err = client.Do(req)
		assert.ErrorIs(t, err, wantErr)
		assert.Len(t, bodies, 0)
	})
}

func TestAuthorizer_InitialTokenStaysRecognizedAfterManyRefreshes(t *testing.T) {
	seen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
	}))
	t.Cleanup(srv.Close)

	tokens := &tokenStore{}
	for i := 0; i <= maxTokenHistory+5; i++ {
		tokens.set(fmt.Sprintf("t%d", i))
	}
	current := tokens.current()
	authz := &authorizer{base: http.DefaultClient, tokens: tokens}

	for sent, want := range map[string]string{"t0": current, current: current, "caller-supplied": "caller-supplied"} {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", sent)
		resp, err := authz.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, want, <-seen, "sent %q", sent)
	}
}

func TestReplayingClient_RefusesReplayWithoutABody(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	client := &replayingClient{base: http.DefaultClient}

	for _, tc := range []struct {
		method   string
		path     string
		replayOK bool
	}{
		{http.MethodPost, "/v1/projects", false},
		{http.MethodPatch, "/v1/projects/1", false},
		{http.MethodPost, "/v1/resolution", true},
		{http.MethodGet, "/v1/info", true},
		{http.MethodDelete, "/v1/projects/1", true},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			hits.Store(0)
			// the generated retrier sends the same request again after a retryable status
			req, err := http.NewRequest(tc.method, srv.URL+tc.path, nil)
			require.NoError(t, err)
			resp, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			resp, err = client.Do(req)
			if tc.replayOK {
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, int32(2), hits.Load())
				return
			}
			var refused *ReplayRefusedError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, http.StatusServiceUnavailable, refused.PreviousStatus)
			assert.Equal(t, int32(1), hits.Load(), "the write must not be sent again")
		})
	}

	t.Run("the marker never reaches the server", func(t *testing.T) {
		var contentLength atomic.Int64
		var chunked atomic.Bool
		probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			contentLength.Store(r.ContentLength)
			chunked.Store(len(r.TransferEncoding) > 0)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(probe.Close)
		req, err := http.NewRequest(http.MethodPost, probe.URL+"/v1/projects", nil)
		require.NoError(t, err)
		for i := 0; i < 2; i++ {
			resp, err := client.Do(req)
			require.NoError(t, err, "a direct 429 may be retried")
			require.NoError(t, resp.Body.Close())
			assert.Zero(t, contentLength.Load())
			assert.False(t, chunked.Load())
		}
	})
}

func TestReplayingClient_RefusesReplayAfterARedirectBackToTheSameURL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			// the write may have been applied here; the redirect returns to the very same method and URL
			http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	client := &replayingClient{base: http.DefaultClient}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/projects", strings.NewReader(`{"label":"p"}`))
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	require.Equal(t, resp.Request.Method, req.Method)
	require.Equal(t, resp.Request.URL.String(), srv.URL+"/v1/projects", "final method and URL match the original")

	_, err = client.Do(req)
	var refused *ReplayRefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, int32(2), hits.Load(), "no third request")
}

func TestSentBody_IsAnEmptyMarker(t *testing.T) {
	marker := &sentBody{status: http.StatusServiceUnavailable}
	n, err := marker.Read(make([]byte, 8))
	assert.Zero(t, n)
	assert.ErrorIs(t, err, io.EOF)
	assert.NoError(t, marker.Close())
}
