package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvironments(t *testing.T) {
	assert.Equal(t, "https://api.sayari.com", Environments.Production)
	assert.Equal(t, "https://api.internal.sayari.com", Environments.Dev)
	assert.Equal(t, "https://api.uk.sayari.com", Environments.ProductionUk)
}

func TestPointerHelpers(t *testing.T) {
	assert.Equal(t, true, *Bool(true))
	assert.Equal(t, byte(7), *Byte(7))
	assert.Equal(t, complex64(1+2i), *Complex64(1 + 2i))
	assert.Equal(t, complex128(3+4i), *Complex128(3 + 4i))
	assert.Equal(t, float32(1.5), *Float32(1.5))
	assert.Equal(t, 2.5, *Float64(2.5))
	assert.Equal(t, 1, *Int(1))
	assert.Equal(t, int8(-2), *Int8(-2))
	assert.Equal(t, int16(3), *Int16(3))
	assert.Equal(t, int32(4), *Int32(4))
	assert.Equal(t, int64(5), *Int64(5))
	assert.Equal(t, 'r', *Rune('r'))
	assert.Equal(t, "s", *String("s"))
	assert.Equal(t, uint(6), *Uint(6))
	assert.Equal(t, uint8(7), *Uint8(7))
	assert.Equal(t, uint16(8), *Uint16(8))
	assert.Equal(t, uint32(9), *Uint32(9))
	assert.Equal(t, uint64(10), *Uint64(10))
	assert.Equal(t, uintptr(11), *Uintptr(11))
	id := uuid.New()
	assert.Equal(t, id, *UUID(id))
	now := time.Now()
	assert.Equal(t, now, *Time(now))

	// Each call returns a distinct pointer to a copy.
	v := "x"
	p := String(v)
	*p = "y"
	assert.Equal(t, "x", v)
	assert.NotSame(t, String("a"), String("a"))
}

func TestMustParseDates(t *testing.T) {
	assert.Equal(t, time.Date(2024, 3, 9, 0, 0, 0, 0, time.UTC), MustParseDate("2024-03-09"))
	assert.Equal(t, time.Date(2024, 3, 9, 10, 11, 12, 0, time.UTC), MustParseDateTime("2024-03-09T10:11:12Z"))
	assert.Panics(t, func() { MustParseDate("09/03/2024") })
	assert.Panics(t, func() { MustParseDateTime("yesterday") })
}

func TestFileParam(t *testing.T) {
	fp := NewFileParam(bytes.NewBufferString("payload"), "doc.pdf", "application/pdf")
	assert.Equal(t, "doc.pdf", fp.Name())
	assert.Equal(t, "application/pdf", fp.ContentType())
	b, err := io.ReadAll(fp)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))
}

func TestGetTokenForcesAudienceAndGrantType(t *testing.T) {
	b, err := json.Marshal(&GetToken{ClientId: "id", ClientSecret: "secret"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"client_id":"id","client_secret":"secret","audience":"sayari.com","grant_type":"client_credentials"}`, string(b))

	var g GetToken
	// Caller-supplied audience/grant_type on the wire must not be trusted.
	require.NoError(t, json.Unmarshal([]byte(`{"client_id":"a","client_secret":"b","audience":"evil","grant_type":"password"}`), &g))
	assert.Equal(t, "a", g.ClientId)
	assert.Equal(t, "b", g.ClientSecret)
	assert.Equal(t, "sayari.com", g.Audience())
	assert.Equal(t, "client_credentials", g.GrantType())
	assert.Error(t, json.Unmarshal([]byte(`[]`), &g))
}

func TestAudienceEnum(t *testing.T) {
	a, err := NewAudienceFromString("uk.sayari.com")
	require.NoError(t, err)
	assert.Equal(t, AudienceSayariUk, a)
	_, err = NewAudienceFromString("other")
	assert.Error(t, err)
}

// ProjectEntity pins a literal discriminator: `type` is written as "entity" and
// anything else is rejected on decode.
func TestProjectEntityLiteralType(t *testing.T) {
	var pe ProjectEntity
	require.NoError(t, json.Unmarshal([]byte(`{"type":"entity","extra_x":1}`), &pe))
	assert.Equal(t, map[string]interface{}{"extra_x": 1.0}, pe.GetExtraProperties(), "the type discriminator is not an extra property")

	out, err := json.Marshal(&ProjectEntity{})
	require.NoError(t, err)
	assert.Contains(t, string(out), `"type":"entity"`)

	err = json.Unmarshal([]byte(`{"type":"person"}`), &ProjectEntity{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected entity got person")
	assert.Error(t, json.Unmarshal([]byte(`{}`), &ProjectEntity{}), "missing discriminator is rejected")
	assert.Error(t, json.Unmarshal([]byte(`{"type":5}`), &ProjectEntity{}))
}

func TestOntologySourceDateOnlyEncoding(t *testing.T) {
	var s OntologySource
	require.NoError(t, json.Unmarshal([]byte(`{"date_added":"2023-04-05"}`), &s))
	assert.Equal(t, time.Date(2023, 4, 5, 0, 0, 0, 0, time.UTC), s.DateAdded)

	b, err := json.Marshal(&s)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"date_added":"2023-04-05"`)

	assert.Error(t, json.Unmarshal([]byte(`{"date_added":"05/04/2023"}`), &OntologySource{}))
	assert.Error(t, json.Unmarshal([]byte(`{"date_added":7}`), &OntologySource{}))
	assert.Error(t, json.Unmarshal([]byte(`"x"`), &OntologySource{}))
}

// Request wrappers serialise only their Body; query-only fields never leak
// into the JSON payload.
func TestRequestWrappersMarshalOnlyBody(t *testing.T) {
	limit := 5
	llm := true
	body := &ResolutionBody{}
	for name, w := range map[string]json.Marshaler{
		"ResolutionPost":      &ResolutionPost{Limit: &limit, EnableLlmClean: &llm, Body: body},
		"ResolutionPersisted": &ResolutionPersisted{Limit: &limit, Body: body},
	} {
		b, err := w.MarshalJSON()
		require.NoError(t, err, name)
		assert.NotContains(t, string(b), "limit", name)
		assert.NotContains(t, string(b), "enable_llm_clean", name)
	}

	cw := &CreateResolvedProjectEntityRequestWrapper{EnableLlmClean: &llm, Body: &CreateResolvedProjectEntityRequest{}}
	b, err := cw.MarshalJSON()
	require.NoError(t, err)
	assert.NotContains(t, string(b), "enable_llm_clean")

	var rp ResolutionPost
	require.NoError(t, rp.UnmarshalJSON([]byte(`{}`)))
	assert.NotNil(t, rp.Body)
	assert.Error(t, rp.UnmarshalJSON([]byte(`"nope"`)))
	var rpp ResolutionPersisted
	require.NoError(t, rpp.UnmarshalJSON([]byte(`{}`)))
	assert.NotNil(t, rpp.Body)
	assert.Error(t, rpp.UnmarshalJSON([]byte(`7`)))
	var cwu CreateResolvedProjectEntityRequestWrapper
	require.NoError(t, cwu.UnmarshalJSON([]byte(`{}`)))
	assert.NotNil(t, cwu.Body)
	assert.Error(t, cwu.UnmarshalJSON([]byte(`7`)))
}

// The typed API errors bind an HTTP status to the decoded body and unwrap to
// the *core.APIError the transport attaches.
func TestTypedAPIErrors(t *testing.T) {
	type errCase struct {
		name   string
		status int
		newErr func() (json.Unmarshaler, json.Marshaler, interface{ Unwrap() error })
	}
	mk := func(name string, status int, e interface {
		json.Unmarshaler
		json.Marshaler
		Unwrap() error
	}) errCase {
		return errCase{name: name, status: status, newErr: func() (json.Unmarshaler, json.Marshaler, interface{ Unwrap() error }) { return e, e, e }}
	}
	cases := []errCase{
		mk("BadGateway", 502, &BadGateway{APIError: &core.APIError{}}),
		mk("BadRequest", 400, &BadRequest{APIError: &core.APIError{}}),
		mk("ConnectionError", 520, &ConnectionError{APIError: &core.APIError{}}),
		mk("InternalServerError", 500, &InternalServerError{APIError: &core.APIError{}}),
		mk("MethodNotAllowed", 405, &MethodNotAllowed{APIError: &core.APIError{}}),
		mk("NotAcceptable", 406, &NotAcceptable{APIError: &core.APIError{}}),
		mk("NotFound", 404, &NotFound{APIError: &core.APIError{}}),
		mk("RateLimitExceeded", 429, &RateLimitExceeded{APIError: &core.APIError{}}),
		mk("Unauthorized", 401, &Unauthorized{APIError: &core.APIError{}}),
		mk("UnprocessableContent", 422, &UnprocessableContent{APIError: &core.APIError{}}),
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			u, m, w := tc.newErr()
			body := `{"status":` + "1" + `,"message":["m"],"success":false}`
			switch tc.name {
			case "BadGateway", "BadRequest", "ConnectionError", "InternalServerError", "RateLimitExceeded", "Unauthorized":
				body = `{"anything":"goes"}` // interface{} bodies
			}
			require.NoError(t, u.UnmarshalJSON([]byte(body)))
			ae, ok := w.Unwrap().(*core.APIError)
			require.True(t, ok)
			assert.Equal(t, tc.status, ae.StatusCode)
			out, err := m.MarshalJSON()
			require.NoError(t, err)
			assert.JSONEq(t, body, string(out))
			assert.True(t, errors.Is(w.(error), ae) || w.Unwrap() == error(ae))
		})
	}

	// Typed bodies reject malformed payloads.
	assert.Error(t, (&NotFound{APIError: &core.APIError{}}).UnmarshalJSON([]byte(`"str"`)))
	assert.Error(t, (&UnprocessableContent{APIError: &core.APIError{}}).UnmarshalJSON([]byte(`[1]`)))
	assert.Error(t, (&MethodNotAllowed{APIError: &core.APIError{}}).UnmarshalJSON([]byte(`7`)))
	assert.Error(t, (&NotAcceptable{APIError: &core.APIError{}}).UnmarshalJSON([]byte(`7`)))
}
