package sdk

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
