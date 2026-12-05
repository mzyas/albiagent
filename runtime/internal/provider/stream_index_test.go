package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// The index of a streamed block or tool call comes from the server. One that cannot be real must fail
// the turn: a negative one used to panic, and a large one made a slot for every number below it.
func TestStreamIndexOutOfRangeIsAnError(t *testing.T) {
	protocols := []struct {
		name        string
		newProvider func(string) types.Provider
		chunk       string // %d is the index
		end         string
	}{
		{"anthropic block start", anthropicAt,
			`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`,
			`{"type":"message_stop"}`},
		{"anthropic block delta", anthropicAt,
			`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":"x"}}`,
			`{"type":"message_stop"}`},
		{"openai tool call", openAIAt,
			`{"choices":[{"delta":{"tool_calls":[{"index":%d,"id":"t1","function":{"name":"x","arguments":"{}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`},
	}
	for _, p := range protocols {
		for _, index := range []int{-1, maxStreamIndex + 1} {
			t.Run(fmt.Sprintf("%s %d", p.name, index), func(t *testing.T) {
				res, _, err := runAgainstStream(t, p.newProvider, fmt.Sprintf(p.chunk, index), p.end)
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("out of range index %d", index)) {
					t.Fatalf("expected the index to be refused, got %d parts, err=%v", len(res.Message.Content), err)
				}
			})
		}
		t.Run(fmt.Sprintf("%s highest allowed", p.name), func(t *testing.T) {
			if _, _, err := runAgainstStream(t, p.newProvider, fmt.Sprintf(p.chunk, maxStreamIndex), p.end); err != nil {
				t.Fatal(err)
			}
		})
	}
}
