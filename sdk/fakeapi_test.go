package sdk

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// reply is a canned HTTP response served by fakeAPI.
type reply struct {
	status int
	body   string
}

func okJSON(body string) reply { return reply{status: http.StatusOK, body: body} }

func tokenReply(token string, expiresIn int) reply {
	return okJSON(fmt.Sprintf(`{"access_token":%q,"expires_in":%d,"token_type":"Bearer"}`, token, expiresIn))
}

// recordedRequest is what fakeAPI observed for one request.
type recordedRequest struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   map[string]interface{}
}

// fakeAPI is an httptest server standing in for the Sayari API. Handlers never
// touch *testing.T: everything is recorded under mu and asserted by the test
// goroutine, so a request that arrives after a test finished cannot panic.
type fakeAPI struct {
	srv *httptest.Server

	mu       sync.Mutex
	tokens   []reply // served in order for POST /oauth/token; the last one repeats
	requests []recordedRequest
	// resolve and summary produce replies for GET /v1/resolution and
	// GET /v1/entity_summary/{id}. A nil func answers 404.
	resolve func(q url.Values) reply
	summary func(id string) reply
}

func newFakeAPI(t *testing.T, tokens ...reply) *fakeAPI {
	t.Helper()
	f := &fakeAPI{tokens: tokens}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) URL() string { return f.srv.URL }

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	rec := recordedRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.Query(),
		Header: r.Header.Clone(),
	}
	if r.Body != nil {
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			rec.Body = body
		}
	}

	f.mu.Lock()
	f.requests = append(f.requests, rec)
	var rep reply
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
		if len(f.tokens) == 0 {
			rep = reply{status: http.StatusInternalServerError, body: `{"status":500,"message":["no token configured"],"success":false}`}
		} else {
			rep = f.tokens[0]
			if len(f.tokens) > 1 {
				f.tokens = f.tokens[1:]
			}
		}
	case r.Method == http.MethodGet && r.URL.Path == "/v1/resolution" && f.resolve != nil:
		rep = f.resolve(rec.Query)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/entity_summary/") && f.summary != nil:
		rep = f.summary(strings.TrimPrefix(r.URL.Path, "/v1/entity_summary/"))
	default:
		rep = reply{status: http.StatusNotFound, body: `{"status":404,"message":["not found"],"success":false}`}
	}
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rep.status)
	_, _ = w.Write([]byte(rep.body))
}

// recorded returns a copy of every request seen so far, optionally filtered by path prefix.
func (f *fakeAPI) recorded(pathPrefix string) []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recordedRequest
	for _, r := range f.requests {
		if strings.HasPrefix(r.Path, pathPrefix) {
			out = append(out, r)
		}
	}
	return out
}

// fakeTimer replaces time.After in Connection so token refreshes are driven
// by the test. Each call to after reports the requested wait on waits and
// blocks the refresh loop until the test sends on fire.
type fakeTimer struct {
	waits chan time.Duration
	fire  chan time.Time
}

func newFakeTimer() *fakeTimer {
	return &fakeTimer{waits: make(chan time.Duration), fire: make(chan time.Time)}
}

func (f *fakeTimer) after(d time.Duration) <-chan time.Time {
	f.waits <- d
	return f.fire
}

// nextWait returns the wait the refresh loop requested next, failing the test
// if it does not ask within the timeout.
func (f *fakeTimer) nextWait(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-f.waits:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("token refresh loop never scheduled its next refresh")
		return 0
	}
}

// connectFake connects to the fake API with a test-driven refresh timer.
func connectFake(t *testing.T, f *fakeAPI) (*Connection, *fakeTimer) {
	t.Helper()
	timer := newFakeTimer()
	conn, err := connect("test-id", "test-secret", f.URL(), timer.after)
	if err != nil {
		t.Fatalf("connect to fake API: %v", err)
	}
	return conn, timer
}
