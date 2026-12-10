package provider

import (
	"encoding/json"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
)

// Prompt caching for the Anthropic Messages API. The provider caches the prompt up to each block that carries
// cache_control, in the order tools, system, messages, and a later request that starts with the same prompt reads
// that part back at a fraction of the price instead of processing it again. A request may carry up to four such
// breakpoints, and a prompt below the model's minimum length is processed without caching, with no error.
//
// An agent resends the whole conversation on every step, so two kinds of breakpoint pay off:
//   - on the system prompt, which also covers the tools before it: the part that rarely changes;
//   - on the last block of the last two user messages: the end of this request's prompt, and the end of the
//     previous one, where its cache entry was written. The second is what makes the read certain, whatever the
//     provider's lookback window for finding an earlier entry.
//
// Together that is three of the four. BuildAnthropicParams adds them unless compat.SupportsPromptCaching is false,
// for an endpoint that rejects the field.

// maxMessageBreakpoints is how many of the latest user messages get a breakpoint.
const maxMessageBreakpoints = 2

var ephemeralCache = json.RawMessage(`{"type":"ephemeral"}`)

// cachedSystem is the system prompt as a request carries it for caching: one text block that is a breakpoint. An
// empty prompt stays as it is, because an empty text block cannot be cached. ttl, when set, is how long the
// provider keeps the entry; only this breakpoint gets one, because a longer lifetime must come before a shorter
// one in the prompt, and the system prompt precedes the messages.
func cachedSystem(text, ttl string) any {
	if text == "" {
		return text
	}
	control := ephemeralCache
	if ttl != "" {
		control = json.RawMessage(`{"type":"ephemeral","ttl":"` + ttl + `"}`)
	}
	return []map[string]any{{"type": "text", "text": text, "cache_control": control}}
}

// markCacheBreakpoints puts a breakpoint on the last block of the last maxMessageBreakpoints user messages. Only
// user messages are marked: their blocks are text, images and tool results, which can all carry one, while an
// assistant message may end in a thinking block, which cannot. It changes messages in place, so they must come
// from ToAnthropicMessages, which builds fresh content for each.
func markCacheBreakpoints(messages []AnthropicWireMessage) {
	marked := 0
	for i := len(messages) - 1; i >= 0 && marked < maxMessageBreakpoints; i-- {
		msg := messages[i]
		if msg.Role != "user" || len(msg.Content) == 0 {
			continue
		}
		last := len(msg.Content) - 1
		if block, ok := withCacheControl(msg.Content[last]); ok {
			msg.Content[last] = block
			marked++
		}
	}
}

// withCacheControl is block with a breakpoint on it; ok is false when block is not a JSON object.
func withCacheControl(block json.RawMessage) (out json.RawMessage, ok bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(block, &fields); err != nil || len(fields) == 0 {
		return block, false
	}
	fields["cache_control"] = ephemeralCache
	marked, err := fsutil.MarshalJSONNoEscape(fields)
	if err != nil {
		return block, false
	}
	return marked, true
}

func valueOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}
