package core

import (
	"encoding/json"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// ContextPartKey names one slice of what the next request to the model is made of.
type ContextPartKey string

const (
	ContextPartSystem       ContextPartKey = "system"       // the session's own system prompt
	ContextPartToolPrompts  ContextPartKey = "toolPrompts"  // what capability packs add to the system prompt
	ContextPartSkills       ContextPartKey = "skills"       // the skills catalog in the system prompt
	ContextPartInstructions ContextPartKey = "instructions" // the workspace's instruction files
	ContextPartTools        ContextPartKey = "tools"        // the tool definitions
	ContextPartUser         ContextPartKey = "user"         // what the user said
	ContextPartAssistant    ContextPartKey = "assistant"    // what the model answered
	ContextPartToolCalls    ContextPartKey = "toolCalls"    // the model's tool calls
	ContextPartToolResults  ContextPartKey = "toolResults"  // tool results sent in full
	ContextPartCleared      ContextPartKey = "cleared"      // tool results replaced by placeholders
	ContextPartSummary      ContextPartKey = "summary"      // compaction summaries standing in for older history
)

// contextPartOrder is the order the parts are reported in: the fixed prefix of every request first, then
// the history.
var contextPartOrder = []ContextPartKey{
	ContextPartSystem, ContextPartToolPrompts, ContextPartSkills, ContextPartInstructions, ContextPartTools,
	ContextPartSummary, ContextPartUser, ContextPartAssistant, ContextPartToolCalls, ContextPartToolResults,
	ContextPartCleared,
}

// ContextPart is the estimated size of one slice of the context. Count is how many messages (user, assistant,
// summary) or blocks (tool calls and results) it holds, and 0 for the parts of the system prompt.
type ContextPart struct {
	Key    ContextPartKey `json:"key"`
	Tokens int            `json:"tokens"`
	Count  int            `json:"count,omitempty"`
}

// ContextBreakdown is what the next request to the model would be made of, estimated the way automatic
// compaction estimates it. It is for showing, not for deciding anything.
type ContextBreakdown struct {
	// Window is the model's context window in tokens, 0 when it is not configured.
	Window int `json:"window"`
	// Trigger is the size at which automatic compaction starts, 0 when the session does not compact by itself.
	Trigger int `json:"trigger"`
	// Reported is the size of the latest request as the provider counted it, 0 before the first reply and
	// after a compaction, clearing or branch.
	Reported int `json:"reported"`
	// Estimated is the sum of Parts.
	Estimated int           `json:"estimated"`
	Parts     []ContextPart `json:"parts"`
}

// ContextBreakdown estimates what the session's next request to the model is made of: the system prompt, the
// tool definitions and the history as the model is shown it (cleared tool results as their placeholders,
// notices left out).
func (s *Session) ContextBreakdown() ContextBreakdown {
	s.mu.Lock()
	view := ApplyToolResultClearing(s.history, s.clearedCalls)
	cleared := make(map[string]struct{}, len(s.clearedCalls))
	for id := range s.clearedCalls {
		cleared[id] = struct{}{}
	}
	reported := s.lastContextTokens
	prov := s.provider
	model := s.model
	autoCompact := s.autoCompact
	s.mu.Unlock()

	sizes := map[ContextPartKey]*ContextPart{}
	add := func(key ContextPartKey, tokens, count int) {
		p := sizes[key]
		if p == nil {
			p = &ContextPart{Key: key}
			sizes[key] = p
		}
		p.Tokens += tokens
		p.Count += count
	}

	// The system prompt, piece by piece (systemPromptParts takes s.mu itself).
	sp := s.systemPromptParts()
	for _, b := range sp.base {
		add(ContextPartSystem, estimateTextTokens(b), 0)
	}
	for _, pp := range sp.packs {
		key := ContextPartToolPrompts
		if pp.ID == "skills" {
			key = ContextPartSkills
		}
		add(key, estimateTextTokens(pp.Prompt), 0)
	}
	if inst := WithInstructions("", sp.instructions); inst != "" {
		add(ContextPartInstructions, estimateTextTokens(inst), 0)
	}
	for _, spec := range s.toolRegistry.Specs() {
		if b, err := json.Marshal(spec); err == nil {
			add(ContextPartTools, estimateTextTokens(string(b)), 0)
		}
	}

	for _, m := range view {
		addMessage(add, m, cleared)
	}

	window := 0
	if prov != nil {
		window = s.contextWindowFor(prov.ID(), model)
	}
	trigger := 0
	if autoCompact != nil {
		trigger = autoCompact.Trigger(window)
	}

	out := ContextBreakdown{Window: window, Trigger: trigger, Reported: reported, Parts: []ContextPart{}}
	for _, key := range contextPartOrder {
		if p := sizes[key]; p != nil && p.Tokens > 0 {
			out.Parts = append(out.Parts, *p)
			out.Estimated += p.Tokens
		}
	}
	return out
}

// addMessage files one message of the history under the parts it adds to. Each message's own overhead goes to
// the part the message as a whole belongs to, so the history's parts add up to EstimateTokens of it.
func addMessage(add func(ContextPartKey, int, int), m types.Message, cleared map[string]struct{}) {
	switch m.Kind {
	case "notice":
		return // never sent to the model
	case "compaction":
		total := perMessageTokens
		for _, p := range m.Content {
			total += estimatePartTokens(p)
		}
		add(ContextPartSummary, total, 1)
		return
	}

	own := ContextPartUser
	if m.Role == "assistant" {
		own = ContextPartAssistant
	}
	ownTokens := perMessageTokens
	ownCount := 0
	var results ContextPartKey // the part the message's tool results are in; toolResults if they are in both
	for _, p := range m.Content {
		switch p.Type {
		case "tool_call":
			add(ContextPartToolCalls, estimatePartTokens(p), 1)
		case "tool_result":
			key := ContextPartToolResults
			if _, ok := cleared[p.CallID]; ok {
				key = ContextPartCleared
			}
			if results != ContextPartToolResults {
				results = key
			}
			add(key, estimatePartTokens(p), 1)
		default:
			if t := estimatePartTokens(p); t > 0 {
				ownTokens += t
				ownCount = 1
			}
		}
	}
	// A user message made only of tool results is the results' message: its overhead goes with them.
	if ownCount == 0 && own == ContextPartUser && results != "" {
		add(results, ownTokens, 0)
		return
	}
	if own == ContextPartAssistant && ownCount == 0 && msgHasToolCall(m) {
		add(ContextPartToolCalls, ownTokens, 0)
		return
	}
	add(own, ownTokens, ownCount)
}
