package core

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// lookupHook runs a function once, in the middle of the next provider lookup, where the session
// holds no lock.
type lookupHook struct {
	types.ProviderLookup
	next atomic.Pointer[func()]
}

func (h *lookupHook) Get(id string) (types.Provider, error) {
	prov, err := h.ProviderLookup.Get(id)
	if fn := h.next.Swap(nil); fn != nil {
		(*fn)()
	}
	return prov, err
}

func (h *lookupHook) during(fn func()) { h.next.Store(&fn) }

// heldSession is a session on "a" (a second provider "b" is registered) whose turns stay in the
// model call until release is called.
func heldSession(t *testing.T) (sess *Session, reg *lookupHook, startTurn, release func()) {
	t.Helper()
	asked, gate := make(chan struct{}, 8), make(chan struct{})
	registry := provider.NewRegistry()
	for _, id := range []string{"a", "b"} {
		p := replyingProvider(func(func(types.StreamEvent)) {
			asked <- struct{}{}
			<-gate
		})
		p.id, p.defaultModel = id, id+"-model"
		registry.Register(id, func() types.Provider { return p })
	}
	reg = &lookupHook{ProviderLookup: registry}
	sess, err := NewSession(SessionOptions{Providers: reg, Provider: "a"})
	if err != nil {
		t.Fatal(err)
	}
	turn := make(chan error, 1)
	started := false
	startTurn = func() {
		started = true
		go func() { turn <- sess.Send(context.Background(), "go") }()
		<-asked
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(gate)
			if started {
				if err := <-turn; err != nil {
					t.Error(err)
				}
			}
		})
	}
	t.Cleanup(func() {
		release()
		_ = sess.Dispose(context.Background())
	})
	return sess, reg, startTurn, release
}

func TestSwitchProviderRefusesATurnThatStartedDuringTheLookup(t *testing.T) {
	sess, reg, startTurn, _ := heldSession(t)
	reg.during(startTurn)
	err := sess.SwitchProvider("b")
	if err == nil || err.Error() != "Cannot switch provider while a turn is running" {
		t.Errorf("SwitchProvider = %v", err)
	}
	if got := sess.ProviderID(); got != "a" {
		t.Errorf("the provider changed to %q under a running turn", got)
	}
}

func TestRefreshProviderRefusesATurnThatStartedDuringTheLookup(t *testing.T) {
	sess, reg, startTurn, _ := heldSession(t)
	reg.during(startTurn)
	err := sess.RefreshProvider()
	if !errors.Is(err, ErrTurnRunning) || err.Error() != "Cannot refresh provider while a turn is running" {
		t.Errorf("RefreshProvider = %v", err)
	}
}

func TestSwitchProviderRefusesASessionDisposedDuringTheLookup(t *testing.T) {
	sess, reg, _, _ := heldSession(t)
	reg.during(func() { _ = sess.Dispose(context.Background()) })
	if err := sess.SwitchProvider("b"); err == nil || !strings.Contains(err.Error(), "disposed") {
		t.Errorf("SwitchProvider = %v", err)
	}
}

func TestRefreshProviderKeepsASwitchMadeDuringTheLookup(t *testing.T) {
	sess, reg, _, _ := heldSession(t)
	reg.during(func() {
		if err := sess.SwitchProvider("b", "chosen"); err != nil {
			t.Error(err)
		}
	})
	if err := sess.RefreshProvider(); err != nil {
		t.Fatal(err)
	}
	if got := sess.ProviderID() + "/" + sess.Model(); got != "b/chosen" {
		t.Errorf("after the refresh the session is on %s, want b/chosen", got)
	}
}

func TestSendAndDisposeDoNotRace(t *testing.T) {
	for round := range 5000 {
		var disposed, late atomic.Bool
		sess, err := NewSession(SessionOptions{
			Providers: makeTestRegistry(replyingProvider(func(func(types.StreamEvent)) {
				late.Store(disposed.Load())
			})),
			Provider: "scripted",
		})
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			<-start
			_ = sess.Send(context.Background(), "go")
		}()
		close(start)
		for range round % 7 {
			runtime.Gosched()
		}
		_ = sess.Dispose(context.Background())
		disposed.Store(true)
		<-sent
		if late.Load() {
			t.Fatalf("round %d: a turn reached the model after Dispose had returned", round)
		}
	}
}

func TestRetryAndClearDoNotRace(t *testing.T) {
	for round := range 5000 {
		var empty atomic.Bool
		prov := &funcProvider{
			id:           "scripted",
			defaultModel: "m1",
			run: func(_ context.Context, req types.TurnRequest, _ func(types.StreamEvent)) (types.TurnResult, error) {
				if len(req.Messages) == 0 {
					empty.Store(true)
				}
				return types.TurnResult{}, errors.New("the model is down")
			},
		}
		sess, err := NewSession(SessionOptions{
			Providers: makeTestRegistry(prov),
			Provider:  "scripted",
			History:   []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		retried := make(chan struct{})
		go func() {
			defer close(retried)
			<-start
			_ = sess.Retry(context.Background())
		}()
		close(start)
		for range round % 7 {
			runtime.Gosched()
		}
		_ = sess.Clear() // refused if the retry got there first
		<-retried
		_ = sess.Dispose(context.Background())
		if empty.Load() {
			t.Fatalf("round %d: a retry ran on a conversation that Clear had emptied", round)
		}
	}
}

// rewrites are the two calls that change the history outside a turn.
var rewrites = map[string]struct {
	kind types.HistoryEventType
	run  func(*Session) error
}{
	"clear":  {types.HistoryEventClear, (*Session).Clear},
	"branch": {types.HistoryEventBranch, func(s *Session) error { return s.Branch(nil) }},
}

// historyOrder rewrites the history of a session and, while the first history listener is still
// being told, calls during. It returns the events in the order a recorder would write them.
func historyOrder(t *testing.T, name string, during func(sess *Session) (wait <-chan struct{})) []types.HistoryEventType {
	t.Helper()
	rewrite := rewrites[name]
	sess := newScriptedSession(t, replyingProvider(nil))
	if err := sess.Send(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []types.HistoryEventType
	var wait <-chan struct{}
	sess.OnHistoryEvent(func(ev types.HistoryEvent) {
		if ev.Type == rewrite.kind {
			wait = during(sess)
			select {
			case <-wait:
			case <-time.After(100 * time.Millisecond):
			}
		}
		mu.Lock()
		defer mu.Unlock()
		order = append(order, ev.Type)
	})
	if err := rewrite.run(sess); err != nil {
		t.Fatal(err)
	}
	<-wait
	settle(t, sess)
	var users []string
	for _, ev := range sess.Snapshot().Log {
		if ev.Type == EventUser {
			users = append(users, ev.Text)
		}
	}
	if !slices.Equal(users, []string{"next"}) {
		t.Errorf("%s: the log has the user messages %q, want only the one sent during it", name, users)
	}
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(order)
}

func TestATurnSentDuringAHistoryRewriteIsRecordedAfterIt(t *testing.T) {
	for name, rewrite := range rewrites {
		order := historyOrder(t, name, func(sess *Session) <-chan struct{} {
			done := make(chan struct{})
			go func() {
				defer close(done)
				if err := sess.Send(context.Background(), "next"); err != nil {
					t.Error(err)
				}
			}()
			return done
		})
		want := []types.HistoryEventType{rewrite.kind, types.HistoryEventMessage, types.HistoryEventMessage}
		if !slices.Equal(order, want) {
			t.Errorf("%s: history events in the order %v, want %v", name, order, want)
		}
	}
}

func TestInputQueuedDuringAHistoryRewriteRunsAfterIt(t *testing.T) {
	for name, rewrite := range rewrites {
		order := historyOrder(t, name, func(sess *Session) <-chan struct{} {
			// Queuing never waits, so a history listener may do it.
			if _, err := sess.FollowUp("next"); err != nil {
				t.Error(err)
			}
			done := make(chan struct{})
			close(done)
			// Give a turn that was wrongly started time to commit its message.
			time.Sleep(50 * time.Millisecond)
			return done
		})
		want := []types.HistoryEventType{rewrite.kind, types.HistoryEventMessage, types.HistoryEventMessage}
		if !slices.Equal(order, want) {
			t.Errorf("%s: history events in the order %v, want %v", name, order, want)
		}
	}
}

func TestWaitForIdleIncludesAHistoryRewrite(t *testing.T) {
	sess := newScriptedSession(t, replyingProvider(nil))
	if err := sess.Send(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	telling, release := make(chan struct{}), make(chan struct{})
	sess.OnHistoryEvent(func(types.HistoryEvent) {
		close(telling)
		<-release
	})
	cleared := make(chan error, 1)
	go func() { cleared <- sess.Clear() }()
	<-telling
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := sess.WaitForIdle(ctx); err == nil {
		t.Error("WaitForIdle returned while a history listener was still being told of a clear")
	}
	close(release)
	if err := <-cleared; err != nil {
		t.Fatal(err)
	}
	if err := sess.WaitForIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateRacingTheEndOfAToolIsRedactedAndPrecedesTheResult(t *testing.T) {
	const secret = "super-secret-token-value"
	// Long enough that a tool returning without waiting for its reader usually catches an update midway.
	chunk := strings.Repeat("x", 64<<10) + secret

	for round := range 30 {
		var stop atomic.Bool
		var updates sync.WaitGroup
		tool := &Tool{
			Name:        "streamer",
			Description: "streams from a goroutine it does not wait for",
			Risk:        RiskRead,
			SecretScope: "svc:demo",
			InputSchema: map[string]any{"type": "object"},
			Run: func(ctx context.Context, _ map[string]any, tctx ToolContext) (types.ToolOutput, error) {
				if _, err := tctx.Secrets.Require(ctx, "api_key"); err != nil {
					return types.ToolOutput{}, err
				}
				started := make(chan struct{})
				updates.Add(1)
				go func() {
					defer updates.Done()
					for i := 0; !stop.Load(); i++ {
						tctx.OnUpdate(types.ToolUpdate{Text: strPtr(chunk)})
						if i == 0 {
							close(started)
						}
					}
				}()
				<-started
				return types.ToolOutput{Text: "done"}, nil
			},
		}
		sess, err := NewSession(SessionOptions{
			Providers: makeTestRegistry(provider.NewScriptedProvider([]provider.ScriptStep{
				{ToolCalls: []provider.ScriptedToolCall{{ID: "c1", Name: "streamer", Input: json.RawMessage(`{}`)}}},
				{Text: "finished"},
			})),
			Provider: "scripted",
			Tools:    []*Tool{tool},
			Secrets: CreateMemorySecretResolver(map[string]map[string]string{
				"svc:demo": {"api_key": secret},
			}),
		})
		if err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var resultSeq, lastUpdate int64
		var leaked bool
		sess.On(func(ev LoggedEvent) {
			mu.Lock()
			defer mu.Unlock()
			switch ev.Type {
			case EventToolUpdate:
				lastUpdate = max(lastUpdate, ev.Seq)
				leaked = leaked || strings.Contains(ev.Text, secret)
			case EventToolResult:
				resultSeq = ev.Seq
			}
		})

		err = sess.Send(context.Background(), "go")
		stop.Store(true)
		updates.Wait()
		delivered(sess)
		_ = sess.Dispose(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		failed := leaked || resultSeq == 0 || lastUpdate > resultSeq
		if failed {
			t.Errorf("round %d: secret leaked=%v, last tool_update seq %d, tool_result seq %d",
				round, leaked, lastUpdate, resultSeq)
		}
		mu.Unlock()
		if failed {
			return
		}
	}
}
