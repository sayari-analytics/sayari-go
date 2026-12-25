package sdk

import (
	"encoding/json"
	"errors"
	"html"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/sayari-analytics/sayari-go/generated/go/core"
)

const (
	// maxErrorMessageRunes bounds how much of a server error body reaches a returned error or log line.
	maxErrorMessageRunes = 512
	redactedValue        = "[redacted]"
	// withheldText replaces server text that could not be proven free of the screened values
	withheldText = "[response text withheld: it may repeat screened-party data]"
	// shorter values (a single letter, say) would match unrelated words and make the message useless
	minRedactedValueLen = 2
)

// valueScrubber removes the screened request's own attribute values from text. A server error body can echo the
// request back, and the request is screened-party PII.
//
// Replacing verbatim matches is only best effort: a body can echo a value re-encoded (JSON \uXXXX escapes, percent or
// HTML entities), split across lines, or cased differently. So the scrubbed text must also be provably clean: after
// decoding the transport encodings, no screened value may appear in it once case, whitespace and punctuation are
// ignored. Text that cannot be proven clean is withheld whole instead of being scrubbed further, so a gap in the
// scrubbing costs diagnostic detail, never the caller's data. Values too short to prove anything (see provable) are
// only replaced where they match verbatim.
type valueScrubber struct {
	pattern *regexp.Regexp
	// proofs are the canonical forms of the values that provablyClean checks for as substrings.
	proofs []string
	// wholeWords are the canonical forms of values too short to look for inside other words; they are checked as
	// whole words instead.
	wholeWords map[string]bool
	// failClosed is set when the replacement pattern could not be built; every non-empty text is then withheld.
	failClosed bool
}

func newValueScrubber(values []string) *valueScrubber {
	s := &valueScrubber{}
	seen := map[string]bool{}
	var variants []string
	add := func(v string) {
		// regexp rejects invalid UTF-8, which a CSV cell can carry (a Latin-1 byte, say)
		v = strings.ToValidUTF8(v, "")
		if len(v) >= minRedactedValueLen && !seen[v] {
			seen[v] = true
			variants = append(variants, v)
		}
	}
	proofSeen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(strings.ToValidUTF8(value, ""))
		if len(value) < minRedactedValueLen {
			continue
		}
		add(value)
		add(strings.Join(strings.Fields(value), " "))
		add(url.QueryEscape(value))
		add(url.PathEscape(value))
		if encoded, err := json.Marshal(value); err == nil {
			add(strings.Trim(string(encoded), `"`))
		}
		if canon := canonical(value); canon != "" && !proofSeen[canon] {
			proofSeen[canon] = true
			if substringProvable(canon) {
				s.proofs = append(s.proofs, canon)
			} else {
				if s.wholeWords == nil {
					s.wholeWords = map[string]bool{}
				}
				s.wholeWords[canon] = true
			}
		}
	}
	if len(variants) == 0 {
		return s
	}
	// longest first, so a value that contains another is replaced whole rather than leaving a fragment behind
	sort.Slice(variants, func(i, j int) bool { return len(variants[i]) > len(variants[j]) })
	quoted := make([]string, len(variants))
	for i, v := range variants {
		quoted[i] = regexp.QuoteMeta(v)
	}
	pattern, err := regexp.Compile("(?i)" + strings.Join(quoted, "|"))
	if err != nil {
		// the error text quotes the pattern, which is made of screened values: drop it rather than return or log it
		s.failClosed = true
		return s
	}
	s.pattern = pattern
	return s
}

// canonical reduces text to the form in which a value is recognizable however it was spelled: compatibility
// decomposed (so precomposed and combining accents, full-width and other width or ligature variants agree), stripped of
// combining marks and format characters, lower-cased, and keeping only letters and digits.
func canonical(text string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToValidUTF8(text, "")) {
		switch {
		case unicode.IsMark(r), unicode.Is(unicode.Cf, r):
		case unicode.IsLetter(r), unicode.IsDigit(r):
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// canonicalWords is canonical applied to each run of letters and digits of text.
func canonicalWords(text string) []string {
	words := strings.FieldsFunc(norm.NFKD.String(strings.ToValidUTF8(text, "")), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !unicode.Is(unicode.Cf, r)
	})
	for i, word := range words {
		words[i] = canonical(word)
	}
	return words
}

// substringProvable reports whether a canonical value is distinctive enough to look for inside other words. A
// two-letter ASCII value would sit inside almost any text and withhold every body; a two-rune value in another script
// is a whole name.
func substringProvable(canon string) bool {
	runes := []rune(canon)
	if len(runes) >= minProvableRunes {
		return true
	}
	return len(runes) >= minRedactedValueLen && len(canon) > len(runes)
}

const (
	minProvableRunes = 4
	// maxDecodeRounds bounds how many layers of escaping are peeled off when looking for an echoed value.
	maxDecodeRounds = 4
)

// provablyClean reports whether text, and every decoding of it, is free of the screened values. It fails closed: text
// that is still being decoded after maxDecodeRounds layers cannot be shown clean.
func (s *valueScrubber) provablyClean(text string) bool {
	if len(s.proofs) == 0 && len(s.wholeWords) == 0 {
		return true
	}
	for round := 0; round <= maxDecodeRounds; round++ {
		if s.echoes(text) {
			return false
		}
		decoded := decodeEscapes(text)
		if decoded == text {
			return true
		}
		text = decoded
	}
	return false
}

func (s *valueScrubber) echoes(text string) bool {
	canon := canonical(text)
	for _, proof := range s.proofs {
		if strings.Contains(canon, proof) {
			return true
		}
	}
	if len(s.wholeWords) > 0 {
		for _, word := range canonicalWords(text) {
			if s.wholeWords[word] {
				return true
			}
		}
	}
	return false
}

// decodeEscapes undoes one layer of the encodings a server commonly applies when it echoes a value: JSON string
// escapes, percent-encoding and HTML entities.
func decodeEscapes(text string) string {
	text = decodeJSONEscapes(text)
	if unescaped, err := url.QueryUnescape(text); err == nil {
		text = unescaped
	}
	return html.UnescapeString(text)
}

// decodeJSONEscapes decodes \uXXXX (including surrogate pairs) and the single-character JSON escapes; anything else
// is left as it is.
func decodeJSONEscapes(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' || i+1 >= len(text) {
			b.WriteByte(text[i])
			continue
		}
		switch c := text[i+1]; c {
		case 'u':
			r, width := decodeUnicodeEscape(text[i:])
			if width == 0 {
				b.WriteByte(text[i])
				continue
			}
			b.WriteRune(r)
			i += width - 1
		case 'n', 't', 'r', 'b', 'f':
			b.WriteByte(' ')
			i++
		case '"', '\\', '/':
			b.WriteByte(c)
			i++
		default:
			b.WriteByte(text[i])
		}
	}
	return b.String()
}

// decodeUnicodeEscape decodes the \uXXXX (or surrogate pair) at the start of text and returns its width, or 0 when
// text does not start with a well-formed escape.
func decodeUnicodeEscape(text string) (rune, int) {
	first, ok := hexEscape(text)
	if !ok {
		return 0, 0
	}
	if utf16.IsSurrogate(first) {
		if second, ok := hexEscape(text[6:]); ok {
			if r := utf16.DecodeRune(first, second); r != utf8.RuneError {
				return r, 12
			}
		}
		return utf8.RuneError, 6
	}
	return first, 6
}

func hexEscape(text string) (rune, bool) {
	if len(text) < 6 || text[0] != '\\' || text[1] != 'u' {
		return 0, false
	}
	n, err := strconv.ParseUint(text[2:6], 16, 32)
	if err != nil {
		return 0, false
	}
	return rune(n), true
}

func (s *valueScrubber) replace(text string) string {
	if s.pattern == nil {
		return text
	}
	return s.pattern.ReplaceAllString(text, redactedValue)
}

// contains reports whether text cannot be returned as it is: it carries a screened value, or could not be proven free of
// one.
func (s *valueScrubber) contains(text string) bool {
	return s.failClosed || (s.pattern != nil && s.pattern.MatchString(text)) || !s.provablyClean(text)
}

// message scrubs, flattens whitespace and control characters (so a body cannot forge log lines), bounds the text and
// withholds it if it cannot be proven free of the screened values.
func (s *valueScrubber) message(text string) string {
	text = s.replace(strings.ToValidUTF8(text, ""))
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return r < 0x20 || r == 0x7f || r == ' '
	}), " ")
	// a value split by a newline or tab only becomes matchable once the whitespace is flattened
	text = s.replace(text)
	if text == "" {
		return ""
	}
	if s.failClosed || !s.provablyClean(text) {
		return withheldText
	}
	if utf8.RuneCountInString(text) > maxErrorMessageRunes {
		text = string([]rune(text)[:maxErrorMessageRunes]) + "...(truncated)"
	}
	return text
}

// sanitizedError carries scrubbed text but keeps the original reachable through Unwrap, so errors.Is and errors.As
// still match. It is only the fallback for an error shape that could not be scrubbed in place.
type sanitizedError struct {
	msg   string
	cause error
}

func (e *sanitizedError) Error() string { return e.msg }

func (e *sanitizedError) Unwrap() error { return e.cause }

// sanitizeResolutionError makes an error from the resolution call safe to return and log. The request carries the
// screened party's attributes in its query, and the API's error body may repeat them, so:
//   - the URL error's query and any cause text that could quote request data are dropped (withoutQuery);
//   - an API error keeps its status code and Go type (*core.APIError and the generated typed errors such as
//     *BadRequest still match errors.As) but its body text is scrubbed of the request's values and bounded, and the
//     typed error's parsed Body is cleared;
//   - anything else whose text still contains a request value is replaced by scrubbed text.
func sanitizeResolutionError(err error, requestValues []string) error {
	err = withoutQuery(err)
	scrubber := newValueScrubber(requestValues)

	var apiErr *core.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		var body string
		if cause := apiErr.Unwrap(); cause != nil {
			body = scrubber.message(cause.Error())
		}
		var cleanCause error
		if body != "" {
			cleanCause = errors.New(body)
		}
		clean := core.NewAPIError(apiErr.StatusCode, cleanCause)
		if err == error(apiErr) {
			return clean
		}
		replaceAPIError(err, clean)
	}

	if text := err.Error(); scrubber.contains(text) || utf8.RuneCountInString(text) > maxErrorMessageRunes {
		msg := scrubber.message(text)
		if msg == withheldText && apiErr != nil {
			// the status code is still worth returning
			msg = core.NewAPIError(apiErr.StatusCode, errors.New(withheldText)).Error()
		}
		return &sanitizedError{msg: msg, cause: err}
	}
	return err
}

// replaceAPIError swaps the embedded *core.APIError of the generated typed errors (BadRequest, Unauthorized, ...) for
// the scrubbed one and clears their parsed Body, which is the same server text in structured form.
func replaceAPIError(err error, clean *core.APIError) {
	cleanType := reflect.TypeOf(clean)
	for e := err; e != nil; e = errors.Unwrap(e) {
		v := reflect.ValueOf(e)
		if v.Kind() != reflect.Ptr || v.IsNil() || v.Elem().Kind() != reflect.Struct {
			continue
		}
		fields := v.Elem()
		embedded := fields.FieldByName("APIError")
		if !embedded.IsValid() || !embedded.CanSet() || embedded.Type() != cleanType {
			continue
		}
		embedded.Set(reflect.ValueOf(clean))
		if body := fields.FieldByName("Body"); body.IsValid() && body.CanSet() {
			body.Set(reflect.Zero(body.Type()))
		}
	}
}
