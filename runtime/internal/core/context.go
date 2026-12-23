package core

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

var multiWSRe = regexp.MustCompile(`\s+`)

const (
	// DefaultAutoCompactRatio is the share of the active model's context window at which automatic compaction
	// starts, when the window is known.
	DefaultAutoCompactRatio = 0.8
	// DefaultAutoCompactFallbackTokens is the trigger used when the active model's window is not known.
	DefaultAutoCompactFallbackTokens = 100_000

	// defaultKeepTokens is the budget for the recent tail that compaction leaves alone when no trigger is
	// known (a manual compaction on a session without auto-compaction).
	defaultKeepTokens = 20_000
	// minKeepMessages is the fewest messages a token-budgeted tail keeps, so the latest request and its
	// answer are never summarized away.
	minKeepMessages = 2
	// minKeepTokens is the least a token-budgeted tail is given, however small the trigger.
	minKeepTokens = 1000
	// keepTokensDivisor makes that tail a fifth of the trigger unless a host sets KeepTokens.
	keepTokensDivisor = 5
	// tailShareDivisor caps the tail at a third of the conversation, so that a short one is still mostly
	// compacted.
	tailShareDivisor = 3
	// defaultMinDroppedMessages is the fewest messages a compaction must drop to be worth a summary.
	defaultMinDroppedMessages = 2
	// A compaction must also drop a tenth of the trigger in tokens, though never less than the floor.
	minDroppedTokensDivisor = 10
	minDroppedTokensFloor   = 16

	// What the estimate adds to the text of a message, over and above it.
	perMessageTokens     = 4
	perImageTokens       = 1000
	perToolCallTokens    = 8
	perToolResultTokens  = 6
	perArtifactRefTokens = 8
	// wideRuneStart is the first code point that is estimated at one token per character: CJK and the
	// other wide scripts, which tokenizers split far more finely than alphabetic text.
	wideRuneStart = 0x2E80

	extractiveBudget     = 2000
	extractiveTextRunes  = 200
	extractiveArgsRunes  = 80
	extractiveErrorRunes = 120
	extractivePriorRunes = 600
	compactionHeader     = "[Compacted conversation summary]\n"
)

// ContextTransformContext provides metadata to pre-LLM context transformations.
type ContextTransformContext struct {
	Provider          string
	Model             string
	Step              int
	Cwd               string
	Roots             []types.WorkspaceRoot
	LastContextTokens int
}

// ContextTransform transforms history messages for one model step without mutating Session.history.
type ContextTransform func(ctx context.Context, messages []types.Message, tctx ContextTransformContext) ([]types.Message, error)

// ConvertToLlm converts internal Message entries (notices, compaction markers) to LLM-ready messages.
type ConvertToLlm func(messages []types.Message) ([]types.Message, error)

// CompactionSummarizer summarizes dropped messages during compaction.
type CompactionSummarizer func(ctx context.Context, messages []types.Message, instructions string) (string, error)

// CompactOptions configures manual Session.Compact.
type CompactOptions struct {
	// KeepRecent keeps exactly this many of the latest messages. Unset, the recent tail is chosen by token
	// budget instead (KeepTokens).
	KeepRecent *int
	// KeepTokens is the token budget of the recent tail when KeepRecent is unset.
	KeepTokens   *int
	Instructions string
	Summarizer   CompactionSummarizer

	// auto is set for a compaction the session starts on its own.
	auto bool
}

// CompactResult summarizes the outcome of compaction.
type CompactResult struct {
	Compacted    bool   `json:"compacted"`
	Summary      string `json:"summary"`
	DroppedCount int    `json:"droppedCount"`
	KeptCount    int    `json:"keptCount"`
	NodeID       string `json:"nodeId,omitempty"`
	// Auto is set when the session compacted on its own rather than on request.
	Auto bool `json:"auto,omitempty"`
	// Degraded is set when the model could not write the summary and a basic extract stands in for it;
	// Reason says why.
	Degraded bool   `json:"degraded,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// ToolClearingOptions tunes the first phase of automatic compaction, which replaces the bodies of old tool
// results by short placeholders before anything is summarized. Zero values mean the defaults.
type ToolClearingOptions struct {
	// Disabled skips the phase: compaction goes straight to summarizing.
	Disabled bool
	// KeepResults is how many of the newest tool results are never cleared (default 4).
	KeepResults int
	// MinResultTokens is the size below which a tool result is not worth clearing (default 200).
	MinResultTokens int
	// TargetRatio is the pressure clearing aims for, as a share of the trigger (default 0.5). Staying well
	// below the trigger means the prompt cache is invalidated once per batch rather than on every step.
	TargetRatio float64
	// AtLeastTokens is the least a clearing must free to be worth the cache it invalidates (default a tenth
	// of the trigger).
	AtLeastTokens int
}

// AutoCompactOptions configures automatic compaction thresholds before model calls. The zero value is
// usable: it triggers at a share of the active model's window.
type AutoCompactOptions struct {
	// MaxContextTokens, when positive, is the trigger itself and wins over the one derived from the model's
	// window.
	MaxContextTokens int
	// ThresholdRatio is the share of the model's window at which compaction starts (default
	// DefaultAutoCompactRatio).
	ThresholdRatio float64
	// FallbackTokens is the trigger when the model's window is not known (default
	// DefaultAutoCompactFallbackTokens).
	FallbackTokens int
	// KeepRecent keeps exactly this many of the latest messages. Unset, KeepTokens decides.
	KeepRecent *int
	// KeepTokens is the token budget of the recent tail that stays verbatim (default a fifth of the trigger).
	KeepTokens         *int
	MinDroppedMessages *int
	MinDroppedTokens   *int
	Instructions       string
	Summarizer         CompactionSummarizer
	// Clearing tunes the tool-result clearing phase.
	Clearing ToolClearingOptions
}

// DefaultAutoCompact returns the options automatic compaction runs with unless a host tunes them.
func DefaultAutoCompact() *AutoCompactOptions {
	return &AutoCompactOptions{}
}

// Trigger is the context size at which automatic compaction starts for a model whose window is window
// tokens, or 0 when that is not known.
func (o AutoCompactOptions) Trigger(window int) int {
	if o.MaxContextTokens > 0 {
		return o.MaxContextTokens
	}
	if window > 0 {
		ratio := o.ThresholdRatio
		if ratio <= 0 || ratio > 1 {
			ratio = DefaultAutoCompactRatio
		}
		return max(1, int(float64(window)*ratio))
	}
	if o.FallbackTokens > 0 {
		return o.FallbackTokens
	}
	return DefaultAutoCompactFallbackTokens
}

// keepTokens is the token budget of the verbatim tail for a given trigger.
func (o AutoCompactOptions) keepTokens(trigger int) int {
	if o.KeepTokens != nil {
		return max(0, *o.KeepTokens)
	}
	return max(minKeepTokens, trigger/keepTokensDivisor)
}

// compactOptions is the compaction these options call for when the trigger is trigger tokens. Deciding whether to
// compact and compacting both go through it, so they agree on where the history is cut.
func (o AutoCompactOptions) compactOptions(trigger int) CompactOptions {
	keep := o.keepTokens(trigger)
	return CompactOptions{
		KeepRecent:   o.KeepRecent,
		KeepTokens:   &keep,
		Instructions: o.Instructions,
		Summarizer:   o.Summarizer,
		auto:         true,
	}
}

// AutoCompactCheck holds the decision returned by ShouldAutoCompact.
type AutoCompactCheck struct {
	Trigger         bool
	Cut             int
	DroppedMessages int
	DroppedTokens   int
}

// estimateTextTokens estimates the tokens of s: about four characters per token for alphabetic text, one
// per character for CJK and the other wide scripts.
func estimateTextTokens(s string) int {
	narrow, wide := 0, 0
	for _, r := range s {
		if r >= wideRuneStart {
			wide++
		} else {
			narrow++
		}
	}
	return (narrow+3)/4 + wide // four narrow characters to a token, rounded up
}

// EstimateTokens estimates rough token counts across messages (about 4 chars/token for alphabetic text, 1 per
// CJK character, plus overhead and 1000 per image).
func EstimateTokens(messages []types.Message) int {
	total := 0
	for _, m := range messages {
		total += perMessageTokens
		for _, p := range m.Content {
			total += estimatePartTokens(p)
		}
	}
	return total
}

// estimatePartTokens estimates the tokens one content part of a message takes.
func estimatePartTokens(p types.ContentPart) int {
	switch p.Type {
	case "text":
		return estimateTextTokens(p.Text)
	case "image":
		return perImageTokens
	case "tool_call":
		input := string(p.Input)
		if input == "" {
			input = "null"
		}
		return estimateTextTokens(p.Name) + estimateTextTokens(input) + perToolCallTokens
	case "tool_result":
		total := estimateTextTokens(p.Content) + perToolResultTokens
		for _, sub := range p.Parts {
			switch sub.Type {
			case "text":
				total += estimateTextTokens(sub.Text)
			case "image":
				total += perImageTokens
			default:
				total += estimateTextTokens(sub.ID+sub.Summary) + perArtifactRefTokens
			}
		}
		return total
	}
	return 0
}

// joinText joins the text parts of content, separated by sep.
func joinText(content []types.ContentPart, sep string) string {
	var parts []string
	for _, p := range content {
		if p.Type == "text" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, sep)
}

// DefaultConvertToLlm drops UI-only notices and normalizes compaction checkpoints to user messages.
func DefaultConvertToLlm(messages []types.Message) ([]types.Message, error) {
	out := make([]types.Message, 0, len(messages))
	for _, m := range messages {
		if m.Kind == "notice" {
			continue
		}
		if m.Kind == "compaction" {
			joined := joinText(m.Content, "\n")
			if strings.TrimSpace(joined) != "" {
				out = append(out, types.Message{
					Role:    "user",
					Content: []types.ContentPart{{Type: "text", Text: joined}},
				})
			}
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func msgHasToolCall(m types.Message) bool {
	if m.Role != "assistant" {
		return false
	}
	for _, p := range m.Content {
		if p.Type == "tool_call" {
			return true
		}
	}
	return false
}

func msgHasToolResult(m types.Message) bool {
	if m.Role != "user" {
		return false
	}
	for _, p := range m.Content {
		if p.Type == "tool_result" {
			return true
		}
	}
	return false
}

// settleCut moves cut so it does not split an assistant tool_call message from its answering user
// tool_result message, and returns 0 when all that would be compacted is an earlier compaction summary.
func settleCut(messages []types.Message, cut int) int {
	// With a cut past the last message there is no pair to keep together there.
	for cut > 0 && cut < len(messages) && msgHasToolResult(messages[cut]) && msgHasToolCall(messages[cut-1]) {
		cut--
	}
	if cut == 1 && messages[0].Kind == "compaction" {
		return 0
	}
	return cut
}

// FindCompactionCut chooses a split index so messages[:cut] can be compacted without splitting
// an assistant tool_call message from its answering user tool_result message.
func FindCompactionCut(messages []types.Message, keepRecent int) int {
	if keepRecent < 0 {
		keepRecent = 0
	}
	if len(messages) < 2 || len(messages) <= keepRecent {
		return 0
	}
	return settleCut(messages, len(messages)-keepRecent)
}

// FindCompactionCutByTokens is FindCompactionCut for a tail chosen by size: it keeps the newest messages that
// fit in keepTokens, but never fewer than minKeep, and returns 0 when everything fits.
func FindCompactionCutByTokens(messages []types.Message, keepTokens, minKeep int) int {
	if len(messages) < 2 {
		return 0
	}
	keepTokens = max(keepTokens, 0)
	minKeep = max(minKeep, 0)
	cut := len(messages)
	tail := 0
	for cut > 0 {
		t := EstimateTokens(messages[cut-1 : cut])
		if len(messages)-cut >= minKeep && tail+t > keepTokens {
			break
		}
		tail += t
		cut--
	}
	return settleCut(messages, cut)
}

// compactionCut is where the part of hist that compaction summarizes ends. An explicit KeepRecent keeps that
// many messages; without one the recent tail is whatever fits a token budget, which on a short conversation is
// capped so that most of it is still compacted.
func compactionCut(hist []types.Message, opts CompactOptions) int {
	if opts.KeepRecent != nil {
		return FindCompactionCut(hist, *opts.KeepRecent)
	}
	keep := defaultKeepTokens
	if opts.KeepTokens != nil {
		keep = max(0, *opts.KeepTokens)
	}
	keep = min(keep, EstimateTokens(hist)/tailShareDivisor)
	return FindCompactionCutByTokens(hist, keep, minKeepMessages)
}

// ShouldAutoCompact decides whether automatic compaction should run for a context of pressure tokens when the
// trigger is trigger tokens: the context must have reached the trigger, and what compaction would drop must be
// big enough to be worth a summary. With no trigger nothing runs.
func ShouldAutoCompact(messages []types.Message, pressure, trigger int, opts AutoCompactOptions) AutoCompactCheck {
	if trigger <= 0 || pressure < trigger {
		return AutoCompactCheck{}
	}
	cut := compactionCut(messages, opts.compactOptions(trigger))
	if cut <= 0 {
		return AutoCompactCheck{}
	}
	dropped := messages[:cut]
	if len(dropped) > 0 && dropped[0].Kind == "compaction" {
		dropped = dropped[1:] // an earlier summary is not new material
	}
	droppedTokens := EstimateTokens(dropped)

	minMessages := defaultMinDroppedMessages
	if opts.MinDroppedMessages != nil {
		minMessages = max(1, *opts.MinDroppedMessages)
	}
	minTokens := min(trigger, max(minDroppedTokensFloor, trigger/minDroppedTokensDivisor))
	if opts.MinDroppedTokens != nil {
		minTokens = max(0, *opts.MinDroppedTokens)
	}
	return AutoCompactCheck{
		Trigger:         len(dropped) >= minMessages && droppedTokens >= minTokens,
		Cut:             cut,
		DroppedMessages: len(dropped),
		DroppedTokens:   droppedTokens,
	}
}

// FormatCompactionSummary wraps summary text with the standard compaction header.
func FormatCompactionSummary(summary string) string {
	return compactionHeader + strings.TrimSpace(summary)
}

// toolCallNames maps each tool call id in messages to the tool's name.
func toolCallNames(messages []types.Message) map[string]string {
	names := make(map[string]string)
	for _, m := range messages {
		for _, p := range m.Content {
			if p.Type == "tool_call" && p.ID != "" {
				names[p.ID] = p.Name
			}
		}
	}
	return names
}

// clipRunes shortens s to at most n characters, marking the cut.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return sliceRunes(s, n) + "…"
}

// extractiveLine is one line of a basic extract for m, or "" when m has nothing to say.
func extractiveLine(m types.Message, names map[string]string) string {
	var parts []string
	for _, p := range m.Content {
		switch p.Type {
		case "text":
			if trimmed := strings.TrimSpace(p.Text); trimmed != "" {
				parts = append(parts, clipRunes(multiWSRe.ReplaceAllString(trimmed, " "), extractiveTextRunes))
			}
		case "image":
			parts = append(parts, "[image: "+p.MimeType+"]")
		case "tool_call":
			call := "called " + p.Name
			if args := strings.TrimSpace(string(p.Input)); args != "" && args != "{}" && args != "null" {
				call += "(" + clipRunes(multiWSRe.ReplaceAllString(args, " "), extractiveArgsRunes) + ")"
			}
			parts = append(parts, call)
		case "tool_result":
			name := names[p.CallID]
			if name != "" {
				name = " (" + name + ")"
			}
			if p.IsError != nil && *p.IsError {
				parts = append(parts, "tool error"+name+": "+clipRunes(multiWSRe.ReplaceAllString(p.Content, " "), extractiveErrorRunes))
			} else {
				parts = append(parts, "tool ok"+name)
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "- " + m.Role + ": " + strings.Join(parts, "; ")
}

// BuildExtractiveSummary creates a deterministic fallback summary when no model summarizer succeeds. It
// favors the newest messages, because they are what the work in progress depends on, and carries an earlier
// summary over in shortened form so a second compaction does not erase everything before the first.
func BuildExtractiveSummary(messages []types.Message) string {
	names := toolCallNames(messages)

	prior := ""
	if len(messages) > 0 && messages[0].Kind == "compaction" {
		prior = strings.TrimSpace(strings.TrimPrefix(joinText(messages[0].Content, "\n"), compactionHeader))
	}

	var lines []string // newest first
	omitted := 0
	budget := extractiveBudget
	for _, m := range slices.Backward(messages) {
		if m.Kind == "compaction" {
			continue
		}
		line := extractiveLine(m, names)
		if line == "" {
			continue
		}
		if budget <= 0 {
			omitted++
			continue
		}
		lines = append(lines, line)
		budget -= utf8.RuneCountInString(line)
	}

	var out []string
	if prior != "" {
		out = append(out, "Earlier summary (shortened):\n"+clipRunes(prior, extractivePriorRunes))
	}
	if len(lines) > 0 || omitted > 0 {
		var b strings.Builder
		b.WriteString("Messages before this point (basic extract; no model summary was available):")
		if omitted > 0 {
			b.WriteString("\n- (" + strconv.Itoa(omitted) + " earlier messages omitted)")
		}
		for _, line := range slices.Backward(lines) {
			b.WriteString("\n")
			b.WriteString(line)
		}
		out = append(out, b.String())
	}
	if len(out) == 0 {
		return "Earlier conversation compacted."
	}
	return strings.Join(out, "\n\n")
}

// sliceRunes is the first n characters of s. It stops reading at the cut, so it costs the same for a short
// prefix of a long string as for a short string.
func sliceRunes(s string, n int) string {
	for i := range s {
		if n <= 0 {
			return s[:i]
		}
		n--
	}
	return s
}
