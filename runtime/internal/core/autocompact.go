package core

import (
	"context"
	"fmt"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// overflowKeepResults is how many of the newest tool results survive the clearing that follows an overflow. The
// usual number was evidently too many.
const overflowKeepResults = 2

// compactionState is what the compaction decisions of one step are made from: the history as the model is shown
// it, and how big that is next to the trigger of the model the session is on right now.
type compactionState struct {
	view []types.Message
	// tokens is the estimate of view alone.
	tokens int
	// pressure is what the next request is expected to take: tokens and the prompt's overhead, or what the
	// provider last reported if that is more.
	pressure int
	// trigger is the pressure at which compaction starts for the current model.
	trigger int
}

// compactionState takes the state of the session. The trigger follows the model the session is on right now,
// so switching to a model with another window moves it.
func (s *Session) compactionState(opts AutoCompactOptions, overhead int) compactionState {
	s.mu.Lock()
	view := ApplyToolResultClearing(s.history, s.clearedCalls)
	reported := s.lastContextTokens
	prov := s.provider
	model := s.model
	s.mu.Unlock()

	tokens := EstimateTokens(view)
	return compactionState{
		view:     view,
		tokens:   tokens,
		pressure: max(tokens+overhead, reported),
		trigger:  opts.Trigger(s.contextWindowFor(prov.ID(), model)),
	}
}

// autoCompactStep runs before each model call of a turn. When the context is as large as the trigger for the
// active model it first clears old tool results and, if that is not enough, compacts the history, so the call
// that follows fits. system and tools are the request's own, for the size of what they add to it. It reports
// pause when compacting did not make the context smaller, so the turn does not try again on every step.
func (s *Session) autoCompactStep(ctx context.Context, system string, tools []types.ToolSpec) (pause bool, err error) {
	if s.autoCompact == nil {
		return false, nil
	}
	opts := *s.autoCompact
	overhead := promptOverhead(system, tools)

	st := s.compactionState(opts, overhead)
	if st.pressure < st.trigger {
		return false, nil
	}

	// Phase one: clearing old tool results is the lightest way to make room. It changes the request's prefix
	// only once per batch, because it clears well below the trigger.
	if s.clearOldToolResults(st, opts.Clearing) {
		st = s.compactionState(opts, overhead)
		if st.pressure < st.trigger {
			return false, nil
		}
	}

	// Phase two: summarize.
	if !ShouldAutoCompact(st.view, st.pressure, st.trigger, opts).Trigger {
		return false, nil
	}
	res, err := s.compactInternal(ctx, opts.compactOptions(st.trigger))
	if err != nil {
		return false, err
	}
	return !res.Compacted || s.compactionState(opts, overhead).tokens >= st.tokens, nil
}

// clearOldToolResults clears old tool results from st's view, if that is worth doing, and reports whether it did.
// The change and its notice are made under one lock, as for any state that a snapshot reports.
func (s *Session) clearOldToolResults(st compactionState, opts ToolClearingOptions) bool {
	s.mu.Lock()
	plan := PlanToolResultClearing(st.view, s.clearedCalls, st.pressure, st.trigger, opts)
	if len(plan.CallIDs) == 0 {
		s.mu.Unlock()
		return false
	}
	if s.clearedCalls == nil {
		s.clearedCalls = make(map[string]struct{}, len(plan.CallIDs))
	}
	for _, id := range plan.CallIDs {
		s.clearedCalls[id] = struct{}{}
	}
	s.lastContextTokens = 0
	s.publishLocked(KernelEvent{
		Type: EventNotice,
		Text: fmt.Sprintf("Cleared %d old tool result(s), about %d tokens, to make room. Their full text stays in the transcript.", len(plan.CallIDs), plan.FreedTokens),
	}, nil)
	s.mu.Unlock()
	s.deliver()
	return true
}

// overflowCompactOptions is the compaction that follows an overflow: the tail is a budgeted half of the usual
// one, since the usual one evidently left too much, whatever KeepRecent says.
func (o AutoCompactOptions) overflowCompactOptions(trigger int) CompactOptions {
	co := o.compactOptions(trigger)
	keep := max(minKeepTokens, *co.KeepTokens/2)
	co.KeepRecent = nil
	co.KeepTokens = &keep
	return co
}

// recoverFromOverflow makes room after the provider turned a request down for not fitting the model's context
// window. The estimates did not see it coming, so it does not consult them: it clears old tool results harder
// than usual and compacts the history down to a small tail. It reports whether it changed anything; if not, a
// second attempt would fail the same way.
func (s *Session) recoverFromOverflow(ctx context.Context, system string, tools []types.ToolSpec) (bool, error) {
	opts := *s.autoCompact

	st := s.compactionState(opts, promptOverhead(system, tools))
	st.pressure = max(st.pressure, st.trigger) // it did not fit, whatever the estimate says

	clearing := opts.Clearing
	clearing.KeepResults = overflowKeepResults
	cleared := s.clearOldToolResults(st, clearing)

	res, err := s.compactInternal(ctx, opts.overflowCompactOptions(st.trigger))
	if err != nil {
		return false, err
	}
	return cleared || res.Compacted, nil
}
