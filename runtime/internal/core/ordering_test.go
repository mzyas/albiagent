package core

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// replyingProvider answers every turn with "ok", after calling during if it is set.
func replyingProvider(during func(onEvent func(types.StreamEvent))) *funcProvider {
	return &funcProvider{
		id:           "scripted",
		defaultModel: "m1",
		run: func(_ context.Context, _ types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
			if during != nil {
				during(onEvent)
			}
			return types.TurnResult{
				Message:    types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: "ok"}}},
				StopReason: types.StopReasonEndTurn,
			}, nil
		},
	}
}

func newScriptedSession(t *testing.T, p types.Provider) *Session {
	t.Helper()
	sess, err := NewSession(SessionOptions{Providers: makeTestRegistry(p), Provider: "scripted"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Dispose(context.Background()) })
	return sess
}

// delivered waits until every published event has reached the listeners.
func delivered(sess *Session) {
	for {
		sess.mu.Lock()
		done := len(sess.outbox) == 0 && !sess.delivering
		sess.mu.Unlock()
		if done {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// settle waits until the session is idle with nothing queued.
func settle(t *testing.T, sess *Session) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if err := sess.WaitForIdle(ctx); err != nil {
			t.Fatal("the session did not become idle:", err)
		}
		q := sess.Queues()
		if sess.Status() == "idle" && len(q.Steer)+len(q.FollowUp) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("input is stranded: status %s, queues %+v", sess.Status(), q)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestEventsReachAListenerOneAtATimeAndInOrder(t *testing.T) {
	holding, release := make(chan struct{}), make(chan struct{})
	var hold sync.Once
	sess := newScriptedSession(t, replyingProvider(func(onEvent func(types.StreamEvent)) {
		onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "a"})
	}))
	var inside atomic.Int32
	var overlapped atomic.Bool
	var mu sync.Mutex
	var seqs []int64
	sess.On(func(ev LoggedEvent) {
		if inside.Add(1) > 1 {
			overlapped.Store(true)
		}
		defer inside.Add(-1)
		mu.Lock()
		seqs = append(seqs, ev.Seq)
		mu.Unlock()
		if ev.Type == EventTextDelta {
			hold.Do(func() {
				close(holding)
				<-release
			})
		}
	})

	done := make(chan error, 1)
	go func() { done <- sess.Send(context.Background(), "go") }()
	<-holding
	// Another goroutine has something to report while the listener is still busy.
	queued := make(chan struct{})
	go func() {
		defer close(queued)
		if _, err := sess.FollowUp("later"); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Error("FollowUp waited for a busy listener")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	settle(t, sess)

	if overlapped.Load() {
		t.Error("the listener was called while it was still handling an earlier event")
	}
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Fatalf("events arrived out of order: %v", seqs)
		}
	}
}

func TestStatusEventsAlternateThroughBackToBackTurns(t *testing.T) {
	for round := 0; round < 40; round++ {
		sess := newScriptedSession(t, replyingProvider(nil))
		var mu sync.Mutex
		var got []LoggedEvent
		sess.On(func(ev LoggedEvent) {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		})
		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 25; i++ {
					if _, err := sess.FollowUp(strconv.Itoa(i)); err != nil {
						t.Error(err)
					}
					time.Sleep(time.Duration(i%5) * 20 * time.Microsecond)
				}
			}()
		}
		wg.Wait()
		settle(t, sess)
		delivered(sess)

		mu.Lock()
		state, lastSeq := "idle", int64(0)
		var queued []types.QueuedInput
		for _, ev := range got {
			if ev.Seq <= lastSeq {
				t.Fatalf("round %d: event %d (%s) arrived after event %d", round, ev.Seq, ev.Type, lastSeq)
			}
			lastSeq = ev.Seq
			switch ev.Type {
			case EventStatus:
				if ev.State == state {
					t.Fatalf("round %d: two %q statuses in a row at event %d", round, state, ev.Seq)
				}
				state = ev.State
			case EventQueueChanged:
				queued = ev.FollowUp
			}
		}
		mu.Unlock()
		if state != "idle" || len(queued) != 0 {
			t.Fatalf("round %d: clients are left showing status %q and %d queued", round, state, len(queued))
		}
	}
}

func TestSendReturnsOnlyAfterItsEventsReachedTheListeners(t *testing.T) {
	gate, holding, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	sess := newScriptedSession(t, replyingProvider(func(func(types.StreamEvent)) { <-gate }))
	var idle atomic.Bool
	sess.On(func(ev LoggedEvent) {
		switch {
		case ev.Type == EventTaskStart:
			close(holding)
			<-release
		case ev.Type == EventStatus && ev.State == "idle":
			idle.Store(true)
		}
	})
	done := make(chan error, 1)
	go func() { done <- sess.Send(context.Background(), "go") }()
	for sess.Status() != "running" {
		time.Sleep(time.Millisecond)
	}
	// A goroutine other than the turn's is delivering, and slowly, when the turn ends.
	go func() {
		_, err := sess.StartBackgroundTask(BackgroundTaskSpec{
			Label: "slow",
			Run:   func(context.Context, BackgroundTaskRunContext) (string, error) { return "", errors.New("stop") },
		})
		if err != nil {
			t.Error(err)
		}
	}()
	<-holding
	close(gate)
	time.AfterFunc(100*time.Millisecond, func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !idle.Load() {
		t.Error("Send returned before the listeners had its turn's events")
	}
	settle(t, sess)
}

func TestListenersMayCallBackIntoTheSession(t *testing.T) {
	sess := newScriptedSession(t, replyingProvider(nil))
	var once sync.Once
	sess.On(func(ev LoggedEvent) {
		if ev.Type != EventStatus {
			return
		}
		if ev.State == "running" {
			once.Do(func() { _, _ = sess.FollowUp("from a listener") })
			return
		}
		sess.CancelQueued("nothing")
		sess.Abort()
		_ = sess.RefreshProvider()
		_ = sess.SwitchProvider("scripted", "m2")
	})
	done := make(chan error, 1)
	go func() { done <- sess.Send(context.Background(), "go") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a listener that calls the session deadlocked it")
	}
	settle(t, sess)
}

func TestInputQueuedDuringCompactionRunsAfterIt(t *testing.T) {
	for name, enqueue := range map[string]func(*Session, string) (types.QueuedInput, error){
		"steer":     (*Session).Steer,
		"follow-up": (*Session).FollowUp,
	} {
		t.Run(name, func(t *testing.T) {
			sess := newScriptedSession(t, replyingProvider(nil))
			for _, text := range []string{"one", "two", "three"} {
				if err := sess.Send(context.Background(), text); err != nil {
					t.Fatal(err)
				}
			}
			res, err := sess.Compact(context.Background(), CompactOptions{
				KeepRecent: intPtr(2),
				Summarizer: func(context.Context, []types.Message, string) (string, error) {
					_, err := enqueue(sess, "while compacting")
					return "summary", err
				},
			})
			if err != nil || !res.Compacted {
				t.Fatalf("compaction failed: %+v, %v", res, err)
			}
			settle(t, sess)
			hist := sess.History()
			n := len(hist)
			if n < 2 || hist[n-2].Content[0].Text != "while compacting" || hist[n-1].Role != "assistant" {
				t.Fatalf("expected the queued input to be answered, got %+v", hist)
			}
		})
	}
}

func TestInputQueuedDuringAFailedCompactionStaysQueued(t *testing.T) {
	sess := newScriptedSession(t, replyingProvider(nil))
	for _, text := range []string{"one", "two", "three"} {
		if err := sess.Send(context.Background(), text); err != nil {
			t.Fatal(err)
		}
	}
	_, err := sess.Compact(context.Background(), CompactOptions{
		KeepRecent: intPtr(2),
		Summarizer: func(context.Context, []types.Message, string) (string, error) {
			if _, err := sess.FollowUp("while compacting"); err != nil {
				return "", err
			}
			return "", errors.New("summary failed")
		},
	})
	if err == nil {
		t.Fatal("expected the compaction to fail")
	}
	if q := sess.Queues(); sess.Status() != "idle" || len(q.FollowUp) != 1 {
		t.Fatalf("a failed compaction should leave the input queued on an idle session: %s %+v", sess.Status(), q)
	}
}
