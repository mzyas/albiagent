package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	// summaryToolResultRunes is how much of each end of a tool result a clipped summary request keeps.
	summaryToolResultRunes = 2000
	// summaryWindowShare is the share of the model's window a summary request may fill before its history is
	// clipped.
	summaryWindowShare = 0.9
	// verbatimUserTokens is the budget of the block that repeats the user's own messages word for word.
	verbatimUserTokens = 4000
	// verbatimUserMessageRunes caps one message in that block.
	verbatimUserMessageRunes = 3000
	// degradedReasonRunes caps the reason shown when the model could not write a summary.
	degradedReasonRunes = 160
	// minSummaryBudgetTokens is the least a clipped summary request is cut down to.
	minSummaryBudgetTokens = 1000
)

var (
	errSummaryRefused = errors.New("the model declined to summarize")
	errSummaryEmpty   = errors.New("the model returned no text")
)

// summarizerPrompt is the instruction that ends a summary request. The request carries the session's own system
// prompt, tool specs and messages, so that its prefix is the one the conversation has been caching; this tells
// the model to stop being the agent for a moment.
func summarizerPrompt(instructions string) string {
	lines := []string{
		"The conversation above is about to be replaced by a summary, and the work will continue from that summary alone. Write the summary now. Do not call tools; reply with plain text only.",
		"",
		"Prefer recall over brevity: leave out pleasantries, never leave out something the work depends on. Keep exact file paths, identifiers, commands, versions, and error messages as they were written.",
		"",
		`Use these sections, in this order, and write "none" under a section with nothing in it:`,
		"## Goal\nWhat the user is trying to achieve, in their words where the wording matters.",
		"## Constraints and preferences\nInstructions, conventions, and things the user ruled out.",
		"## Decisions\nWhat was decided, and why.",
		"## Work done\nFiles read, created, or changed (with paths), and commands run with what they returned.",
		"## Problems\nFailing tests and errors, and what is known about their cause.",
		"## Open items\nWhat is not done yet.",
		"## Next step\nThe very next action to take.",
	}
	if extra := strings.TrimSpace(instructions); extra != "" {
		lines = append(lines, "", "Additional focus: "+extra)
	}
	return strings.Join(lines, "\n")
}

// summaryResult is what summarizing the dropped messages came to.
type summaryResult struct {
	// Text is the summary itself.
	Text string
	// Verbatim is the user's own messages from the dropped part, which go after the summary in the compaction
	// message but are not part of Text.
	Verbatim string
	// Degraded is set when the model could not write the summary and Text is a basic extract; Reason says why.
	Degraded bool
	Reason   string
}

func degradedSummary(dropped []types.Message, reason string) summaryResult {
	reason = clipRunes(strings.Join(strings.Fields(reason), " "), degradedReasonRunes)
	return summaryResult{Text: BuildExtractiveSummary(dropped), Degraded: true, Reason: reason}
}

// contextWindowFor is the context window of model on provider providerID, or 0 when the session's providers
// do not know it.
func (s *Session) contextWindowFor(providerID, model string) int {
	if lookup, ok := s.registry.(types.ContextWindowLookup); ok {
		return lookup.ContextWindow(providerID, model)
	}
	return 0
}

// promptOverhead estimates what a system prompt and tool specs add to every request.
func promptOverhead(system string, tools []types.ToolSpec) int {
	total := estimateTextTokens(system)
	for _, spec := range tools {
		if b, err := json.Marshal(spec); err == nil {
			total += estimateTextTokens(string(b))
		}
	}
	return total
}

// summarizeMessages writes the summary that stands in for dropped.
//
// The default summarizer asks the session's own model, with the session's own system prompt and tools, so that
// the request starts with the prefix the conversation has been caching and the tool calls in the history have
// the tool definitions they need. A model that cannot write the summary does not fail the compaction: a basic
// extract stands in, and the result says so.
func (s *Session) summarizeMessages(
	ctx context.Context,
	prov types.Provider,
	model string,
	dropped []types.Message,
	opts CompactOptions,
) (summaryResult, error) {
	if opts.Summarizer != nil {
		return customSummary(ctx, dropped, opts)
	}
	history, err := s.convertToLlm(dropped)
	if err != nil {
		return degradedSummary(dropped, "the history could not be prepared: "+err.Error()), nil
	}
	text, err := s.requestSummary(ctx, prov, model, history, opts.Instructions)
	switch {
	case err == nil:
		return summaryResult{Text: text, Verbatim: verbatimUserMessages(dropped)}, nil
	case ctx.Err() != nil:
		return summaryResult{}, err // aborted: not something a basic extract should paper over
	default:
		return degradedSummary(dropped, err.Error()), nil
	}
}

// customSummary runs the summarizer a host supplied. Its errors fail the compaction, as the host asked for it.
func customSummary(ctx context.Context, dropped []types.Message, opts CompactOptions) (summaryResult, error) {
	text, err := opts.Summarizer(ctx, dropped, opts.Instructions)
	if err != nil {
		return summaryResult{}, err
	}
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		return summaryResult{Text: trimmed}, nil
	}
	return degradedSummary(dropped, "the summarizer returned nothing"), nil
}

// requestSummary asks the model on prov to summarize history and returns its text. The request is the
// conversation's own, with a closing instruction added, and is sent as it is unless it plainly does not fit.
func (s *Session) requestSummary(
	ctx context.Context,
	prov types.Provider,
	model string,
	history []types.Message,
	instructions string,
) (string, error) {
	system := s.buildSystemPrompt()
	tools := s.toolRegistry.Specs()
	prompt := summarizerPrompt(instructions)
	instruction := types.Message{Role: "user", Content: []types.ContentPart{{Type: "text", Text: prompt}}}
	ask := func(messages []types.Message) (types.TurnResult, error) {
		return s.trackedRunTurn(ctx, prov, types.TurnRequest{
			Model:    model,
			System:   system,
			Messages: append(slices.Clone(messages), instruction),
			Tools:    tools,
		}, RequestPurposeSummary, 0, nil)
	}

	fixed := promptOverhead(system, tools) + estimateTextTokens(prompt)
	history, clipped := s.fitForSummary(prov.ID(), model, history, fixed)
	res, err := ask(history)
	if err != nil && ctx.Err() == nil && !clipped && errors.Is(err, types.ErrContextOverflow) {
		// The estimate was too kind; try again with half.
		res, err = ask(clipForSummary(history, max(EstimateTokens(history)/2, minSummaryBudgetTokens)))
	}
	if err != nil {
		return "", err
	}
	if res.StopReason == types.StopReasonRefusal {
		return "", errSummaryRefused
	}
	text := strings.TrimSpace(joinText(res.Message.Content, ""))
	if text == "" {
		return "", errSummaryEmpty
	}
	return text, nil
}

// fitForSummary clips history when it would not fit the model's window together with the fixed part of the
// request (fixed tokens), and reports whether it did. A model whose window is not known gets the history as it is.
func (s *Session) fitForSummary(providerID, model string, history []types.Message, fixed int) ([]types.Message, bool) {
	window := s.contextWindowFor(providerID, model)
	if window <= 0 {
		return history, false
	}
	budget := int(float64(window)*summaryWindowShare) - fixed
	if EstimateTokens(history) <= budget {
		return history, false
	}
	return clipForSummary(history, max(budget, minSummaryBudgetTokens)), true
}

// headTail keeps the first and last n characters of s and says how many were left out between them.
func headTail(s string, n int) string {
	if len(s) <= 2*n { // never more characters than bytes
		return s
	}
	total := utf8.RuneCountInString(s)
	if total <= 2*n {
		return s
	}
	tail, _ := LastRunes(s, n)
	return sliceRunes(s, n) + fmt.Sprintf("\n…[%d characters left out]…\n", total-2*n) + tail
}

// clipToolResult is a tool result part with its text shortened to its two ends and its images dropped, and
// whether that changed anything.
func clipToolResult(p types.ContentPart) (types.ContentPart, bool) {
	changed := false
	if clipped := headTail(p.Content, summaryToolResultRunes); clipped != p.Content {
		p.Content = clipped
		changed = true
	}
	if len(p.Parts) == 0 {
		return p, changed
	}
	parts := make([]types.ToolResultPart, 0, len(p.Parts))
	for _, part := range p.Parts {
		switch part.Type {
		case "image":
			changed = true
			continue
		case "text":
			if clipped := headTail(part.Text, summaryToolResultRunes); clipped != part.Text {
				part.Text = clipped
				changed = true
			}
		}
		parts = append(parts, part)
	}
	p.Parts = parts
	return p, changed
}

// clipMessageForSummary is m with its bulky content shortened: tool results keep their two ends and images
// give way to a note. It never changes m itself.
func clipMessageForSummary(m types.Message) types.Message {
	if m.Role != "user" {
		return m
	}
	changed := false
	content := make([]types.ContentPart, len(m.Content))
	for i, p := range m.Content {
		switch p.Type {
		case "image":
			p = types.ContentPart{Type: "text", Text: "[image left out]"}
			changed = true
		case "tool_result":
			var clipped bool
			p, clipped = clipToolResult(p)
			changed = changed || clipped
		}
		content[i] = p
	}
	if !changed {
		return m
	}
	m.Content = content
	return m
}

// clipForSummary shortens messages to about budget tokens for a summary request that would not fit as it is: it
// clips tool results first and, if that is not enough, leaves out the oldest messages, never splitting a tool
// call from its result.
func clipForSummary(messages []types.Message, budget int) []types.Message {
	out := make([]types.Message, len(messages))
	for i, m := range messages {
		out[i] = clipMessageForSummary(m)
	}
	if EstimateTokens(out) <= budget {
		return out
	}
	cut := FindCompactionCutByTokens(out, budget, minKeepMessages)
	if cut <= 0 {
		return out
	}
	note := types.Message{Role: "user", Content: []types.ContentPart{{
		Type: "text",
		Text: fmt.Sprintf("[%d earlier messages are left out of this request so that it fits the context window]", cut),
	}}}
	return append([]types.Message{note}, out[cut:]...)
}

// userText is the text of a user message, or "" when it has none (a message that only carries tool results).
func userText(m types.Message) string {
	return strings.TrimSpace(joinText(m.Content, "\n"))
}

// verbatimUserMessages repeats the user's own messages from dropped word for word, newest first under a token
// budget but in the order they were written. A summary can lose the exact wording of a request; these are the
// requests the work is measured against. The newest message is always included.
func verbatimUserMessages(dropped []types.Message) string {
	var picked []string // newest first
	budget := verbatimUserTokens
	for _, m := range slices.Backward(dropped) {
		if m.Role != "user" || m.Kind == "compaction" || m.Kind == "notice" {
			continue
		}
		text := userText(m)
		if text == "" {
			continue
		}
		if utf8.RuneCountInString(text) > verbatimUserMessageRunes {
			text = clipRunes(text, verbatimUserMessageRunes)
		}
		tokens := estimateTextTokens(text)
		if len(picked) > 0 && tokens > budget {
			break
		}
		picked = append(picked, text)
		budget -= tokens
	}
	if len(picked) == 0 {
		return ""
	}
	slices.Reverse(picked)
	return "## User messages from the compacted part (verbatim)\n\n" + strings.Join(picked, "\n\n---\n\n")
}

// compactionNotice is the notice that reports a compaction.
func compactionNotice(res CompactResult) string {
	verb := "Compacted"
	if res.Auto {
		verb = "Auto-compacted"
	}
	text := fmt.Sprintf("%s %d earlier message(s); kept %d.", verb, res.DroppedCount, res.KeptCount)
	if res.Degraded {
		text += fmt.Sprintf(" The model could not write a summary (%s), so a basic extract of the earlier messages stands in for it.", res.Reason)
	}
	return text
}
