package adapterutil

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	h := http.Header{"Retry-After": []string{"5"}}
	if got := ParseRetryAfter(h, now); got != 5*time.Second {
		t.Fatalf("delta seconds = %v, want 5s", got)
	}
	h.Set("Retry-After", now.Add(12*time.Second).UTC().Format(http.TimeFormat))
	if got := ParseRetryAfter(h, now); got != 12*time.Second {
		t.Fatalf("http-date = %v, want 12s", got)
	}
	for _, bad := range []string{"", "0", "-3", "NaN", "nan", "-Inf", "-Infinity", "not-a-date", now.Add(-time.Second).UTC().Format(http.TimeFormat)} {
		h.Set("Retry-After", bad)
		if got := ParseRetryAfter(h, now); got != 0 {
			t.Fatalf("Retry-After=%q gave %v, want 0", bad, got)
		}
	}
	for _, posInf := range []string{"+Inf", "Inf", "Infinity"} {
		h.Set("Retry-After", posInf)
		if got := ParseRetryAfter(h, now); got != maxParsedRetryAfter {
			t.Fatalf("Retry-After=%q gave %v, want %v", posInf, got, maxParsedRetryAfter)
		}
	}
	if got := ParseRetryAfter(nil, now); got != 0 {
		t.Fatalf("nil header gave %v, want 0", got)
	}
}

func TestHelpers(t *testing.T) {
	if UncachedInput(100, 40) != 60 || UncachedInput(5, 9) != 0 {
		t.Fatal("UncachedInput failed")
	}
	if string(ParseToolArgs("")) != "{}" || string(ParseToolArgs(`{"a":1}`)) != `{"a":1}` {
		t.Fatal("ParseToolArgs valid/empty failed")
	}
	if got := string(ParseToolArgs(`{bad`)); !strings.Contains(got, `"__invalid_json"`) {
		t.Fatalf("ParseToolArgs invalid = %s", got)
	}
	if CompactJSONString(nil) != "{}" || CompactJSONString([]byte(" { \"a\" : 1 } ")) != `{"a":1}` {
		t.Fatal("CompactJSONString failed")
	}
	if err := CheckStreamIndex("test", -1); err == nil {
		t.Fatal("expected negative index error")
	}
	if err := CheckStreamIndex("test", MaxStreamIndex+1); err == nil {
		t.Fatal("expected oversized index error")
	}
	if err := CheckStreamIndex("test", MaxStreamIndex); err != nil {
		t.Fatalf("max index should succeed: %v", err)
	}
	clean, q := SplitBaseURLQuery("https://example.com/v1?api-version=2026-01#frag")
	if clean != "https://example.com/v1" || q.Get("api-version") != "2026-01" {
		t.Fatalf("unexpected SplitBaseURLQuery result: clean=%q q=%v", clean, q)
	}
	val := "Bearer tok"
	if !HasHeader(map[string]*string{"Authorization": &val}, "authorization") {
		t.Fatal("expected HasHeader match")
	}
	if HasHeader(map[string]*string{"Authorization": nil}, "authorization") {
		t.Fatal("nil header value must not count as present")
	}
}
