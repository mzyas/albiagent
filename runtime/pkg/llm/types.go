package llm

import "encoding/json"

// Role identifies the speaker of a message in a conversation.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Request holds provider-neutral inputs for a single model turn.
type Request struct {
	Model       string
	System      string
	Messages    []Message
	Tools       []ToolDef
	MaxTokens   int
	Temperature *float64
	Stop        []string

	// Extra is the escape hatch for vendor-specific parameters (such as Anthropic
	// cache_control or Gemini Grounding / thinking_config).
	Extra map[string]any
}

// Message is a single turn in the neutral conversation IR.
type Message struct {
	Role  Role
	Parts []Part
}

// PartKind identifies the discriminated variant stored in a Part.
type PartKind string

const (
	PartText       PartKind = "text"
	PartThinking   PartKind = "thinking"
	PartToolCall   PartKind = "tool_call"
	PartToolResult PartKind = "tool_result"
	PartImage      PartKind = "image"
	// PartOpaque is a vendor content block the adapter does not interpret but
	// must send back unchanged, such as Anthropic redacted_thinking or fallback.
	PartOpaque PartKind = "opaque"
)

// Part is a flat polymorphic content block using Kind as its discriminator.
type Part struct {
	Kind PartKind `json:"kind"`

	// PartText / PartThinking (and optional ThoughtSignature on PartText/PartToolCall).
	Text      string `json:"text,omitempty"`
	Signature string `json:"signature,omitempty"`

	// PartToolCall / PartToolResult.
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolArgs   json.RawMessage `json:"tool_args,omitempty"`
	ToolOutput string          `json:"tool_output,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`

	// PartImage.
	MimeType string `json:"mime_type,omitempty"`
	Data     []byte `json:"data,omitempty"`

	// Optional multimodal sub-parts attached to a PartToolResult (e.g., images).
	Parts []Part `json:"parts,omitempty"`

	// PartOpaque: the whole block as the vendor sent it. Adapters of other
	// vendors skip these parts.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// ToolDef declares a callable tool using standard JSON Schema.
type ToolDef struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// StopReason classifies why a model generation ended.
type StopReason string

const (
	StopEndTurn   StopReason = "end_turn"
	StopToolUse   StopReason = "tool_use"
	StopMaxTokens StopReason = "max_tokens"
	StopRefusal   StopReason = "refusal"
	StopOther     StopReason = "other"
)

// Usage records token consumption for a model turn. InputTokens is the number of
// uncached input tokens (including Anthropic cache writes), and CachedTokens is
// the number of tokens served from a prompt cache when reported by the provider,
// so InputTokens + *CachedTokens equals the full prompt size.
type Usage struct {
	InputTokens     int64
	OutputTokens    int64
	CachedTokens    *int64
	ReasoningTokens int64
}

// Response is the completed result of a non-streaming Generate call.
type Response struct {
	Message    Message
	StopReason StopReason
	Usage      Usage
}
