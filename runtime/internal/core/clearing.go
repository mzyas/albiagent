package core

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// Tool-result clearing is the first phase of automatic compaction. Old tool results are usually the bulk of a
// long coding session and the part the model needs least, so before anything is summarized their bodies are
// replaced by a short placeholder. It is a view over the history: the messages and their nodes stay as they
// are on disk and in the panel, and only the requests to the model (and the estimates made for them) see the
// placeholders. That keeps node ids, snapshots and the saved session untouched.

const (
	defaultClearKeepResults     = 4
	defaultClearMinResultTokens = 200
	defaultClearTargetRatio     = 0.5
)

func (o ToolClearingOptions) keepResults() int {
	if o.KeepResults > 0 {
		return o.KeepResults
	}
	return defaultClearKeepResults
}

func (o ToolClearingOptions) minResultTokens() int {
	if o.MinResultTokens > 0 {
		return o.MinResultTokens
	}
	return defaultClearMinResultTokens
}

func (o ToolClearingOptions) targetRatio() float64 {
	if o.TargetRatio > 0 && o.TargetRatio < 1 {
		return o.TargetRatio
	}
	return defaultClearTargetRatio
}

func (o ToolClearingOptions) atLeast(trigger int) int {
	if o.AtLeastTokens > 0 {
		return o.AtLeastTokens
	}
	return max(1, trigger/10)
}

// clearedToolResult is part with its body replaced by a placeholder. The placeholder depends only on the part,
// so it is the same bytes on every request, which is what lets the prompt cache cover it.
func clearedToolResult(part types.ContentPart) types.ContentPart {
	chars := utf8.RuneCountInString(part.Content)
	images := 0
	var refs []types.ToolResultPart
	for _, sub := range part.Parts {
		switch sub.Type {
		case "text":
			chars += utf8.RuneCountInString(sub.Text)
		case "image":
			images++
		case "artifact_ref":
			refs = append(refs, sub)
		}
	}
	size := fmt.Sprintf("%d characters", chars)
	if images > 0 {
		size += fmt.Sprintf(" and %d image(s)", images)
	}
	hint := "Run the tool again if you need it."
	if len(refs) > 0 {
		hint = fmt.Sprintf("The full output is saved as artifact %q; call read_artifact to read it.", refs[0].ID)
	}
	out := part
	out.Content = fmt.Sprintf("[Tool result cleared to save context (%s). %s]", size, hint)
	out.Parts = refs
	return out
}

// ApplyToolResultClearing returns messages with the results of the calls in cleared replaced by placeholders.
// It copies only the messages it changes and never modifies its input.
func ApplyToolResultClearing(messages []types.Message, cleared map[string]struct{}) []types.Message {
	out := make([]types.Message, len(messages))
	copy(out, messages)
	if len(cleared) == 0 {
		return out
	}
	for i, m := range messages {
		if m.Role != "user" {
			continue
		}
		var content []types.ContentPart
		for j, p := range m.Content {
			if p.Type != "tool_result" {
				continue
			}
			if _, ok := cleared[p.CallID]; !ok {
				continue
			}
			if content == nil {
				content = append([]types.ContentPart(nil), m.Content...)
			}
			content[j] = clearedToolResult(p)
		}
		if content != nil {
			out[i].Content = content
		}
	}
	return out
}

// ToolClearingPlan is the tool results PlanToolResultClearing chose to clear.
type ToolClearingPlan struct {
	CallIDs     []string
	FreedTokens int
}

// clearingCandidate is a tool result that may be cleared.
type clearingCandidate struct {
	callID string
	freed  int // estimated tokens that clearing it frees
}

// locatedResult is a tool result part and the index of the message that holds it.
type locatedResult struct {
	msg  int
	part types.ContentPart
}

// locateToolResults lists every tool result in messages, oldest first.
func locateToolResults(messages []types.Message) []locatedResult {
	var results []locatedResult
	for i, m := range messages {
		if m.Role != "user" {
			continue
		}
		for _, p := range m.Content {
			if p.Type == "tool_result" {
				results = append(results, locatedResult{msg: i, part: p})
			}
		}
	}
	return results
}

// lastAssistantIndex is the index of the last assistant message, or -1 when there is none.
func lastAssistantIndex(messages []types.Message) int {
	for i, m := range slices.Backward(messages) {
		if m.Role == "assistant" {
			return i
		}
	}
	return -1
}

// clearingCandidates lists the tool results that may be cleared, oldest first. It leaves out the newest few, those
// after the last assistant message (the model is about to read them for the first time), those cleared already,
// and those too small to matter.
func clearingCandidates(messages []types.Message, cleared map[string]struct{}, opts ToolClearingOptions) []clearingCandidate {
	lastAssistant := lastAssistantIndex(messages)
	results := locateToolResults(messages)
	eligible := len(results) - opts.keepResults()

	var candidates []clearingCandidate
	for i, r := range results {
		if i >= eligible || r.msg >= lastAssistant || r.part.CallID == "" {
			continue
		}
		if _, done := cleared[r.part.CallID]; done {
			continue
		}
		before := estimatePartTokens(r.part)
		if before < opts.minResultTokens() {
			continue
		}
		if freed := before - estimatePartTokens(clearedToolResult(r.part)); freed > 0 {
			candidates = append(candidates, clearingCandidate{callID: r.part.CallID, freed: freed})
		}
	}
	return candidates
}

// PlanToolResultClearing chooses which old tool results to clear to bring the context from pressure tokens down
// to a share of trigger. It returns nothing when clearing would free less than the prompt cache it spoils is
// worth: every clearing changes the request's prefix, so it should be rare and large.
func PlanToolResultClearing(messages []types.Message, cleared map[string]struct{}, pressure, trigger int, opts ToolClearingOptions) ToolClearingPlan {
	if opts.Disabled || trigger <= 0 {
		return ToolClearingPlan{}
	}
	need := pressure - int(float64(trigger)*opts.targetRatio())
	if need <= 0 {
		return ToolClearingPlan{}
	}

	var plan ToolClearingPlan
	// Oldest first: the oldest output is the least likely to matter to what happens next.
	for _, c := range clearingCandidates(messages, cleared, opts) {
		if plan.FreedTokens >= need {
			break
		}
		plan.CallIDs = append(plan.CallIDs, c.callID)
		plan.FreedTokens += c.freed
	}
	if plan.FreedTokens < opts.atLeast(trigger) {
		return ToolClearingPlan{}
	}
	return plan
}
