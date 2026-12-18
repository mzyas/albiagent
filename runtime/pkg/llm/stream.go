package llm

// EventType classifies events yielded by Provider.Stream.
type EventType string

const (
	EventTextDelta     EventType = "text_delta"
	EventThinkingDelta EventType = "thinking_delta"
	// EventToolCallStart says that the model has begun a tool call. It carries nothing else: the arguments may
	// still be streaming, and the finished call follows as EventToolCall.
	EventToolCallStart EventType = "tool_call_start"
	EventToolCall      EventType = "tool_call"
	EventDone          EventType = "done"
)

// StreamEvent carries an incremental delta, the start of a tool call, a completed
// tool call, or the final turn summary.
type StreamEvent struct {
	Type       EventType
	Delta      string
	ToolCall   *Part
	Usage      *Usage
	StopReason StopReason
	Message    *Message
}
