package sdk

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sayari "github.com/sayari-analytics/sayari-go/generated/go"
	"github.com/sayari-analytics/sayari-go/generated/go/core"
)

func TestSanitizeResolutionError_EncodedAndSplitEchoes(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		body   string
		leaked []string
	}{
		{"JSON unicode escapes", []string{"张三"}, `{"message":"unknown name \u5f20\u4e09"}`, []string{`\u5f20`, "张三"}},
		{"JSON surrogate pair escapes", []string{"Zoë 😀 Smith"}, `bad "Zo\u00eb \ud83d\ude00 Smith"`, []string{"ud83d", "Smith"}},
		{"percent encoded twice", []string{"Jane Sensitive"}, "name=Jane%2520Sensitive", []string{"Sensitive"}},
		{"HTML entities", []string{"Jane Sensitive"}, "name Jane&#32;Sensitive", []string{"Sensitive"}},
		{"split by newline and tab", []string{"Jane Q Sensitive"}, "name Jane\nQ\tSensitive is invalid", []string{"Sensitive"}},
		{"split inside a word", []string{"Jane Sensitive"}, "name Jane Sen\nsitive is invalid", []string{"sitive"}},
		{"JSON escaped newline between words", []string{"Jane Sensitive"}, `name Jane\nSensitive`, []string{"Sensitive"}},
		{"different spacing and punctuation", []string{"Jane Q. Sensitive"}, "name jane-q-sensitive", []string{"sensitive"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := sanitizeResolutionError(core.NewAPIError(422, errors.New(tc.body)), tc.values)
			var apiErr *core.APIError
			require.ErrorAs(t, out, &apiErr)
			assert.Equal(t, 422, apiErr.StatusCode)
			assert.Contains(t, out.Error(), "422")
			for _, leaked := range tc.leaked {
				assert.NotContains(t, out.Error(), leaked)
			}
		})
	}

	t.Run("a wrapped API error that cannot be proven clean keeps only its status", func(t *testing.T) {
		in := errors.Join(errors.New("resolution failed"), core.NewAPIError(400, errors.New(`name \u5f20\u4e09`)))
		out := sanitizeResolutionError(in, []string{"张三"})
		assert.Equal(t, "400: "+withheldText, out.Error())
		assert.ErrorIs(t, out, in)
	})

	t.Run("a non-API error that cannot be proven clean is withheld", func(t *testing.T) {
		out := sanitizeResolutionError(errors.New(`lookup \u5f20\u4e09 failed`), []string{"张三"})
		assert.Equal(t, withheldText, out.Error())
	})

	t.Run("text that does not mention a value is kept", func(t *testing.T) {
		out := sanitizeResolutionError(core.NewAPIError(422, errors.New(`field \u0022dob\u0022 is required`)), []string{"张三", "Jane Sensitive"})
		assert.Equal(t, `422: field \u0022dob\u0022 is required`, out.Error())
	})
}

func TestNewValueScrubber_InvalidUTF8DoesNotPanic(t *testing.T) {
	// a Latin-1 byte in a CSV cell is valid CSV but invalid UTF-8, which regexp.MustCompile panics on
	values := []string{"Andr\xe9 Sensitive", "\xff\xfe"}
	require.NotPanics(t, func() {
		out := sanitizeResolutionError(core.NewAPIError(500, errors.New("bad name Andr Sensitive")), values)
		assert.NotContains(t, out.Error(), "Sensitive")
		assert.Contains(t, out.Error(), "500")
	})
}

func TestValueScrubber_FailClosed(t *testing.T) {
	scrubber := &valueScrubber{failClosed: true}
	assert.Equal(t, withheldText, scrubber.message("anything at all"))
	assert.Equal(t, "", scrubber.message(""), "nothing to withhold")
	assert.True(t, scrubber.contains("anything at all"))
}

func TestDecodeJSONEscapes(t *testing.T) {
	assert.Equal(t, `a"b\c/d e`, decodeJSONEscapes(`a\"b\\c\/d\te`))
	assert.Equal(t, `\u12`, decodeJSONEscapes(`\u12`), "truncated escape is left alone")
	assert.Equal(t, `\uzzzz`, decodeJSONEscapes(`\uzzzz`), "non-hex escape is left alone")
	assert.Equal(t, `\x`, decodeJSONEscapes(`\x`), "unknown escape is left alone")
	assert.Equal(t, `end\`, decodeJSONEscapes(`end\`), "trailing backslash is left alone")
	assert.Equal(t, string(rune(0x1F600)), decodeJSONEscapes(`\ud83d\ude00`))
	assert.Equal(t, string(rune(0xFFFD)), decodeJSONEscapes(`\ud83d`), "lone surrogate decodes to the replacement rune")
}

func TestSanitizeResolutionError_UnicodeVariantsOfValues(t *testing.T) {
	cases := []struct {
		name   string
		value  string
		echoed string
		leaked []string
	}{
		{"decomposed echo of a precomposed value", "Jos\u00e9 Mu\u00f1oz", "no match for Jose\u0301 Mun\u0303oz", []string{"Mun", "Jose"}},
		{"precomposed echo of a decomposed value", "Jose\u0301 Mun\u0303oz", "no match for Jos\u00e9 Mu\u00f1oz", []string{"Mu", "Jos"}},
		{"full-width echo", "Jane Sensitive", "no match for \uff2a\uff41\uff4e\uff45 \uff33\uff45\uff4e\uff53\uff49\uff54\uff49\uff56\uff45", []string{"\uff33"}},
		{"upper-cased and accent-stripped echo", "Jos\u00e9 Mu\u00f1oz", "no match for JOSE MUNOZ", []string{"MUNOZ"}},
		{"ligature echo", "Of\ufb01cer Smith", "no match for Officer Smith", []string{"Smith"}},
		{"zero-width characters inside the echo", "Jane Sensitive", "no match for Jane\u200b Sens\u200ditive", []string{"Sens"}},
		{"escaped decomposed echo", "Jos\u00e9 Mu\u00f1oz", `no match for Jose\u0301 Mun\u0303oz`, []string{"Mun"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, in := range []error{
				core.NewAPIError(422, errors.New(tc.echoed)),
				errors.New(tc.echoed),
			} {
				out := sanitizeResolutionError(in, []string{tc.value})
				for _, leaked := range tc.leaked {
					assert.NotContains(t, out.Error(), leaked)
				}
				assert.Contains(t, out.Error(), "withheld")
			}
		})
	}

	t.Run("an unrelated body is kept", func(t *testing.T) {
		out := sanitizeResolutionError(core.NewAPIError(422, errors.New("date of birth is required")), []string{"Jos\u00e9 Mu\u00f1oz"})
		assert.Equal(t, "422: date of birth is required", out.Error())
	})
}

func TestSanitizeResolutionError_ShortValuesAreFoundAsWholeWords(t *testing.T) {
	values := []string{"Li", "US", "x"}
	for _, body := range []string{"name \uff2c\uff49 not found", `country \u0055\u0053 rejected`, "country u s u\u0308s"} {
		out := sanitizeResolutionError(core.NewAPIError(400, errors.New(body)), values)
		assert.Equal(t, "400: "+withheldText, out.Error(), body)
	}
	// a verbatim match is simply replaced
	out := sanitizeResolutionError(core.NewAPIError(400, errors.New("name LI not found")), values)
	assert.Equal(t, "400: name [redacted] not found", out.Error())
	// inside a longer word the value says nothing about the request, and withholding every body would
	out = sanitizeResolutionError(core.NewAPIError(400, errors.New("required field missing")), values)
	assert.Equal(t, "400: required field missing", out.Error())
}

func TestSanitizeResolutionError_UndecodableLayersFailClosed(t *testing.T) {
	// each layer of percent-encoding hides the value one level deeper; past the bound the text cannot be shown clean
	body := "Jane Sensitive"
	for i := 0; i < maxDecodeRounds+2; i++ {
		body = url.QueryEscape(body)
	}
	out := sanitizeResolutionError(core.NewAPIError(400, errors.New("echo "+body)), []string{"Jane Sensitive"})
	assert.Equal(t, "400: "+withheldText, out.Error())
}

func TestScreenCSVEntities_EncodedEchoesReachNeitherErrorNorLogs(t *testing.T) {
	api := newFakeAPI(t, tokenReply("tok", 86400))
	api.resolve = func(url.Values) reply {
		return reply{http.StatusBadRequest, `{"message":["bad name Jose\u0301 Mun\u0303oz","address 42 PRIV\u0041TE LANE"]}`}
	}
	conn, _ := connectFake(t, api)
	logs := captureLog(t)

	_, _, _, err := conn.ScreenCSVEntities(context.Background(), writeCSV(t,
		"Name,Address\nJos\u00e9 Mu\u00f1oz,42 Private Lane\n"))
	require.Error(t, err)

	for _, text := range []string{err.Error(), logs.String()} {
		for _, leaked := range []string{"Mun", "Mu\u00f1", "PRIV", "Private", "Jos"} {
			assert.NotContains(t, text, leaked)
		}
	}
	assert.Contains(t, err.Error(), "400")
	var apiErr *core.APIError
	require.ErrorAs(t, err, &apiErr)
	var badRequest *sayari.BadRequest
	require.ErrorAs(t, err, &badRequest)
	assert.Nil(t, badRequest.Body)
}
