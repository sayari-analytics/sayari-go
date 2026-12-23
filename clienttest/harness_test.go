// Package clienttest exercises the Fern-generated client's request paths
// against an httptest server. It lives outside generated/ so that
// regenerating the SDK does not overwrite it, and it only uses the
// generated packages' public API.
package clienttest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/sayari-analytics/sayari-go/generated/go/client"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

// observed is one request as the server received it.
type observed struct {
	Method string
	Path   string
	// RawPath is the escaped path as sent on the wire.
	RawPath string
	Query   url.Values
	Header  http.Header
	Body    []byte
}

// response is what the server answers with.
type response struct {
	status int
	body   string
	header http.Header
}

// server is an httptest server that records every request and answers using
// respond. Handlers never call *testing.T; tests assert on requests() from
// their own goroutine, so stray late requests cannot panic the test binary.
type server struct {
	srv *httptest.Server

	mu       sync.Mutex
	reqs     []observed
	respond  func(n int, r observed) response
	received chan struct{}
}

// newServer starts a server; respond receives the 1-based request number.
func newServer(t *testing.T, respond func(n int, r observed) response) *server {
	t.Helper()
	s := &server{respond: respond, received: make(chan struct{}, 64)}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

// always answers every request with the same status and body.
func always(status int, body string) func(int, observed) response {
	return func(int, observed) response { return response{status: status, body: body} }
}

func (s *server) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	o := observed{
		Method:  r.Method,
		Path:    r.URL.Path,
		RawPath: r.URL.EscapedPath(),
		Query:   r.URL.Query(),
		Header:  r.Header.Clone(),
		Body:    body,
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, o)
	n := len(s.reqs)
	s.mu.Unlock()
	select {
	case s.received <- struct{}{}:
	default:
	}

	resp := s.respond(n, o)
	for k, v := range resp.header {
		w.Header()[k] = v
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.status)
	_, _ = io.WriteString(w, resp.body)
}

func (s *server) requests() []observed {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]observed(nil), s.reqs...)
}

func (s *server) URL() string { return s.srv.URL }

// newClient builds the generated root client against s.
func (s *server) newClient(opts ...option.RequestOption) *client.Client {
	return client.NewClient(append([]option.RequestOption{option.WithBaseURL(s.URL())}, opts...)...)
}
