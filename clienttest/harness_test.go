// Package clienttest tests the generated client's public API over httptest, outside generated/ so regeneration never overwrites it.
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

type observed struct {
	Method      string
	Path        string
	EscapedPath string
	Query       url.Values
	Header      http.Header
	Body        []byte
}

type response struct {
	status int
	body   string
	header http.Header
}

// Handlers never call *testing.T; tests assert on requests() from their own goroutine, so stray late requests cannot panic.
type server struct {
	srv *httptest.Server

	mu       sync.Mutex
	reqs     []observed
	respond  func(requestNumber int, r observed) response
	received chan struct{}
}

// respond receives the 1-based request number.
func newServer(t *testing.T, respond func(requestNumber int, r observed) response) *server {
	t.Helper()
	s := &server{respond: respond, received: make(chan struct{}, 64)}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

func always(status int, body string) func(int, observed) response {
	return func(int, observed) response { return response{status: status, body: body} }
}

func (s *server) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	o := observed{
		Method:      r.Method,
		Path:        r.URL.Path,
		EscapedPath: r.URL.EscapedPath(),
		Query:       r.URL.Query(),
		Header:      r.Header.Clone(),
		Body:        body,
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, o)
	requestNumber := len(s.reqs)
	s.mu.Unlock()
	select {
	case s.received <- struct{}{}:
	default:
	}

	resp := s.respond(requestNumber, o)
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

func (s *server) newClient(opts ...option.RequestOption) *client.Client {
	return client.NewClient(append([]option.RequestOption{option.WithBaseURL(s.URL())}, opts...)...)
}
