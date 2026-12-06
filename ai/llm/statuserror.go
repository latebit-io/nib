package llm

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// statusOverloaded is Anthropic's non-standard status for exhausted capacity.
const statusOverloaded = 529

// StatusError is a non-success HTTP response from a provider.
type StatusError struct {
	// Provider names the provider that answered.
	Provider string
	// StatusCode is the HTTP status it returned.
	StatusCode int
	// Code is the provider's machine-readable error code or type.
	Code string
	// Detail is the provider's message, bounded and on one line.
	Detail string
	// RetryAfter is the wait the provider asked for.
	RetryAfter time.Duration
}

// Error returns the message, worded "status NNN".
func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: api error: status %d: %s", e.Provider, e.StatusCode, e.Detail)
}

// codeQuotaExhausted is OpenAI's code for an out-of-credit 429.
const codeQuotaExhausted = "insufficient_quota"

// Temporary reports whether the same request may succeed later.
func (e *StatusError) Temporary() bool {
	if e.Code == codeQuotaExhausted {
		return false
	}
	return temporaryStatus(e.StatusCode)
}

// temporaryStatus reports a timeout, rate-limit or provider-failure status.
func temporaryStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout, statusOverloaded:
		return true
	}
	return false
}

// StreamError is a failure reported inside a successful stream.
type StreamError struct {
	// Provider names the provider that reported it.
	Provider string
	// Code is the provider's machine-readable error code or type.
	Code string
	// Detail is the provider's code and message.
	Detail string

	what  string // how the provider framed it; empty means "stream error"
	class string // the provider's error type, which Code hides when both came
}

// Error returns the failure's text, prefixed with any Provider.
func (e *StreamError) Error() string {
	text := cmp.Or(e.what, "stream error") + ": " + e.Detail
	if e.Provider == "" {
		return text
	}
	return e.Provider + ": " + text
}

// temporaryCodes are codes for provider-side failures and rate limits.
var temporaryCodes = []string{
	"overloaded_error", "rate_limit_error", "api_error", "timeout_error", // Anthropic
	"server_error", "rate_limit_exceeded", // OpenAI
}

// Temporary reports whether the same request may succeed later.
func (e *StreamError) Temporary() bool {
	if e.Code == codeQuotaExhausted || e.class == codeQuotaExhausted {
		return false
	}
	if status, err := strconv.Atoi(e.Code); err == nil {
		return temporaryStatus(status)
	}
	return slices.Contains(temporaryCodes, e.Code) || slices.Contains(temporaryCodes, e.class)
}

// retryAfter reads a Retry-After header's seconds or HTTP date.
func retryAfter(header string, now time.Time) time.Duration {
	if header == "" {
		return 0
	}
	if secs, err := strconv.Atoi(header); err == nil {
		return max(0, time.Duration(secs)*time.Second)
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(0, at.Sub(now))
	}
	return 0
}

// codeOf extracts an error body's code, else its type.
func codeOf(body []byte) string {
	var envelope struct {
		Error apiError `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return ""
	}
	return envelope.Error.code()
}
