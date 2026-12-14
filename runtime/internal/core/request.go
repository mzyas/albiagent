package core

import (
	"context"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// trackedRunTurn runs one model request and reports it to the session's listeners: request_start before it
// goes out, request_end once the provider has returned, so a client can show what is in flight and how long
// each request took. Every request the session makes for itself goes through here; the end is published
// before the caller does anything with the result, so it always precedes the step's assistant_end.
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
	var firstMu sync.Mutex
	var firstToken *int64
	res, err := prov.RunTurn(ctx, req, func(ev types.StreamEvent) {
		firstMu.Lock()
		if firstToken == nil {
			ms := time.Since(started).Milliseconds()
			firstToken = &ms
		}
		firstMu.Unlock()
		if onEvent != nil {
			onEvent(ev)
		}
	})

	end := KernelEvent{
		Type:       EventRequestEnd,
		ID:         id,
		Purpose:    purpose,
		Step:       step,
		Provider:   prov.ID(),
		Model:      req.Model,
		DurationMs: time.Since(started).Milliseconds(),
	}
	firstMu.Lock()
	end.FirstTokenMs = firstToken
	firstMu.Unlock()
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
