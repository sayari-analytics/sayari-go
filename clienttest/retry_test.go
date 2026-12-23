package clienttest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/client"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

// failThenSucceed answers status for the first `failures` requests, then 200.
func failThenSucceed(status, failures int, okBody string) func(int, observed) response {
	return func(n int, _ observed) response {
		if n <= failures {
			return response{status: status, body: errorBody(status)}
		}
		return response{status: http.StatusOK, body: okBody}
	}
}

func TestRetry_TransientStatusThenSuccess(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusRequestTimeout} {
		status := status
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			srv := newServer(t, failThenSucceed(status, 1, `{"id":"ent-1","label":"Acme"}`))
			summary, err := srv.newClient().Entity.EntitySummary(context.Background(), "ent-1")
			require.NoError(t, err)
			assert.Equal(t, "Acme", summary.Label)
			assert.Len(t, srv.requests(), 2, "one failure, one successful retry")
		})
	}
}

func TestRetry_ExhaustedAttemptsReturnLastTypedError(t *testing.T) {
	t.Parallel()
	srv := newServer(t, always(http.StatusTooManyRequests, errorBody(http.StatusTooManyRequests)))
	c := srv.newClient(option.WithMaxAttempts(3))

	_, err := c.Entity.EntitySummary(context.Background(), "ent-1")
	var limited *sayari.RateLimitExceeded
	require.ErrorAs(t, err, &limited)
	assert.Equal(t, http.StatusTooManyRequests, limited.StatusCode)
	assert.Len(t, srv.requests(), 3, "client-level MaxAttempts bounds the attempts")
}

func TestRetry_PerRequestMaxAttemptsOverridesClient(t *testing.T) {
	t.Parallel()
	srv := newServer(t, always(http.StatusBadGateway, errorBody(http.StatusBadGateway)))
	c := srv.newClient(option.WithMaxAttempts(1))

	_, err := c.Traversal.Traversal(context.Background(), "ent-1", &sayari.Traversal{}, option.WithMaxAttempts(2))
	var gateway *sayari.BadGateway
	require.ErrorAs(t, err, &gateway)
	assert.Len(t, srv.requests(), 2)
}

func TestRetry_DefaultIsTwoAttempts(t *testing.T) {
	t.Parallel()
	srv := newServer(t, always(http.StatusInternalServerError, errorBody(http.StatusInternalServerError)))
	_, err := srv.newClient().Entity.EntitySummary(context.Background(), "ent-1")
	var internal *sayari.InternalServerError
	require.ErrorAs(t, err, &internal)
	assert.Len(t, srv.requests(), 2)
}

func TestRetry_ClientErrorsAreNotRetried(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound} {
		srv := newServer(t, always(status, errorBody(status)))
		_, err := srv.newClient(option.WithMaxAttempts(5)).Entity.EntitySummary(context.Background(), "ent-1")
		require.Error(t, err)
		assert.Len(t, srv.requests(), 1, "status %d must not be retried", status)
	}
}

func TestTransportErrorIsReturnedWithoutRetry(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	baseURL := srv.URL
	srv.Close()

	c := client.NewClient(option.WithBaseURL(baseURL), option.WithMaxAttempts(3))
	start := time.Now()
	_, err := c.Entity.EntitySummary(context.Background(), "ent-1")
	require.Error(t, err)
	var apiErr *core.APIError
	assert.False(t, errors.As(err, &apiErr), "a connection failure is not an API error: %v", err)
	assert.Less(t, time.Since(start), 400*time.Millisecond, "connection failures are not retried with backoff")
}

func TestContext_CancelledBeforeRequestSendsNothing(t *testing.T) {
	srv := newServer(t, always(http.StatusOK, `{}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := srv.newClient().Entity.EntitySummary(ctx, "ent-1")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, srv.requests())
}

func TestContext_DeadlineWhileServerIsSlow(t *testing.T) {
	// The handler waits for the client to give up rather than sleeping, so
	// closing the server never blocks on it.
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-block:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(block) }) // runs before srv.Close

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.NewClient(option.WithBaseURL(srv.URL)).Entity.EntitySummary(ctx, "ent-1")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestContext_CancelledDuringRetryBackoffStopsRetrying(t *testing.T) {
	srv := newServer(t, always(http.StatusServiceUnavailable, errorBody(http.StatusServiceUnavailable)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-srv.received // first attempt reached the server; cancel during backoff
		cancel()
	}()

	_, err := srv.newClient(option.WithMaxAttempts(5)).Entity.EntitySummary(ctx, "ent-1")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Len(t, srv.requests(), 1, "no attempt may be sent after cancellation")
}
