package sdk

import (
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/sayari-analytics/sayari-go/generated/go/core"
)

const (
	// maxErrorMessageRunes bounds how much of a server error body reaches a returned error or log line.
	maxErrorMessageRunes = 512
	redactedValue        = "[redacted]"
	// shorter values (a single letter, say) would match unrelated words and make the message useless
	minRedactedValueLen = 2
)

// valueScrubber removes the screened request's own attribute values from text. A server error body can echo the
// request back, and the request is screened-party PII.
type valueScrubber struct {
	pattern *regexp.Regexp
}

func newValueScrubber(values []string) *valueScrubber {
	seen := map[string]bool{}
	var variants []string
	add := func(v string) {
		if len(v) >= minRedactedValueLen && !seen[v] {
			seen[v] = true
			variants = append(variants, v)
		}
	}
	for _, value := range values {
		value = strings.TrimSpace(value)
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
	}
	if len(variants) == 0 {
		return &valueScrubber{}
	}
	// longest first, so a value that contains another is replaced whole rather than leaving a fragment behind
	sort.Slice(variants, func(i, j int) bool { return len(variants[i]) > len(variants[j]) })
	quoted := make([]string, len(variants))
	for i, v := range variants {
		quoted[i] = regexp.QuoteMeta(v)
	}
	return &valueScrubber{pattern: regexp.MustCompile("(?i)" + strings.Join(quoted, "|"))}
}

func (s *valueScrubber) contains(text string) bool {
	return s.pattern != nil && s.pattern.MatchString(text)
}

// message scrubs, flattens whitespace and control characters (so a body cannot forge log lines) and bounds the text.
func (s *valueScrubber) message(text string) string {
	if s.pattern != nil {
		text = s.pattern.ReplaceAllString(text, redactedValue)
	}
	text = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, ""), func(r rune) bool {
		return r < 0x20 || r == 0x7f || r == ' '
	}), " ")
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
		return &sanitizedError{msg: scrubber.message(text), cause: err}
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
