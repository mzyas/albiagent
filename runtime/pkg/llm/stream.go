package llm

// EventType classifies events yielded by Provider.Stream.
type EventType string

const (
	EventTextDelta     EventType = "text_delta"
	EventThinkingDelta EventType = "thinking_delta"
	EventToolCall      EventType = "tool_call"
	EventDone          EventType = "done"
)

// StreamEvent carries an incremental delta, a completed tool call, or the final
// turn summary.
type StreamEvent struct {
	Type       EventType
	Delta      string
	ToolCall   *Part
	Usage      *Usage
	StopReason StopReason
	Message    *Message
}
