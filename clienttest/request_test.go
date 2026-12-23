package clienttest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

const searchResponse = `{
	"limit": 2,
	"offset": 4,
	"next": true,
	"size": {"count": 1234, "qualifier": "gte"},
	"data": [{"id": "ent-1", "label": "Acme Holdings"}],
	"request_id": "req-77"
}`

func TestSearchEntity_EncodesQueryAndBodyAndDecodesResponse(t *testing.T) {
	srv := newServer(t, always(http.StatusOK, searchResponse))
	c := srv.newClient()

	resp, err := c.Search.SearchEntity(context.Background(), &sayari.SearchEntity{
		Limit:  sayari.Int(2),
		Offset: sayari.Int(4),
		Q:      "acme & sons",
		Fields: []sayari.SearchField{sayari.SearchFieldName, sayari.SearchFieldIdentifier},
		Filter: &sayari.FilterList{Country: []sayari.Country{sayari.CountryCan}, State: []string{"Ontario"}},
		Facets: sayari.Bool(true),
	})
	require.NoError(t, err)

	reqs := srv.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, http.MethodPost, reqs[0].Method)
	assert.Equal(t, url.Values{"limit": {"2"}, "offset": {"4"}}, reqs[0].Query, "pagination goes in the query string")
	assert.JSONEq(t, `{
		"q": "acme & sons",
		"fields": ["name", "identifier"],
		"filter": {"country": ["CAN"], "state": ["Ontario"]},
		"facets": true
	}`, string(reqs[0].Body), "search terms go in the JSON body")

	assert.Equal(t, 2, resp.Limit)
	assert.Equal(t, 4, resp.Offset)
	assert.True(t, resp.Next)
	require.NotNil(t, resp.Size)
	assert.Equal(t, 1234, resp.Size.Count)
	assert.Equal(t, sayari.CountQualifierGte, resp.Size.Qualifier)
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "ent-1", resp.Data[0].Id)
	assert.Equal(t, "Acme Holdings", resp.Data[0].Label)
	assert.Equal(t, map[string]interface{}{"request_id": "req-77"}, resp.GetExtraProperties(), "unknown fields are kept as extra properties")
}

func TestSearchEntityGet_EncodesEverythingInTheQuery(t *testing.T) {
	srv := newServer(t, always(http.StatusOK, searchResponse))
	name := sayari.SearchFieldName
	_, err := srv.newClient().Search.SearchEntityGet(context.Background(), &sayari.SearchEntityGet{
		Q:      "acme & sons",
		Limit:  sayari.Int(10),
		Fields: []*sayari.SearchField{&name},
		Facets: sayari.Bool(true),
	})
	require.NoError(t, err)

	reqs := srv.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, http.MethodGet, reqs[0].Method)
	assert.Empty(t, reqs[0].Body)
	assert.Equal(t, url.Values{
		"q":      {"acme & sons"},
		"limit":  {"10"},
		"fields": {"name"},
		"facets": {"true"},
	}, reqs[0].Query)
}

func TestPathParametersAreEscaped(t *testing.T) {
	srv := newServer(t, always(http.StatusOK, `{}`))
	_, err := srv.newClient().Entity.EntitySummary(context.Background(), "a/b c?d")
	require.NoError(t, err)

	reqs := srv.requests()
	require.Len(t, reqs, 1)
	assert.Equal(t, "/v1/entity_summary/a%2Fb%20c%3Fd", reqs[0].RawPath)
	assert.Empty(t, reqs[0].Query, "a '?' in an ID must not start a query string")
}

func TestPerRequestOptions(t *testing.T) {
	t.Run("headers override and extend client headers", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, `{}`))
		c := srv.newClient(option.WithHTTPHeader(http.Header{"Authorization": {"client-token"}, "X-Team": {"a"}}))

		_, err := c.Entity.EntitySummary(context.Background(), "id",
			option.WithHTTPHeader(http.Header{"Authorization": {"request-token"}, "X-Trace": {"t-1"}}))
		require.NoError(t, err)
		_, err = c.Entity.EntitySummary(context.Background(), "id")
		require.NoError(t, err)

		reqs := srv.requests()
		require.Len(t, reqs, 2)
		assert.Equal(t, "request-token", reqs[0].Header.Get("Authorization"))
		assert.Equal(t, "a", reqs[0].Header.Get("X-Team"))
		assert.Equal(t, "t-1", reqs[0].Header.Get("X-Trace"))
		assert.Equal(t, "client-token", reqs[1].Header.Get("Authorization"), "per-request headers must not leak into later calls")
		assert.Empty(t, reqs[1].Header.Get("X-Trace"))
	})

	t.Run("query parameters are appended to encoded ones", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, searchResponse))
		_, err := srv.newClient().Search.SearchEntityGet(context.Background(),
			&sayari.SearchEntityGet{Q: "acme"},
			option.WithQueryParameters(url.Values{"debug": {"1"}}))
		require.NoError(t, err)
		assert.Equal(t, url.Values{"q": {"acme"}, "debug": {"1"}}, srv.requests()[0].Query)
	})

	t.Run("query parameters on an endpoint without a query", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, `{}`))
		_, err := srv.newClient().Entity.EntitySummary(context.Background(), "id",
			option.WithQueryParameters(url.Values{"debug": {"1"}}))
		require.NoError(t, err)
		assert.Equal(t, url.Values{"debug": {"1"}}, srv.requests()[0].Query)
	})

	t.Run("body properties are merged into the JSON body", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, searchResponse))
		_, err := srv.newClient().Search.SearchEntity(context.Background(),
			&sayari.SearchEntity{Q: "acme"},
			option.WithBodyProperties(map[string]interface{}{"experimental": true}))
		require.NoError(t, err)
		assert.JSONEq(t, `{"q":"acme","experimental":true}`, string(srv.requests()[0].Body))
	})

	t.Run("body properties alone form the body of a bodiless request", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, `{}`))
		_, err := srv.newClient().Attributes.DeleteAttribute(context.Background(), "attr-1",
			option.WithBodyProperties(map[string]interface{}{"reason": "duplicate"}))
		require.NoError(t, err)
		assert.JSONEq(t, `{"reason":"duplicate"}`, string(srv.requests()[0].Body))
	})

	t.Run("base URL can be overridden per request", func(t *testing.T) {
		primary := newServer(t, always(http.StatusOK, `{}`))
		secondary := newServer(t, always(http.StatusOK, `{}`))
		_, err := primary.newClient().Entity.EntitySummary(context.Background(), "id", option.WithBaseURL(secondary.URL()))
		require.NoError(t, err)
		assert.Empty(t, primary.requests())
		assert.Len(t, secondary.requests(), 1)
	})

	t.Run("HTTP client can be overridden per request", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, `{}`))
		var clientCalls, requestCalls int
		c := srv.newClient(option.WithHTTPClient(countingClient{n: &clientCalls}))
		_, err := c.Entity.EntitySummary(context.Background(), "id", option.WithHTTPClient(countingClient{n: &requestCalls}))
		require.NoError(t, err)
		_, err = c.Entity.EntitySummary(context.Background(), "id")
		require.NoError(t, err)
		assert.Equal(t, 1, requestCalls)
		assert.Equal(t, 1, clientCalls)
	})
}

// countingClient is a core.HTTPClient that counts the requests it sends.
type countingClient struct{ n *int }

func (c countingClient) Do(r *http.Request) (*http.Response, error) {
	*c.n++
	return http.DefaultClient.Do(r)
}

func TestResponseDecodingFailures(t *testing.T) {
	t.Run("malformed JSON", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, `{"id": `))
		resp, err := srv.newClient().Entity.EntitySummary(context.Background(), "id")
		require.Error(t, err)
		assert.Nil(t, resp)
		var apiErr *core.APIError
		assert.False(t, errors.As(err, &apiErr), "a decode failure is not an API error")
	})

	t.Run("wrong JSON type", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, `{"degree": "three"}`))
		_, err := srv.newClient().Entity.EntitySummary(context.Background(), "id")
		var typeErr *json.UnmarshalTypeError
		require.ErrorAs(t, err, &typeErr)
		assert.Equal(t, "degree", typeErr.Field)
	})

	t.Run("empty body for a required response", func(t *testing.T) {
		srv := newServer(t, always(http.StatusOK, ``))
		_, err := srv.newClient().Entity.EntitySummary(context.Background(), "id")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "the server responded with nothing")
	})

	t.Run("documented status with a non-JSON body falls back to APIError", func(t *testing.T) {
		srv := newServer(t, always(http.StatusNotFound, `<html>gateway page</html>`))
		_, err := srv.newClient().Entity.EntitySummary(context.Background(), "id")
		var notFound *sayari.NotFound
		assert.False(t, errors.As(err, &notFound), "an undecodable body cannot populate NotFound")
		var apiErr *core.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
		assert.Equal(t, "404: <html>gateway page</html>", err.Error())
	})

	t.Run("documented status decodes its body", func(t *testing.T) {
		srv := newServer(t, always(http.StatusNotFound, `{"status":404,"message":["no such entity"],"success":false}`))
		_, err := srv.newClient().Entity.EntitySummary(context.Background(), "id")
		var notFound *sayari.NotFound
		require.ErrorAs(t, err, &notFound)
		require.NotNil(t, notFound.Body)
		assert.Equal(t, 404, notFound.Body.Status)
		assert.Equal(t, []string{"no such entity"}, notFound.Body.Message)
		assert.False(t, notFound.Body.Success)
	})
}
