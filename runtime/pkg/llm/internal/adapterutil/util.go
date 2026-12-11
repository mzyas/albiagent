// Package adapterutil provides shared stdlib-only helpers for pkg/llm vendor adapters.
package adapterutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MaxStreamIndex caps server-supplied block or tool-call indices to guard
// against negative values or unbounded slice growth.
const MaxStreamIndex = 10_000

const maxParsedRetryAfter = 365 * 24 * time.Hour

// CheckStreamIndex rejects negative or unreasonably large stream indices.
func CheckStreamIndex(stream string, index int) error {
	if index < 0 || index > MaxStreamIndex {
		return fmt.Errorf("%s stream sent out of range index %d.", stream, index)
	}
	return nil
}

// UncachedInput subtracts cached tokens from total input tokens, clamping at zero.
func UncachedInput(total, cached int64) int64 {
	return max(total-cached, 0)
}

// MarshalJSONNoEscape encodes v as JSON without escaping '<', '>', or '&'.
func MarshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ParseToolArgs parses streamed JSON tool arguments; empty becomes "{}" and
// malformed JSON becomes an explicit marker object so downstream validation fails cleanly.
func ParseToolArgs(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	b, err := MarshalJSONNoEscape(map[string]string{"__invalid_json": raw})
	if err != nil {
		return json.RawMessage(`{"__invalid_json":"invalid json"}`)
	}
	return json.RawMessage(b)
}

// CompactJSONString returns a compact JSON string for raw, defaulting to "{}" when empty.
func CompactJSONString(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "{}"
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err == nil {
		return buf.String()
	}
	return string(raw)
}

// ClipErrorBody trims whitespace and truncates body to at most maxRunes runes.
func ClipErrorBody(body string, maxRunes int) string {
	trimmed := strings.TrimSpace(body)
	if maxRunes <= 0 {
		maxRunes = 600
	}
	if runes := []rune(trimmed); len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return trimmed
}

// ParseRetryAfter parses an HTTP Retry-After header (delta-seconds or HTTP-date).
// Returns 0 when absent, invalid, or non-positive.
func ParseRetryAfter(h http.Header, now time.Time) time.Duration {
	if h == nil {
		return 0
	}
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(raw, 64); err == nil {
		if math.IsNaN(secs) || secs <= 0 {
			return 0
		}
		if math.IsInf(secs, 1) || secs >= float64(maxParsedRetryAfter/time.Second) {
			return maxParsedRetryAfter
		}
		return time.Duration(secs * float64(time.Second))
	}
	if ts, err := http.ParseTime(raw); err == nil {
		d := ts.Sub(now)
		if d <= 0 {
			return 0
		}
		return min(d, maxParsedRetryAfter)
	}
	return 0
}

// ExtraString returns a string value from extra if present.
func ExtraString(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	s, _ := extra[key].(string)
	return s
}

// ExtraBool returns a bool value from extra and whether the key held a bool.
func ExtraBool(extra map[string]any, key string) (bool, bool) {
	if extra == nil {
		return false, false
	}
	b, ok := extra[key].(bool)
	return b, ok
}

// SortedExtraKeys returns sorted keys of extra, or nil when empty.
func SortedExtraKeys(extra map[string]any) []string {
	if len(extra) == 0 {
		return nil
	}
	keys := slices.Collect(maps.Keys(extra))
	slices.Sort(keys)
	return keys
}

// SplitBaseURLQuery strips raw query/fragment from a base URL and returns them separately.
func SplitBaseURLQuery(raw string) (string, url.Values) {
	u, err := url.Parse(raw)
	if err != nil {
		return raw, nil
	}
	q := u.Query()
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), q
}

// HasHeader reports whether headers contains a non-nil entry matching canonicalLower.
func HasHeader(headers map[string]*string, canonicalLower string) bool {
	for k, v := range headers {
		if strings.EqualFold(k, canonicalLower) && v != nil {
			return true
		}
	}
	return false
}
