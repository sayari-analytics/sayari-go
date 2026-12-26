package sdk

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/client"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/sayari-analytics/sayari-go/generated/go/option"
)

func writeCSV(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "entities.csv")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func resolvedTo(entityID string) reply {
	return okJSON(fmt.Sprintf(`{"fields":{},"data":[{"entity_id":%q,"label":"x","profile":"corporate","score":90,"type":"company"}]}`, entityID))
}

func summaryFor(entityID string, risky bool) reply {
	risk := `{}`
	if risky {
		risk = `{"sanctioned":{"value":true,"metadata":{},"level":"critical"}}`
	}
	return okJSON(fmt.Sprintf(`{"id":%q,"label":"label-%s","degree":1,"closed":false,"entity_url":"/v1/entity/%s","pep":false,"psa_count":0,"sanctioned":%t,"type":"company","identifiers":[],"countries":[],"addresses":[],"relationship_count":{},"risk":%s}`,
		entityID, entityID, entityID, risky, risk))
}

func ids(summaries []*sayari.EntitySummaryResponse) []string {
	out := make([]string, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, s.Id)
	}
	sort.Strings(out)
	return out
}

func TestScreenCSVEntities_ClassifiesRiskyNonRiskyAndUnresolved(t *testing.T) {
	api := newFakeAPI(t, tokenReply("tok", 86400))
	api.resolve = func(q url.Values) reply {
		switch q.Get("name") {
		case "Risky Co":
			return resolvedTo("ent-risky")
		case "Clean Co":
			return resolvedTo("ent-clean")
		default:
			return okJSON(`{"fields":{},"data":[]}`)
		}
	}
	api.summary = func(id string) reply { return summaryFor(id, id == "ent-risky") }
	conn, _ := connectFake(t, api)

	path := writeCSV(t, "Name,Address,Country,Type\n"+
		"Risky Co,1 Bad St,RUS,company\n"+
		"Clean Co,2 Good St,CAN,company\n"+
		"Nobody,3 Nowhere,USA,person\n")

	risky, clean, unresolved, err := conn.ScreenCSVEntities(context.Background(), path)
	require.NoError(t, err)

	require.Len(t, risky, 1)
	assert.Equal(t, "ent-risky", risky[0].Id)
	assert.Contains(t, risky[0].Risk, sayari.RiskSanctioned)
	require.Len(t, clean, 1)
	assert.Equal(t, "ent-clean", clean[0].Id)
	assert.Empty(t, clean[0].Risk)
	assert.Equal(t, [][]string{{"Nobody", "3 Nowhere", "USA", "person"}}, unresolved)

	resolves := api.recorded("/v1/resolution")
	require.Len(t, resolves, 3)
	assert.Equal(t, url.Values{
		"name":    {"Risky Co"},
		"address": {"1 Bad St"},
		"country": {"RUS"},
		"type":    {"company"},
	}, resolves[0].Query)
	assert.Equal(t, "tok", resolves[0].Header.Get("Authorization"))

	summaries := api.recorded("/v1/entity_summary/")
	require.Len(t, summaries, 2)
	assert.Equal(t, "/v1/entity_summary/ent-risky", summaries[0].Path)
	assert.Equal(t, "/v1/entity_summary/ent-clean", summaries[1].Path)
}

func TestScreenCSVEntities_MapsEveryResolutionColumn(t *testing.T) {
	api := newFakeAPI(t, tokenReply("tok", 86400))
	api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
	api.summary = func(id string) reply { return summaryFor(id, false) }
	conn, _ := connectFake(t, api)

	path := writeCSV(t, "NAME,Address,Address,Date Of Birth,Contact,Identifier,Identifier\n"+
		"Jane Doe,1 Main St,Springfield,1970-01-01,jane@example.com,USA_AK_ENTITY_NO,arg_igj_number\n")

	_, clean, unresolved, err := conn.ScreenCSVEntities(context.Background(), path)
	require.NoError(t, err)
	require.Len(t, clean, 1)
	assert.Empty(t, unresolved)

	resolves := api.recorded("/v1/resolution")
	require.Len(t, resolves, 1)
	q := resolves[0].Query
	assert.Equal(t, []string{"Jane Doe"}, q["name"])
	assert.Equal(t, []string{"1 Main St", "Springfield"}, q["address"])
	assert.Equal(t, []string{"1970-01-01"}, q["date_of_birth"])
	assert.Equal(t, []string{"jane@example.com"}, q["contact"])
	assert.Equal(t, []string{"usa_ak_entity_no", "arg_igj_number"}, q["identifier"])
}

func TestResolveEntity_IdentifierTypes(t *testing.T) {
	api := newFakeAPI(t, tokenReply("tok", 86400))
	api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
	conn, _ := connectFake(t, api)
	colMap := map[string][]int{identifier: {0}}

	t.Run("strong identifier type", func(t *testing.T) {
		before := len(api.recorded("/v1/resolution"))
		id, err := resolveEntity(context.Background(), conn, colMap, csvRow{line: 2, fields: []string{"usa_ak_entity_no"}})
		require.NoError(t, err)
		assert.Equal(t, "ent-1", id)
		reqs := api.recorded("/v1/resolution")
		require.Len(t, reqs, before+1)
		assert.Equal(t, []string{"usa_ak_entity_no"}, reqs[before].Query["identifier"])
	})

	t.Run("weak identifier type", func(t *testing.T) {
		before := len(api.recorded("/v1/resolution"))
		_, err := resolveEntity(context.Background(), conn, colMap, csvRow{line: 3, fields: []string{"ARG_IGJ_NUMBER"}})
		require.NoError(t, err)
		reqs := api.recorded("/v1/resolution")
		require.Len(t, reqs, before+1)
		assert.Equal(t, []string{"arg_igj_number"}, reqs[before].Query["identifier"])
	})

	t.Run("unknown identifier type is rejected before calling the API", func(t *testing.T) {
		before := len(api.recorded("/v1/resolution"))
		_, err := resolveEntity(context.Background(), conn, colMap, csvRow{line: 4, fields: []string{"not_an_identifier"}})
		var cellErr *InvalidCellError
		require.ErrorAs(t, err, &cellErr)
		assert.Equal(t, InvalidCellError{Line: 4, Column: 1, Field: identifier}, *cellErr)
		assert.NotContains(t, err.Error(), "not_an_identifier")
		assert.Len(t, api.recorded("/v1/resolution"), before)
	})
}

func TestScreenCSVEntities_InputErrors(t *testing.T) {
	tests := []struct {
		name    string
		csv     *string
		wantErr func(t *testing.T, err error)
	}{
		{
			name: "missing file",
			csv:  nil,
			wantErr: func(t *testing.T, err error) {
				assert.ErrorIs(t, err, os.ErrNotExist)
			},
		},
		{
			name: "empty file has no header",
			csv:  strPtr(""),
			wantErr: func(t *testing.T, err error) {
				assert.ErrorIs(t, err, ErrMissingHeader)
			},
		},
		{
			name: "ragged rows are malformed CSV",
			csv:  strPtr("Name,Country\nAcme\n"),
			wantErr: func(t *testing.T, err error) {
				var parseErr *csv.ParseError
				assert.ErrorAs(t, err, &parseErr)
			},
		},
		{
			name: "unknown header column",
			csv:  strPtr("Name,Favourite Colour\nAcme,blue\n"),
			wantErr: func(t *testing.T, err error) {
				assert.EqualError(t, err, "column 'favouritecolour' does not match to resolution field")
			},
		},
		{
			name: "invalid country",
			csv:  strPtr("Name,Country\nAcme,Atlantis\n"),
			wantErr: func(t *testing.T, err error) {
				assert.EqualError(t, err, "CSV line 2, column 2 (country): value is not a valid country")
			},
		},
		{
			name: "invalid entity type",
			csv:  strPtr("Name,Type\nAcme,spaceship\n"),
			wantErr: func(t *testing.T, err error) {
				assert.EqualError(t, err, "CSV line 2, column 2 (type): value is not a valid type")
			},
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, tokenReply("tok", 86400))
			api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
			api.summary = func(id string) reply { return summaryFor(id, false) }
			conn, _ := connectFake(t, api)

			path := filepath.Join(t.TempDir(), "missing.csv")
			if tc.csv != nil {
				path = writeCSV(t, *tc.csv)
			}
			risky, clean, unresolved, err := conn.ScreenCSVEntities(context.Background(), path)
			require.Error(t, err)
			tc.wantErr(t, err)
			assert.Nil(t, risky)
			assert.Nil(t, clean)
			assert.Nil(t, unresolved)
			assert.Empty(t, api.recorded("/v1/"), "no API call should be made for invalid input")
		})
	}
}

func strPtr(s string) *string { return &s }

func TestScreenCSVEntities_APIErrorsAbortTheScreen(t *testing.T) {
	t.Run("resolution 401", func(t *testing.T) {
		api := newFakeAPI(t, tokenReply("tok", 86400))
		api.resolve = func(url.Values) reply {
			return reply{status: http.StatusUnauthorized, body: `{"status":401,"message":["expired"],"success":false}`}
		}
		conn, _ := connectFake(t, api)

		_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, "Name\nA\nB\nC\n"))
		var unauthorized *sayari.Unauthorized
		require.ErrorAs(t, err, &unauthorized)
		assert.Equal(t, http.StatusUnauthorized, unauthorized.StatusCode)
		assert.Len(t, api.recorded("/v1/resolution"), 1, "the screen must stop at the first hard error")
	})

	t.Run("entity summary 404 without a name column", func(t *testing.T) {
		api := newFakeAPI(t, tokenReply("tok", 86400))
		api.resolve = func(url.Values) reply { return resolvedTo("ent-gone") }
		api.summary = func(string) reply {
			return reply{status: http.StatusNotFound, body: `{"status":404,"message":["entity not found"],"success":false}`}
		}
		conn, _ := connectFake(t, api)

		_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, "Address\n1 Main St\n2 Main St\n"))
		var notFound *sayari.NotFound
		require.ErrorAs(t, err, &notFound)
		assert.Equal(t, http.StatusNotFound, notFound.StatusCode)
		require.NotNil(t, notFound.Body)
		assert.Equal(t, []string{"entity not found"}, notFound.Body.Message)
		assert.Len(t, api.recorded("/v1/entity_summary/"), 1)
	})
}

func TestScreenCSVEntities_NullResponseBodiesAbortTheScreen(t *testing.T) {
	t.Run("resolution", func(t *testing.T) {
		api := newFakeAPI(t, tokenReply("tok", 86400))
		api.resolve = func(url.Values) reply { return okJSON(`null`) }
		conn, _ := connectFake(t, api)

		_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, "Name\nA\n"))
		require.ErrorIs(t, err, ErrEmptyResponse)
		assert.Contains(t, err.Error(), "CSV line 2")
	})

	t.Run("resolution with a null match", func(t *testing.T) {
		api := newFakeAPI(t, tokenReply("tok", 86400))
		api.resolve = func(url.Values) reply { return okJSON(`{"fields":{},"data":[null]}`) }
		conn, _ := connectFake(t, api)

		_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, "Name\nA\n"))
		require.ErrorIs(t, err, ErrEmptyResponse)
	})

	t.Run("entity summary", func(t *testing.T) {
		api := newFakeAPI(t, tokenReply("tok", 86400))
		api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
		api.summary = func(string) reply { return okJSON(`null`) }
		conn, _ := connectFake(t, api)

		_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, "Name\nA\n"))
		require.ErrorIs(t, err, ErrEmptyResponse)
		assert.Contains(t, err.Error(), "CSV line 2")
		assert.Contains(t, err.Error(), "ent-1")
	})
}

func TestScreenCSVEntities_ReportsPhysicalLineNumbers(t *testing.T) {
	tests := []struct {
		name, csv string
		wantLine  int
	}{
		{"blank line before the row", "Name,Country\n\nAcme,Atlantis\n", 3},
		{"quoted multiline field in an earlier row", "Name,Country\n\"Multi\nLine\",USA\nAcme,Atlantis\n", 4},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, tokenReply("tok", 86400))
			api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
			api.summary = func(id string) reply { return summaryFor(id, false) }
			conn, _ := connectFake(t, api)

			_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, tc.csv))
			var cellErr *InvalidCellError
			require.ErrorAs(t, err, &cellErr)
			assert.Equal(t, tc.wantLine, cellErr.Line)
		})
	}
}

func TestScreenCSVEntities_CancelledContext(t *testing.T) {
	api := newFakeAPI(t, tokenReply("tok", 86400))
	api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
	api.summary = func(id string) reply { return summaryFor(id, false) }
	conn, _ := connectFake(t, api)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	risky, clean, unresolved, err := conn.ScreenCSVEntities(ctx, writeCSV(t, "Name\nA\nB\n"))
	assert.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, risky)
	assert.Nil(t, clean)
	assert.Nil(t, unresolved)
	assert.Empty(t, api.recorded("/v1/"), "a cancelled screen must not call the API")

	_, _, _, err = conn.ScreenCSVEntities(ctx, filepath.Join(t.TempDir(), "missing.csv"))
	assert.ErrorIs(t, err, context.Canceled, "a cancelled screen must not read the CSV")
}

func TestScreenCSVEntities_RedirectErrorsCarryNoCellValues(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":86400,"token_type":"Bearer"}`))
	})
	mux.HandleFunc("/v1/resolution", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/%ZZ?name=Jane+Q+Sensitive")
		w.WriteHeader(http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := connect("id", "secret", srv.URL, newFakeTimer().after, tokenRequestTimeout)
	require.NoError(t, err)
	logs := captureLog(t)

	_, _, _, err = conn.ScreenCSVEntities(context.Background(), writeCSV(t, "Name\nJane Q Sensitive\n"))

	var urlErr *url.Error
	require.ErrorAs(t, err, &urlErr)
	assert.Contains(t, urlErr.URL, "/v1/resolution")
	for _, text := range []string{err.Error(), logs.String()} {
		assert.NotContains(t, text, "Sensitive")
		assert.NotContains(t, text, "%ZZ")
	}
	var cause redactedCause
	require.ErrorAs(t, err, &cause, "the original cause must stay reachable")
	assert.Contains(t, cause.cause.Error(), "Location", "the unredacted cause is what net/http produced")
}

func TestRedactedCause_KeepsNetworkAndContextErrorsReadable(t *testing.T) {
	assert.Equal(t, context.Canceled.Error(), redactedCause{cause: context.Canceled}.Error())
	assert.Equal(t, context.DeadlineExceeded.Error(), redactedCause{cause: context.DeadlineExceeded}.Error())
	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	assert.Equal(t, opErr.Error(), redactedCause{cause: opErr}.Error())
	assert.NotContains(t, redactedCause{cause: errors.New("secret")}.Error(), "secret")
	assert.ErrorIs(t, redactedCause{cause: context.Canceled}, context.Canceled)
}

// cancelOnFinalRetry cancels the caller's context when the last retryable response comes back. The generated retrier
// then backs off and, with its attempts used up, returns the earlier *core.APIError even though the caller has
// cancelled: the worker holds an API error at the moment the cancellation lands.
type cancelOnFinalRetry struct {
	base   core.HTTPClient
	cancel context.CancelFunc
	calls  int32
}

func (c *cancelOnFinalRetry) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.base.Do(req)
	if err == nil && strings.Contains(req.URL.Path, "/entity_summary/") && atomic.AddInt32(&c.calls, 1) == 2 {
		c.cancel()
	}
	return resp, err
}

func TestScreenCSVEntities_CancellationWinsOverWorkerError(t *testing.T) {
	// Without the ctx-first check the worker's API error and the context error are equally likely, so many parallel
	// rounds make a regression fail with overwhelming probability.
	for i := 0; i < 12; i++ {
		t.Run(fmt.Sprintf("round-%d", i), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			api := newFakeAPI(t, tokenReply("tok", 86400))
			api.resolve = func(url.Values) reply { return resolvedTo("ent-1") }
			api.summary = func(string) reply {
				return reply{status: http.StatusServiceUnavailable, body: `{"status":503,"message":["boom"],"success":false}`}
			}
			conn, _ := connectFake(t, api)
			conn.Client = client.NewClient(
				option.WithBaseURL(api.URL()),
				option.WithHTTPClient(&cancelOnFinalRetry{base: authorizedTransport(http.DefaultClient, conn.tokens), cancel: cancel}),
			)

			_, _, _, err := conn.ScreenCSVEntities(ctx, writeCSV(t, "Name\nA\n"))
			assert.ErrorIs(t, err, context.Canceled)
			var apiErr *core.APIError
			assert.False(t, errors.As(err, &apiErr), "cancellation must not surface as the worker's API error: %v", err)
		})
	}
}

func TestScreenCSVEntities_ReturnsEveryResult(t *testing.T) {
	const rows = 40
	api := newFakeAPI(t, tokenReply("tok", 86400))
	api.resolve = func(q url.Values) reply {
		name := q.Get("name")
		if strings.HasPrefix(name, "unresolved") {
			return okJSON(`{"fields":{},"data":[]}`)
		}
		return resolvedTo("ent-" + name)
	}
	api.summary = func(id string) reply { return summaryFor(id, strings.HasPrefix(id, "ent-risky")) }
	conn, _ := connectFake(t, api)

	var b strings.Builder
	b.WriteString("Name\n")
	var wantRisky, wantClean []string
	var wantUnresolved [][]string
	for i := 0; i < rows; i++ {
		var name string
		switch i % 3 {
		case 0:
			name = fmt.Sprintf("risky%02d", i)
			wantRisky = append(wantRisky, "ent-"+name)
		case 1:
			name = fmt.Sprintf("clean%02d", i)
			wantClean = append(wantClean, "ent-"+name)
		default:
			name = fmt.Sprintf("unresolved%02d", i)
			wantUnresolved = append(wantUnresolved, []string{name})
		}
		b.WriteString(name + "\n")
	}

	risky, clean, unresolved, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, b.String()))
	require.NoError(t, err)
	assert.Equal(t, wantRisky, ids(risky))
	assert.Equal(t, wantClean, ids(clean))
	assert.Equal(t, wantUnresolved, unresolved)
}

func TestMapCSV(t *testing.T) {
	colMap := map[string][]int{}
	require.NoError(t, mapCSV([]string{"Name", " Country ", "name", "Date of Birth"}, colMap))
	assert.Equal(t, map[string][]int{
		name:        {0, 2},
		country:     {1},
		dateOfBirth: {3},
	}, colMap)

	err := mapCSV([]string{"Name", "Email"}, map[string][]int{})
	assert.EqualError(t, err, "column 'email' does not match to resolution field")
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

func TestScreenCSVEntities_LogsAndErrorsCarryNoCellValues(t *testing.T) {
	sensitive := []string{"Jane Q Sensitive", "42 Private Lane", "jane@secret.example", "1961-07-04", "P1234567", "Atlantis", "spaceship"}
	assertClean := func(t *testing.T, texts ...string) {
		t.Helper()
		for _, text := range texts {
			for _, v := range sensitive {
				assert.NotContains(t, text, v)
			}
		}
	}

	t.Run("entity summary failure", func(t *testing.T) {
		api := newFakeAPI(t, tokenReply("tok", 86400))
		api.resolve = func(url.Values) reply { return resolvedTo("ent-7") }
		api.summary = func(string) reply {
			return reply{status: http.StatusNotFound, body: `{"status":404,"message":["entity not found"],"success":false}`}
		}
		conn, _ := connectFake(t, api)
		logs := captureLog(t)

		_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t,
			"Name,Address,Contact,Date of Birth\n"+strings.Join(sensitive[:4], ",")+"\n"))
		require.Error(t, err)
		out := logs.String()
		assert.Contains(t, out, "CSV line 2")
		assert.Contains(t, out, "ent-7")
		assertClean(t, out, err.Error())
	})

	t.Run("resolution transport failure", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":86400,"token_type":"Bearer"}`))
		})
		mux.HandleFunc("/v1/resolution", func(w http.ResponseWriter, _ *http.Request) {
			if netConn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = netConn.Close()
			}
		})
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		conn, err := connect("id", "secret", srv.URL, newFakeTimer().after, tokenRequestTimeout)
		require.NoError(t, err)
		logs := captureLog(t)

		_, _, _, err = conn.ScreenCSVEntities(context.Background(), writeCSV(t,
			"Name,Address,Contact,Date of Birth,Identifier\n"+strings.Join(sensitive[:4], ",")+",aer_free_zone_license\n"))
		var urlErr *url.Error
		require.ErrorAs(t, err, &urlErr)
		assert.Contains(t, urlErr.URL, "/v1/resolution")
		assert.NotContains(t, urlErr.URL, "?")
		for _, v := range append(sensitive[:4], "aer_free_zone_license") {
			assert.NotContains(t, err.Error(), url.QueryEscape(v))
		}
		assertClean(t, logs.String(), err.Error())
	})

	invalidCells := []struct {
		name, csv string
		want      InvalidCellError
	}{
		{"identifier value instead of a type", "Name,Identifier\nJane Q Sensitive,P1234567\n", InvalidCellError{Line: 2, Column: 2, Field: identifier}},
		{"country", "Address,Country\n42 Private Lane,Atlantis\n", InvalidCellError{Line: 2, Column: 2, Field: country}},
		{"entity type", "Contact,Type\njane@secret.example,spaceship\n", InvalidCellError{Line: 2, Column: 2, Field: entityType}},
	}
	for _, tc := range invalidCells {
		tc := tc
		t.Run("invalid "+tc.name, func(t *testing.T) {
			api := newFakeAPI(t, tokenReply("tok", 86400))
			conn, _ := connectFake(t, api)
			logs := captureLog(t)

			_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t, tc.csv))
			var cellErr *InvalidCellError
			require.ErrorAs(t, err, &cellErr)
			assert.Equal(t, tc.want, *cellErr)
			assertClean(t, logs.String(), err.Error())
		})
	}
}

func TestScreenCSVEntities_ResolutionErrorBodiesCarryNoRequestValues(t *testing.T) {
	sensitive := []string{"Jane Q Sensitive", "42 Private Lane", "jane@secret.example", "1961-07-04"}
	echoed := func(status int) string {
		return fmt.Sprintf(`{"status":%d,"message":["bad value Jane Q Sensitive for name","address \"42 PRIVATE LANE\" not found","contact jane%%40secret.example (jane@secret.example) rejected","dob 1961-07-04"],"success":false}`, status)
	}
	cases := []struct {
		name       string
		reply      reply
		wantStatus int
		wantInErr  string
	}{
		{"typed 400 echoing the request", reply{http.StatusBadRequest, echoed(400)}, 400, "bad value"},
		{"untyped 503 echoing the request", reply{http.StatusServiceUnavailable, echoed(503)}, 503, "bad value"},
		{"plain text body", reply{http.StatusInternalServerError, "upstream failed on query name=Jane+Q+Sensitive&address=42%20Private%20Lane"}, 500, "upstream failed"},
		{"oversized body", reply{http.StatusBadRequest, `{"message":["` + strings.Repeat("x", 100000) + ` Jane Q Sensitive"]}`}, 400, "(truncated)"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, tokenReply("tok", 86400))
			api.resolve = func(url.Values) reply { return tc.reply }
			conn, _ := connectFake(t, api)
			logs := captureLog(t)

			_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t,
				"Name,Address,Contact,Date of Birth\n"+strings.Join(sensitive, ",")+"\n"))
			require.Error(t, err)

			for _, text := range []string{err.Error(), logs.String()} {
				lowered := strings.ToLower(text)
				for _, v := range sensitive {
					for _, variant := range []string{v, url.QueryEscape(v), url.PathEscape(v), strings.ReplaceAll(v, "@", "%40")} {
						assert.NotContains(t, lowered, strings.ToLower(variant))
					}
				}
			}
			assert.Less(t, len(err.Error()), 2*maxErrorMessageRunes, "error text must be bounded")
			assert.Contains(t, err.Error(), fmt.Sprint(tc.wantStatus), "status stays visible")
			assert.Contains(t, err.Error(), tc.wantInErr, "a safe message stays visible")

			var apiErr *core.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.wantStatus, apiErr.StatusCode)
			for _, v := range sensitive {
				assert.NotContains(t, apiErr.Error(), v)
			}
			if tc.wantStatus == http.StatusBadRequest {
				var badRequest *sayari.BadRequest
				require.ErrorAs(t, err, &badRequest)
				assert.Nil(t, badRequest.Body, "the parsed body repeats the server text")
			}
		})
	}
}

func TestSanitizeResolutionError(t *testing.T) {
	values := []string{"Jane Q Sensitive", "x", " ", "", "Jane"}

	t.Run("bare API error is rebuilt with scrubbed text", func(t *testing.T) {
		in := core.NewAPIError(422, errors.New("name Jane Q Sensitive and JANE\nare\tinvalid"))
		out := sanitizeResolutionError(in, values)
		var apiErr *core.APIError
		require.ErrorAs(t, out, &apiErr)
		assert.Equal(t, 422, apiErr.StatusCode)
		assert.Equal(t, "422: name [redacted] and [redacted] are invalid", out.Error())
		assert.Contains(t, in.Error(), "Jane Q Sensitive", "the caller's original error is not mutated")
	})

	t.Run("API error without a body keeps its status", func(t *testing.T) {
		out := sanitizeResolutionError(core.NewAPIError(502, nil), values)
		assert.Equal(t, "502", out.Error())
	})

	t.Run("a wrapped API error is rescrubbed as text and still unwraps", func(t *testing.T) {
		in := fmt.Errorf("resolution failed: %w", core.NewAPIError(400, errors.New("Jane Q Sensitive")))
		out := sanitizeResolutionError(in, values)
		assert.NotContains(t, out.Error(), "Jane")
		assert.Contains(t, out.Error(), "400")
		var apiErr *core.APIError
		require.ErrorAs(t, out, &apiErr)
		assert.Equal(t, 400, apiErr.StatusCode)
	})

	t.Run("cancellation passes through untouched", func(t *testing.T) {
		out := sanitizeResolutionError(context.Canceled, values)
		assert.Equal(t, context.Canceled, out)
	})

	t.Run("single-character values are left alone", func(t *testing.T) {
		out := sanitizeResolutionError(core.NewAPIError(400, errors.New("x marks the spot")), []string{"x"})
		assert.Equal(t, "400: x marks the spot", out.Error())
	})

	t.Run("text is bounded on rune boundaries and stripped of control characters", func(t *testing.T) {
		long := strings.Repeat("é", maxErrorMessageRunes+50) + "\x00\x1b[31m"
		out := sanitizeResolutionError(core.NewAPIError(500, errors.New(long)), nil)
		assert.True(t, utf8.ValidString(out.Error()))
		assert.Contains(t, out.Error(), "(truncated)")
		assert.NotContains(t, out.Error(), "\x1b")
	})
}
