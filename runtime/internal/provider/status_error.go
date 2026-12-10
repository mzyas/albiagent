package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// statusError is an answer other than success from a provider's API, or an error the provider reported inside
// a stream. It reads as the plain message always did; errors.Is(err, types.ErrContextOverflow) tells whether the
// request was turned down because the prompt does not fit the model's context window.
type statusError struct {
	text     string
	overflow bool
}

func (e *statusError) Error() string { return e.text }

func (e *statusError) Is(target error) bool {
	return e.overflow && target == types.ErrContextOverflow
}

// maxErrorBody bounds how much of an error answer is read, for the message and for classifying it.
const maxErrorBody = 16 * 1024

// readErrorBody reads the start of an error answer.
func readErrorBody(r io.Reader) string {
	b, err := io.ReadAll(io.LimitReader(r, maxErrorBody))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// newStatusError is the error for an HTTP answer other than success: label is the API's name as it has always
// been written in the message ("Anthropic API error"), body the start of what it answered.
func newStatusError(label string, status int, body string) error {
	detail := body
	if runes := []rune(detail); len(runes) > 600 {
		detail = string(runes[:600])
	}
	text := fmt.Sprintf("%s (%d).", label, status)
	if detail != "" {
		text = fmt.Sprintf("%s (%d): %s", label, status, detail)
	}
	return &statusError{text: text, overflow: isContextOverflow(status, body)}
}

// newStreamError is the error for a failure a provider reports in the middle of a stream.
func newStreamError(message, code string) error {
	return &statusError{text: message, overflow: code == "context_length_exceeded" || overflowMessage(strings.ToLower(message))}
}

// isContextOverflow reports whether an answer with this status and body says the prompt is too large for the
// model. Only the statuses providers use for a request they refuse are considered, so an error that merely
// repeats words from the user's own text does not count.
func isContextOverflow(status int, body string) bool {
	switch status {
	case 400, 413, 422:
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
	return overflowMessage(strings.ToLower(text))
}

// overflowMarkers are the ways providers word a prompt that is too large, in lower case.
var overflowMarkers = []string{
	"prompt is too long",
	"exceed context limit",
	"maximum context length",
	"exceeds the context window",
	"context length exceeded",
	"context_length_exceeded",
	"input is too long",
}

// overflowMessage matches the ways providers word a prompt that is too large. s is lower case.
func overflowMessage(s string) bool {
	for _, marker := range overflowMarkers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	// Google: "The input token count (N) exceeds the maximum number of tokens allowed (M)."
	return strings.Contains(s, "input token count") && strings.Contains(s, "exceeds the maximum")
}
