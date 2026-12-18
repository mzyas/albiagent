package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// trackedRunTurn runs one model request and reports it to the session's listeners: request_start before it
// goes out, request_first_token when the model begins to answer, request_end once the provider has returned,
// so a client can show what is in flight and how long each request took. Every request the session makes for
// itself goes through here; the end is published before the caller does anything with the result, so it always
// precedes the step's assistant_end.
//
// step is the step of the turn for purpose RequestPurposeStep and is ignored otherwise. onEvent may be nil.
func (s *Session) trackedRunTurn(
	ctx context.Context,
	prov types.Provider,
	req types.TurnRequest,
	purpose RequestPurpose,
	step int,
	onEvent func(types.StreamEvent),
) (types.TurnResult, error) {
	id := newHistoryID()
	started := time.Now()
	s.emit(KernelEvent{
		Type:     EventRequestStart,
		ID:       id,
		Purpose:  purpose,
		Step:     step,
		Provider: prov.ID(),
		Model:    req.Model,
		At:       started.UnixMilli(),
	})

	// A provider may call onEvent from another goroutine than the one RunTurn returns on.
	var firstToken atomic.Pointer[int64]
	reportFirstToken := sync.OnceFunc(func() {
		ms := time.Since(started).Milliseconds()
		firstToken.Store(&ms)
		s.emit(KernelEvent{Type: EventRequestFirstToken, ID: id, FirstTokenMs: &ms})
	})
	res, err := prov.RunTurn(ctx, req, func(ev types.StreamEvent) {
		if onEvent != nil {
			onEvent(ev)
		}
		// After the delta it came with, so a client that knows of no text or reasoning by now is watching the
		// model write a tool call.
		reportFirstToken()
	})

	end := KernelEvent{
		Type:         EventRequestEnd,
		ID:           id,
		Purpose:      purpose,
		Step:         step,
		Provider:     prov.ID(),
		Model:        req.Model,
		DurationMs:   time.Since(started).Milliseconds(),
		FirstTokenMs: firstToken.Load(),
	}
	switch {
	case err == nil:
		end.Outcome = RequestOutcomeOK
		end.Usage = res.Usage
		end.StopReason = res.StopReason
	case ctx.Err() != nil:
		end.Outcome = RequestOutcomeAborted
	default:
		end.Outcome = RequestOutcomeError
	}
	s.emit(end)
	return res, err
}

// noteRequestLocked keeps the books on the requests to the model, from the events about them: the step the turn
// is at, the totals, which it adds to the end of a request, and the latest events.
func (s *Session) noteRequestLocked(ev *LoggedEvent) {
	switch {
	case ev.Type == EventRequestStart && ev.Purpose == RequestPurposeStep:
		step := ev.Step
		s.turnStep = &step
	case ev.Type == EventRequestEnd:
		s.requestTotals.add(ev.KernelEvent)
		totals := s.requestTotals
		ev.Totals = &totals
	}
	s.requestLog = appendBounded(s.requestLog, *ev, maxRequestLog)
}
