package internal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type erroringBody struct{ err error }

func (e erroringBody) Read([]byte) (int, error) { return 0, e.err }
func (erroringBody) Close() error               { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestCall_Edges(t *testing.T) {
	ctx := context.Background()

	t.Run("unmarshalable request is rejected before any I/O", func(t *testing.T) {
		called := false
		c := NewCaller(&CallerParams{Client: roundTripFunc(func(*http.Request) (*http.Response, error) {
			called = true
			return nil, nil
		})})
		err := c.Call(ctx, &CallParams{URL: "http://x", Method: http.MethodPost, Request: map[string]interface{}{"c": make(chan int)}})
		require.Error(t, err)
		assert.False(t, called)
	})

	t.Run("unmarshalable body properties are rejected", func(t *testing.T) {
		c := NewCaller(&CallerParams{})
		err := c.Call(ctx, &CallParams{URL: "http://x", Method: http.MethodPost, BodyProperties: map[string]interface{}{"c": make(chan int)}})
		assert.Error(t, err)
	})

	t.Run("invalid method is rejected", func(t *testing.T) {
		c := NewCaller(&CallerParams{})
		assert.Error(t, c.Call(ctx, &CallParams{URL: "http://x", Method: "BAD METHOD"}))
	})

	t.Run("cancelled context short-circuits", func(t *testing.T) {
		called := false
		c := NewCaller(&CallerParams{Client: roundTripFunc(func(*http.Request) (*http.Response, error) {
			called = true
			return nil, nil
		})})
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		err := c.Call(cctx, &CallParams{URL: "http://x", Method: http.MethodGet})
		assert.ErrorIs(t, err, context.Canceled)
		assert.False(t, called)
	})

	t.Run("transport errors are returned and not retried", func(t *testing.T) {
		attempts := 0
		boom := errors.New("connection reset")
		c := NewCaller(&CallerParams{Client: roundTripFunc(func(*http.Request) (*http.Response, error) {
			attempts++
			return nil, boom
		})})
		err := c.Call(ctx, &CallParams{URL: "http://x", Method: http.MethodGet})
		assert.ErrorIs(t, err, boom)
		assert.Equal(t, 1, attempts)
	})

	t.Run("io.Reader request bodies are streamed verbatim", func(t *testing.T) {
		var got string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got = string(b)
		}))
		defer srv.Close()
		c := NewCaller(&CallerParams{})
		require.NoError(t, c.Call(ctx, &CallParams{URL: srv.URL, Method: http.MethodPost, Request: strings.NewReader("raw-bytes")}))
		assert.Equal(t, "raw-bytes", got)
	})

	t.Run("io.Writer responses receive the raw body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "not json at all") }))
		defer srv.Close()
		var buf bytes.Buffer
		c := NewCaller(&CallerParams{})
		require.NoError(t, c.Call(ctx, &CallParams{URL: srv.URL, Method: http.MethodGet, Response: &buf}))
		assert.Equal(t, "not json at all", buf.String())
	})

	t.Run("malformed JSON response is an error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "{") }))
		defer srv.Close()
		var out map[string]interface{}
		err := NewCaller(&CallerParams{}).Call(ctx, &CallParams{URL: srv.URL, Method: http.MethodGet, Response: &out})
		assert.Error(t, err)
	})

	t.Run("an empty required response is an error, an optional one is not", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
		defer srv.Close()
		var out map[string]interface{}
		err := NewCaller(&CallerParams{}).Call(ctx, &CallParams{URL: srv.URL, Method: http.MethodGet, Response: &out})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server responded with nothing")
		assert.NoError(t, NewCaller(&CallerParams{}).Call(ctx, &CallParams{URL: srv.URL, Method: http.MethodGet, Response: &out, ResponseIsOptional: true}))
	})

	t.Run("a request-scoped client overrides the caller's", func(t *testing.T) {
		callerUsed, scopedUsed := false, false
		mk := func(flag *bool) roundTripFunc {
			return func(*http.Request) (*http.Response, error) {
				*flag = true
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			}
		}
		c := NewCaller(&CallerParams{Client: mk(&callerUsed)})
		var out map[string]interface{}
		require.NoError(t, c.Call(ctx, &CallParams{URL: "http://x", Method: http.MethodGet, Client: mk(&scopedUsed), Response: &out}))
		assert.True(t, scopedUsed)
		assert.False(t, callerUsed)
	})

	t.Run("context cancelled while the response is in flight wins over the body", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		c := NewCaller(&CallerParams{Client: roundTripFunc(func(*http.Request) (*http.Response, error) {
			cancel()
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		})})
		var out map[string]interface{}
		err := c.Call(cctx, &CallParams{URL: "http://x", Method: http.MethodGet, Response: &out})
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("a failing error body read without a decoder is surfaced", func(t *testing.T) {
		boom := errors.New("read failed")
		c := NewCaller(&CallerParams{Client: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 400, Body: erroringBody{boom}}, nil
		})})
		err := c.Call(ctx, &CallParams{URL: "http://x", Method: http.MethodGet})
		assert.ErrorIs(t, err, boom)
	})

	t.Run("an empty error body yields a bare status APIError", func(t *testing.T) {
		c := NewCaller(&CallerParams{Client: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
		})})
		err := c.Call(ctx, &CallParams{URL: "http://x", Method: http.MethodGet})
		var apiErr *core.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, 404, apiErr.StatusCode)
	})
}

func TestNewErrorDecoder_BodyReadFailure(t *testing.T) {
	boom := errors.New("read failed")
	dec := NewErrorDecoder(ErrorCodes{})
	err := dec(500, erroringBody{boom})
	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "failed to read error from response body")
}

func TestRetryDelayBounds(t *testing.T) {
	r := NewRetrier()
	for attempt := uint(0); attempt < 12; attempt++ {
		d, err := r.retryDelay(attempt)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, d, minRetryDelay, "attempt %d", attempt)
		assert.LessOrEqual(t, d, maxRetryDelay, "attempt %d", attempt)
	}
	// Large attempts are clamped to the maximum rather than growing unbounded.
	d, err := r.retryDelay(1000)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, d, maxRetryDelay*3/4)
	assert.LessOrEqual(t, d, maxRetryDelay)
}

func TestRetrier_ExhaustedAttemptsReturnLastDecodedError(t *testing.T) {
	r := NewRetrier()
	var calls int
	fn := func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("down"))}, nil
	}
	req, err := http.NewRequest(http.MethodGet, "http://x", nil)
	require.NoError(t, err)
	start := time.Now()
	_, err = r.Run(fn, req, nil, WithMaxAttempts(2))
	require.Error(t, err)
	assert.Equal(t, 2, calls)
	var apiErr *core.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 503, apiErr.StatusCode)
	assert.Equal(t, "503: down", err.Error())
	assert.GreaterOrEqual(t, time.Since(start), minRetryDelay/2)
}

func TestAPIError(t *testing.T) {
	var nilErr *core.APIError
	assert.Equal(t, "", nilErr.Error())
	assert.Nil(t, nilErr.Unwrap())

	assert.Equal(t, "", core.NewAPIError(0, nil).Error())
	assert.Equal(t, "404", core.NewAPIError(404, nil).Error())
	assert.Equal(t, "boom", core.NewAPIError(0, errors.New("boom")).Error())
	e := core.NewAPIError(500, errors.New("boom"))
	assert.Equal(t, "500: boom", e.Error())
	assert.EqualError(t, e.Unwrap(), "boom")
	assert.Equal(t, 500, e.StatusCode)
}

func TestResolveBaseURLAndEncodeURL(t *testing.T) {
	assert.Equal(t, "", ResolveBaseURL())
	assert.Equal(t, "", ResolveBaseURL("", ""))
	assert.Equal(t, "b", ResolveBaseURL("", "b", "c"))
	assert.Equal(t, "/v1/a%2Fb/c%20d", EncodeURL("/v1/%s/%s", "a/b", "c d"))
	assert.Equal(t, "/v1/42", EncodeURL("/v1/%v", 42))
}

func TestMarshalJSONWithExtraProperties_Errors(t *testing.T) {
	type S struct {
		A string `json:"a"`
	}
	_, err := MarshalJSONWithExtraProperties(map[string]interface{}{"c": make(chan int)}, map[string]interface{}{"x": 1})
	assert.Error(t, err, "unencodable base value")

	_, err = MarshalJSONWithExtraProperties(S{A: "a"}, map[string]interface{}{"x": make(chan int)})
	assert.Error(t, err, "unencodable extra value")

	_, err = MarshalJSONWithExtraProperties(42, map[string]interface{}{"x": 1})
	require.Error(t, err, "extras can only be merged into objects")
	assert.Contains(t, err.Error(), "cannot extract keys")

	_, err = MarshalJSONWithExtraProperties(map[int]string{1: "a"}, map[string]interface{}{"x": 1})
	assert.Error(t, err, "maps need string keys")

	_, err = MarshalJSONWithExtraProperties(S{A: "a"}, map[string]interface{}{"a": "dup"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `already defined on the type`)

	out, err := MarshalJSONWithExtraProperties(S{A: "a"}, nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"a":"a"}`, string(out), "no extras returns the base encoding")

	out, err = MarshalJSONWithExtraProperties(map[string]interface{}{}, map[string]interface{}{"x": 1})
	require.NoError(t, err)
	assert.JSONEq(t, `{"x":1}`, string(out), "extras on an empty object")

	out, err = MarshalJSONWithExtraProperties((*S)(nil), map[string]interface{}{"x": 1})
	require.NoError(t, err)
	assert.JSONEq(t, `{"x":1}`, string(out), "nil struct pointer encodes as null; extras still emitted")
}

func TestExtractExtraProperties_Errors(t *testing.T) {
	type S struct {
		A string `json:"a"`
	}
	_, err := ExtractExtraProperties([]byte(`{"a":"1"}`), (*S)(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-nil")

	_, err = ExtractExtraProperties([]byte(`not json`), S{})
	assert.Error(t, err)

	// DOCUMENTED GENERATED-CODE DEFECT: a non-struct target panics inside
	// reflect instead of returning an error. Generated models only ever pass
	// structs, so this is unreachable from the public API.
	assert.Panics(t, func() { _, _ = ExtractExtraProperties([]byte(`{"a":"1"}`), 5) })

	// DOCUMENTED GENERATED-CODE DEFECT: MarshalJSONWithExtraProperties walks
	// embedded structs (getKeysForStructType) to detect key collisions, but
	// ExtractExtraProperties only inspects top-level fields, so keys that belong
	// to an embedded struct ("b" here) are misreported as extra properties on
	// decode. No generated model embeds a struct, so this is latent.
	type Inner struct {
		B string `json:"b"`
	}
	type Outer struct {
		*Inner
		A string `json:"a"`
	}
	extras, err := ExtractExtraProperties([]byte(`{"a":"1","b":"2","c":3}`), Outer{})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"b": "2", "c": 3.0}, extras)

	extras, err = ExtractExtraProperties([]byte(`{"a":"1","x":2}`), &S{}, "x")
	require.NoError(t, err)
	assert.Empty(t, extras, "excluded keys are not extras")
}
