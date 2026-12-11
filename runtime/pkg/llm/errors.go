package llm

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// ErrorKind classifies provider errors so callers can make retry, compaction,
// or fallback decisions without inspecting vendor-specific status codes.
type ErrorKind string

const (
	ErrRateLimit     ErrorKind = "rate_limit"
	ErrContextLength ErrorKind = "context_length"
	ErrAuth          ErrorKind = "auth"
	ErrOverloaded    ErrorKind = "overloaded"
	ErrInvalidReq    ErrorKind = "invalid_request"
	ErrStreamTrunc   ErrorKind = "stream_truncated"
	ErrUnknown       ErrorKind = "unknown"
)

// Error is the standardized error returned by llm.Provider implementations.
type Error struct {
	Provider   string
	Kind       ErrorKind
	Status     int
	Message    string
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	return e.Provider + " (" + string(e.Kind) + "): " + e.Message
}

func (e *Error) Unwrap() error {
	return e.Err
}

// KindOf extracts the ErrorKind from err if it wraps an *Error.
func KindOf(err error) (ErrorKind, bool) {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind, true
	}
	return "", false
}

// IsRetryable reports whether err is a transient provider failure safe to retry.
func IsRetryable(err error) bool {
	kind, ok := KindOf(err)
	if !ok {
		return false
	}
	return kind == ErrRateLimit || kind == ErrOverloaded
}

var overflowMarkers = []string{
	"prompt is too long",
	"exceed context limit",
	"maximum context length",
	"exceeds the context window",
	"context length exceeded",
	"context_length_exceeded",
	"input is too long",
}

// OverflowMessage reports whether an error message describes a prompt that
// exceeds the model's context window (case-insensitive).
func OverflowMessage(msg string) bool {
	lower := strings.ToLower(msg)
	for _, marker := range overflowMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return strings.Contains(lower, "input token count") && strings.Contains(lower, "exceeds the maximum")
}

// IsContextOverflow reports whether an HTTP status and response body indicate
// the prompt did not fit the model's context window.
func IsContextOverflow(status int, body string) bool {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
	default:
		return false
	}
	var env struct {
		Error any `json:"error"`
	}
	text := body
	if err := json.Unmarshal([]byte(body), &env); err == nil {
		if obj, ok := env.Error.(map[string]any); ok {
			if code, _ := obj["code"].(string); code == "context_length_exceeded" {
				return true
			}
			if typ, _ := obj["type"].(string); typ == "context_length_exceeded" {
				return true
			}
			if msg, ok := obj["message"].(string); ok {
				text = msg
			}
		} else if msg, ok := env.Error.(string); ok {
			text = msg
		}
	}
	return OverflowMessage(text)
}

// ClassifyHTTPStatus maps an HTTP response status code and body into an ErrorKind.
func ClassifyHTTPStatus(status int, body string) ErrorKind {
	switch status {
	case http.StatusTooManyRequests:
		return ErrRateLimit
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrAuth
	case http.StatusServiceUnavailable, 529:
		return ErrOverloaded
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		if IsContextOverflow(status, body) {
			return ErrContextLength
		}
		if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity {
			return ErrInvalidReq
		}
		return ErrUnknown
	default:
		return ErrUnknown
	}
}

// ClassifyStreamError maps an in-stream error message and code into an ErrorKind.
func ClassifyStreamError(message, code string) ErrorKind {
	lower := strings.ToLower(message)
	if code == "context_length_exceeded" || OverflowMessage(lower) {
		return ErrContextLength
	}
	if code == "overloaded_error" || strings.Contains(lower, "overloaded") {
		return ErrOverloaded
	}
	if code == "rate_limit_error" || strings.Contains(lower, "rate limit") {
		return ErrRateLimit
	}
	if code == "authentication_error" {
		return ErrAuth
	}
	return ErrUnknown
}
