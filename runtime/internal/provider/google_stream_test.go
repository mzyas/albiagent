package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

// Gemini streams text in small parts that are merged back into one for native replay. Rebuilding the
// merged string for every part is quadratic: 16k parts of 25 bytes would allocate ~3 GB.
func TestGoogleMergingStreamedTextIsLinear(t *testing.T) {
	const parts = 16_000
	piece := strings.Repeat("x", 25)
	var body strings.Builder
	for range parts {
		body.WriteString(`data: {"candidates":[{"content":{"parts":[{"text":"` + piece + `"}]}}]}` + "\n\n")
	}
	body.WriteString(`data: {"candidates":[{"content":{"parts":[{"text":"why","thought":true}]},"finishReason":"STOP"}]}` + "\n\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		_, _ = w.Write([]byte(body.String()))
	}))
	defer srv.Close()
	p := NewGoogleProvider(GoogleOptions{APIKey: "k", BaseURL: srv.URL})

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res, err := p.RunTurn(context.Background(), types.TurnRequest{
		Model:    "gemini-2.5-pro",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(types.StreamEvent) {})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}

	wantText := strings.Repeat(piece, parts)
	if len(res.Message.Content) != 1 || res.Message.Content[0].Text != wantText {
		t.Fatalf("unexpected merged text length: got %+v", res.Message.Content)
	}
	if res.Message.Native == nil {
		t.Fatal("expected Native payload to be populated")
	}
	var nativeParts []llm.Part
	if err := json.Unmarshal(res.Message.Native.Payload, &nativeParts); err != nil {
		t.Fatalf("unmarshal native payload: %v", err)
	}
	if len(nativeParts) != 2 ||
		nativeParts[0].Kind != llm.PartText || nativeParts[0].Text != wantText ||
		nativeParts[1].Kind != llm.PartThinking || nativeParts[1].Text != "why" {
		t.Fatalf("native payload should hold merged text then thought, got %+v", nativeParts)
	}
	if allocated, limit := after.TotalAlloc-before.TotalAlloc, uint64(512<<20); allocated > limit {
		t.Fatalf("streaming %d parts allocated %d MB, want < %d MB", parts, allocated>>20, limit>>20)
	}
}
