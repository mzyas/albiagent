package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

type spyManagerPlugin struct {
	id          string
	host        ManagerHost
	uninstalled bool
	mu          sync.Mutex
	events      []string
	onInstall   func(ctx context.Context, host ManagerHost) error
}

func (p *spyManagerPlugin) ID() string { return p.id }

func (p *spyManagerPlugin) Install(ctx context.Context, host ManagerHost) error {
	p.host = host
	p.record("manager:install")
	if p.onInstall != nil {
		return p.onInstall(ctx, host)
	}
	return nil
}

func (p *spyManagerPlugin) Uninstall(context.Context) error {
	p.uninstalled = true
	p.record("manager:uninstall")
	return nil
}

func (p *spyManagerPlugin) record(s string) {
	p.mu.Lock()
	p.events = append(p.events, s)
	p.mu.Unlock()
}

func (p *spyManagerPlugin) Events() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.events)
}

type spySessionPlugin struct {
	id        string
	hooks     core.SessionHooks
	onInstall func(ctx context.Context, host core.PluginHost) error
}

func (p *spySessionPlugin) ID() string { return p.id }
func (p *spySessionPlugin) Install(ctx context.Context, host core.PluginHost) error {
	host.AddHooks(p.hooks)
	if p.onInstall != nil {
		return p.onInstall(ctx, host)
	}
	return nil
}
func (p *spySessionPlugin) Uninstall(context.Context) error { return nil }

type fakeExternalHookAdapter struct {
	mu      sync.Mutex
	applied []string
}

func (a *fakeExternalHookAdapter) BuildPlugin(rule core.ExternalHookRule) (core.Plugin, error) {
	return &spySessionPlugin{
		id: "ext-hook:" + rule.ID,
		hooks: core.SessionHooks{
			BeforeTurn: func(_ context.Context, hctx core.BeforeTurnContext) (*core.BeforeTurnResult, error) {
				if rule.Event == core.HookEventBeforeTurn {
					a.mu.Lock()
					a.applied = append(a.applied, rule.ID+":"+hctx.Text)
					a.mu.Unlock()
				}
				return nil, nil
			},
		},
	}, nil
}

func (a *fakeExternalHookAdapter) Applied() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.applied)
}

func sseSnapshot(sse *testSSEStream) []map[string]any {
	sse.mu.Lock()
	defer sse.mu.Unlock()
	return slices.Clone(sse.events)
}

func waitSessionIdle(t *testing.T, sse *testSSEStream, startIdx int) {
	t.Helper()
	sse.WaitFor(t, "session idle", func(evs []map[string]any) bool {
		if len(evs) <= startIdx {
			return false
		}
		for _, ev := range evs[startIdx:] {
			if ev["type"] == "status" && ev["state"] == "idle" {
				return true
			}
		}
		return false
	})
}

func TestOrchestrationManagerPluginAndExternalHooksE2E(t *testing.T) {
	ctx := context.Background()
	storeDir := filepath.Join(t.TempDir(), "sessions")
	snapDir := filepath.Join(t.TempDir(), "snapshots")
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")

	if err := os.WriteFile(hooksFile, []byte(`{
  "version": 1,
  "hooks": [
    {"id": "audit-turn", "event": "before_turn", "command": ["echo", "audit"]}
  ]
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	extAdapter := &fakeExternalHookAdapter{}

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{Text: "First reply"},
		{Text: "Forked reply"},
	}, "scripted")

	spyMgr := &spyManagerPlugin{id: "orch.spy"}
	spyMgr.onInstall = func(_ context.Context, host ManagerHost) error {
		host.RegisterSessionPluginFactory(func(_ context.Context, info SessionBuildInfo) ([]core.Plugin, error) {
			spyMgr.record("factory:" + info.SessionID)
			var injectedFirst bool
			return []core.Plugin{
				&spySessionPlugin{
					id: "session.lifecycle.spy",
					onInstall: func(_ context.Context, sh core.PluginHost) error {
						sh.AddHooks(core.SessionHooks{
							BeforeTurn: func(_ context.Context, hctx core.BeforeTurnContext) (*core.BeforeTurnResult, error) {
								spyMgr.record("before_turn:" + hctx.SessionID)
								if !injectedFirst {
									injectedFirst = true
									return &core.BeforeTurnResult{ExtraInsert: "extra from plugin"}, nil
								}
								return nil, nil
							},
							AfterTurn: func(_ context.Context, hctx core.AfterTurnContext) error {
								spyMgr.record("after_turn:" + hctx.SessionID + ":" + hctx.Status)
								return nil
							},
							BeforeFork: func(_ context.Context, hctx core.BeforeForkContext) (*core.BeforeForkResult, error) {
								spyMgr.record("before_fork:" + hctx.SourceSessionID)
								return nil, nil
							},
							AfterFork: func(_ context.Context, hctx core.AfterForkContext) error {
								spyMgr.record("after_fork:" + hctx.SourceSessionID + "->" + hctx.ForkedSessionID)
								return nil
							},
							BeforeRollback: func(_ context.Context, hctx core.BeforeRollbackContext) (*core.BeforeRollbackResult, error) {
								spyMgr.record("before_rollback:" + string(hctx.Scope))
								return nil, nil
							},
							AfterRollback: func(_ context.Context, hctx core.AfterRollbackContext) error {
								spyMgr.record("after_rollback:" + string(hctx.Scope))
								return nil
							},
						})
						return nil
					},
				},
			}, nil
		})
		host.RegisterCommand("custom_fork", func(c context.Context, cctx CommandContext) (map[string]any, error) {
			fr, ferr := cctx.Session.Orchestrator().ForkSession(c, core.ForkRequest{
				SourceSessionID: cctx.SessionID,
			})
			if ferr != nil {
				return nil, ferr
			}
			return map[string]any{"forkedId": fr.SessionID, "sourceId": fr.ForkedFrom.SessionID}, nil
		})
		return nil
	}

	ss := store.NewSessionStore(storeDir)
	mgr := NewSessionManager(ManagerOptions{
		Registry:            makeServerScriptedRegistry(sp),
		Store:               ss,
		Provider:            "scripted",
		SnapshotsDir:        snapDir,
		HooksConfigFile:     hooksFile,
		ExternalHookAdapter: extAdapter,
		Plugins:             []ManagerPlugin{spyMgr},
	})
	cleanup := true
	defer func() {
		if cleanup {
			_ = mgr.Dispose(ctx)
		}
	}()

	srv, err := StartPanelServer(mgr, PanelServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(ctx) }()
	base := "http://" + srv.Addr

	// Create session and verify both factory plugin + external hook plugin installed.
	code, _, body := httpJSON(t, base, http.MethodPost, "/sessions", srv.Token, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("POST /sessions = %d %s", code, body)
	}
	var cResp struct {
		Session SessionSummary `json:"session"`
	}
	if err := json.Unmarshal([]byte(body), &cResp); err != nil {
		t.Fatal(err)
	}
	sid := cResp.Session.ID

	sse := openTestSSE(t, base, srv.Token, sid)
	defer sse.Close()
	sse.WaitFor(t, "snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })

	baseIdx := len(sseSnapshot(sse))
	sendCode, _, sendBody := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "send",
		"text":    "hello world",
	})
	if sendCode != http.StatusAccepted {
		t.Fatalf("send = %d %s", sendCode, sendBody)
	}
	waitSessionIdle(t, sse, baseIdx)

	// Invoke plugin custom HTTP command (uses OrchestratorBridge.ForkSession).
	cmdCode, _, cmdBody := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "custom_fork",
	})
	if cmdCode != http.StatusAccepted {
		t.Fatalf("custom_fork = %d %s", cmdCode, cmdBody)
	}
	var customResp struct {
		ForkedID string `json:"forkedId"`
		SourceID string `json:"sourceId"`
	}
	if err := json.Unmarshal([]byte(cmdBody), &customResp); err != nil {
		t.Fatal(err)
	}
	if customResp.ForkedID == "" || customResp.SourceID != sid {
		t.Fatalf("unexpected custom_fork payload: %+v", customResp)
	}

	// Rollback conversation-only on parent to exercise BeforeRollback / AfterRollback hooks.
	rbCode, _, rbBody := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/rollback", srv.Token, map[string]any{
		"scope": "conversation",
	})
	if rbCode != http.StatusOK {
		t.Fatalf("rollback = %d %s", rbCode, rbBody)
	}

	// Verify external hook fired & manager plugin captured lifecycle hooks.
	if applied := extAdapter.Applied(); len(applied) == 0 || !strings.Contains(applied[0], "audit-turn:hello world") {
		t.Fatalf("expected external hook execution, got %v", applied)
	}
	evs := spyMgr.Events()
	for _, want := range []string{
		"manager:install",
		"factory:" + sid,
		"before_turn:" + sid,
		"after_turn:" + sid + ":completed",
		"before_fork:" + sid,
		"after_fork:" + sid + "->" + customResp.ForkedID,
		"before_rollback:conversation",
		"after_rollback:conversation",
	} {
		if !slices.Contains(evs, want) {
			t.Fatalf("missing orchestration event %q in %v", want, evs)
		}
	}

	// Unknown command still returns 400.
	unkCode, _, _ := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "does_not_exist",
	})
	if unkCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown command, got %d", unkCode)
	}

	cleanup = false
	_ = mgr.Dispose(ctx)
	if !spyMgr.uninstalled {
		t.Fatal("expected ManagerPlugin.Uninstall to run during Dispose")
	}
}

func TestMidTurnInsertNonPreemptiveHTTPE2E(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	storeDir := filepath.Join(t.TempDir(), "sessions")

	firstToolStarted := make(chan struct{})
	releaseFirstTool := make(chan struct{})

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{
			ToolCalls: []provider.ScriptedToolCall{
				{ID: "tc1", Name: "write_file", Input: map[string]any{"path": "batch1.txt", "contents": "one"}},
				{ID: "tc2", Name: "write_file", Input: map[string]any{"path": "batch2.txt", "contents": "two"}},
			},
		},
		{
			Text: "Both batches and insert acknowledged",
		},
	}, "scripted")

	blockerPlugin := &spyManagerPlugin{
		id: "test.tool.barrier",
		onInstall: func(_ context.Context, host ManagerHost) error {
			host.RegisterSessionPluginFactory(func(context.Context, SessionBuildInfo) ([]core.Plugin, error) {
				var once sync.Once
				return []core.Plugin{
					&spySessionPlugin{
						id: "barrier.session",
						hooks: core.SessionHooks{
							BeforeToolCall: func(c context.Context, hctx core.BeforeToolCallContext) (*core.BeforeToolCallResult, error) {
								if hctx.Name == "write_file" && hctx.Input["path"] == "batch1.txt" {
									once.Do(func() { close(firstToolStarted) })
									select {
									case <-releaseFirstTool:
									case <-c.Done():
										return nil, c.Err()
									}
								}
								return nil, nil
							},
						},
					},
				}, nil
			})
			return nil
		},
	}

	mgr := NewSessionManager(ManagerOptions{
		Registry:             makeServerScriptedRegistry(sp),
		AutoApprove:          []core.Risk{core.RiskRead, core.RiskWrite},
		Store:                store.NewSessionStore(storeDir),
		Provider:             "scripted",
		DefaultFolders:       []string{wsDir},
		DefaultWorkspaceMode: types.WorkspaceModeGeneral,
		Plugins:              []ManagerPlugin{blockerPlugin},
	})
	defer func() { _ = mgr.Dispose(ctx) }()

	srv, err := StartPanelServer(mgr, PanelServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(ctx) }()
	base := "http://" + srv.Addr

	ms, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sse := openTestSSE(t, base, srv.Token, ms.ID)
	defer sse.Close()
	sse.WaitFor(t, "snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })

	baseIdx := len(sseSnapshot(sse))
	httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": ms.ID,
		"type":    "send",
		"text":    "run both writes",
	})

	<-firstToolStarted
	insCode, _, insBody := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": ms.ID,
		"type":    "insert",
		"text":    "keep going, also note X",
	})
	if insCode != http.StatusAccepted {
		t.Fatalf("insert command failed: %d %s", insCode, insBody)
	}
	sse.WaitFor(t, "queue_changed insert", func(evs []map[string]any) bool {
		for _, ev := range evs[baseIdx:] {
			if ev["type"] == "queue_changed" {
				if arr, ok := ev["insert"].([]any); ok && len(arr) == 1 {
					return true
				}
			}
		}
		return false
	})

	close(releaseFirstTool)
	waitSessionIdle(t, sse, baseIdx)

	// Verify BOTH tool batches executed (insert is non-preemptive!).
	b1, err1 := os.ReadFile(filepath.Join(wsDir, "batch1.txt"))
	b2, err2 := os.ReadFile(filepath.Join(wsDir, "batch2.txt"))
	if err1 != nil || err2 != nil || string(b1) != "one" || string(b2) != "two" {
		t.Fatalf("expected both batch1.txt and batch2.txt to be written; err1=%v err2=%v", err1, err2)
	}

	// Verify insert event has kind="insert" and step 2 LLM received the inserted message after tool results.
	sawInsertEvent := false
	for _, ev := range sseSnapshot(sse)[baseIdx:] {
		if ev["type"] == "user" && ev["text"] == "keep going, also note X" {
			if ev["kind"] != "insert" {
				t.Fatalf("expected user event kind=insert, got %v", ev)
			}
			sawInsertEvent = true
		}
	}
	if !sawInsertEvent {
		t.Fatal("missing EventUser for inserted message")
	}

	if len(sp.Requests) < 2 {
		t.Fatalf("expected at least 2 model requests, got %d", len(sp.Requests))
	}
	lastReqMsgs := sp.Requests[len(sp.Requests)-1].Messages
	foundInsertedInPrompt := false
	for _, m := range lastReqMsgs {
		for _, p := range m.Content {
			if p.Type == "text" && strings.Contains(p.Text, "keep going, also note X") {
				foundInsertedInPrompt = true
			}
		}
	}
	if !foundInsertedInPrompt {
		t.Fatalf("inserted message did not reach step 2 model request: %+v", lastReqMsgs)
	}
}

func TestForkLiveAndSavedSessionsHTTPE2E(t *testing.T) {
	ctx := context.Background()
	storeDir := filepath.Join(t.TempDir(), "sessions")

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{Text: "Turn 1 answer"},
		{Text: "Turn 2 answer"},
		{Text: "Forked branch answer"},
		{Text: "Parent branch answer"},
		{Text: "Cold-fork answer"},
	}, "scripted")

	ss := store.NewSessionStore(storeDir)
	mgr := NewSessionManager(ManagerOptions{
		Registry: makeServerScriptedRegistry(sp),
		Store:    ss,
		Provider: "scripted",
	})
	srv, err := StartPanelServer(mgr, PanelServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + srv.Addr

	parent, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sseParent := openTestSSE(t, base, srv.Token, parent.ID)
	sseParent.WaitFor(t, "snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })

	i1 := len(sseSnapshot(sseParent))
	httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": parent.ID, "type": "send", "text": "question 1"})
	waitSessionIdle(t, sseParent, i1)

	cpResp, err := mgr.Checkpoints(parent.ID)
	if err != nil || len(cpResp.Checkpoints) < 2 {
		t.Fatalf("expected >= 2 checkpoints after turn 1, got %+v err=%v", cpResp, err)
	}
	turn1AssistantID := cpResp.Checkpoints[1].ID

	i2 := len(sseSnapshot(sseParent))
	httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": parent.ID, "type": "send", "text": "question 2"})
	waitSessionIdle(t, sseParent, i2)

	// Fork parent back at turn 1 assistant checkpoint!
	fCode, _, fBody := httpJSON(t, base, http.MethodPost, "/sessions/"+parent.ID+"/fork", srv.Token, map[string]any{
		"targetNodeId": turn1AssistantID,
	})
	if fCode != http.StatusOK {
		t.Fatalf("fork failed: %d %s", fCode, fBody)
	}
	var fResp struct {
		Session    SessionSummary    `json:"session"`
		ForkedFrom *types.ForkOrigin `json:"forkedFrom"`
	}
	if err := json.Unmarshal([]byte(fBody), &fResp); err != nil {
		t.Fatal(err)
	}
	if fResp.Session.ID == "" || fResp.Session.ID == parent.ID {
		t.Fatalf("expected distinct fork session id, got %+v", fResp.Session)
	}
	if fResp.ForkedFrom == nil || fResp.ForkedFrom.SessionID != parent.ID || fResp.ForkedFrom.NodeID != turn1AssistantID {
		t.Fatalf("unexpected forkedFrom provenance: %+v", fResp.ForkedFrom)
	}
	if fResp.Session.MessageCount != 2 {
		t.Fatalf("expected fork to clone only turn 1 (2 messages), got %d", fResp.Session.MessageCount)
	}

	// Run independent turns on fork and parent concurrently / sequentially without cross-talk.
	sseFork := openTestSSE(t, base, srv.Token, fResp.Session.ID)
	sseFork.WaitFor(t, "fork snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })

	fIdx := len(sseSnapshot(sseFork))
	httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": fResp.Session.ID, "type": "send", "text": "fork path"})
	waitSessionIdle(t, sseFork, fIdx)

	pIdx := len(sseSnapshot(sseParent))
	httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": parent.ID, "type": "send", "text": "parent path"})
	waitSessionIdle(t, sseParent, pIdx)

	forkHist := mgr.Get(fResp.Session.ID).Session.History()
	parentHist := mgr.Get(parent.ID).Session.History()
	if len(forkHist) != 4 || len(parentHist) != 6 {
		t.Fatalf("unexpected independent histories: fork=%d parent=%d", len(forkHist), len(parentHist))
	}

	sseFork.Close()
	sseParent.Close()
	_ = srv.Close(ctx)
	_ = mgr.Dispose(ctx)

	// Reopen in a fresh SessionManager and test cold-forking the saved parent directly from disk!
	mgr2 := NewSessionManager(ManagerOptions{
		Registry: makeServerScriptedRegistry(sp),
		Store:    ss,
		Provider: "scripted",
	})
	defer func() { _ = mgr2.Dispose(ctx) }()
	srv2, err := StartPanelServer(mgr2, PanelServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv2.Close(ctx) }()
	base2 := "http://" + srv2.Addr

	// Parent is NOT live yet on mgr2. Fork it directly by ID!
	cfCode, _, cfBody := httpJSON(t, base2, http.MethodPost, "/sessions/"+parent.ID+"/fork", srv2.Token, map[string]any{})
	if cfCode != http.StatusOK {
		t.Fatalf("cold fork failed: %d %s", cfCode, cfBody)
	}
	var cfResp struct {
		Session SessionSummary `json:"session"`
	}
	if err := json.Unmarshal([]byte(cfBody), &cfResp); err != nil {
		t.Fatal(err)
	}
	if cfResp.Session.MessageCount != 6 || cfResp.Session.ForkedFrom == nil || cfResp.Session.ForkedFrom.SessionID != parent.ID {
		t.Fatalf("unexpected cold fork summary: %+v", cfResp.Session)
	}
}

func TestRollbackGitNonGitRunningGuardAndCleanupHTTPE2E(t *testing.T) {
	ctx := context.Background()

	t.Run("git workspace full rollback including run_command side effects", func(t *testing.T) {
		requireGit(t)
		repoDir := initTestRepo(t)
		beforeHead := strings.TrimSpace(runTestGit(t, repoDir, "rev-parse", "HEAD"))
		beforeIndex, err := os.ReadFile(filepath.Join(repoDir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}

		storeDir := filepath.Join(t.TempDir(), "sessions")
		snapDir := filepath.Join(t.TempDir(), "snapshots")
		sp := provider.NewScriptedProvider([]provider.ScriptStep{
			{
				ToolCalls: []provider.ScriptedToolCall{
					{ID: "t1w", Name: "write_file", Input: map[string]any{"path": "a.txt", "contents": "turn1 content\n"}},
					{ID: "t1x", Name: "run_command", Input: map[string]any{"command": "echo generated1 > side1.txt"}},
				},
			},
			{Text: "Turn 1 complete"},
			{
				ToolCalls: []provider.ScriptedToolCall{
					{ID: "t2w", Name: "write_file", Input: map[string]any{"path": "a.txt", "contents": "turn2 content\n"}},
					{ID: "t2x", Name: "run_command", Input: map[string]any{"command": "echo generated2 > side2.txt"}},
				},
			},
			{Text: "Turn 2 complete"},
		}, "scripted")

		mgr := NewSessionManager(ManagerOptions{
			Registry:             makeServerScriptedRegistry(sp),
			AutoApprove:          []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec},
			Store:                store.NewSessionStore(storeDir),
			Provider:             "scripted",
			DefaultFolders:       []string{repoDir},
			DefaultWorkspaceMode: types.WorkspaceModeCoding,
			SnapshotsDir:         snapDir,
		})
		defer func() { _ = mgr.Dispose(ctx) }()

		srv, err := StartPanelServer(mgr, PanelServerOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = srv.Close(ctx) }()
		base := "http://" + srv.Addr
		ms, err := mgr.Create(ctx, CreateSessionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sid := ms.ID

		sse := openTestSSE(t, base, srv.Token, sid)
		defer sse.Close()
		sse.WaitFor(t, "snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })

		i1 := len(sseSnapshot(sse))
		httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": sid, "type": "send", "text": "do turn 1"})
		waitSessionIdle(t, sse, i1)

		i2 := len(sseSnapshot(sse))
		httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": sid, "type": "send", "text": "do turn 2"})
		waitSessionIdle(t, sse, i2)

		// Verify turn 2 state on disk.
		gotA, _ := os.ReadFile(filepath.Join(repoDir, "a.txt"))
		if string(gotA) != "turn2 content\n" {
			t.Fatalf("expected turn2 content, got %q", string(gotA))
		}
		if _, err := os.Stat(filepath.Join(repoDir, "side2.txt")); err != nil {
			t.Fatalf("expected side2.txt to exist before rollback: %v", err)
		}

		// Inspect GET /checkpoints.
		cCode, _, cBody := httpJSON(t, base, http.MethodGet, "/checkpoints?session="+sid, srv.Token, nil)
		if cCode != http.StatusOK {
			t.Fatalf("GET /checkpoints = %d %s", cCode, cBody)
		}
		var cpResp CheckpointsResponse
		if err := json.Unmarshal([]byte(cBody), &cpResp); err != nil {
			t.Fatal(err)
		}
		var turn2UserID string
		for _, cp := range cpResp.Checkpoints {
			if cp.Role == "user" && cp.Kind != "insert" && cp.Preview == "do turn 2" {
				turn2UserID = cp.ID
			}
			if !cp.HasSnapshot || cp.SnapshotBackend != types.SnapshotBackendGit {
				t.Fatalf("expected git snapshot metadata on checkpoint %+v", cp)
			}
		}
		if turn2UserID == "" {
			t.Fatalf("could not find turn 2 user checkpoint in %+v", cpResp.Checkpoints)
		}

		// Preview rollback before turn 2 -> dry run must NOT mutate disk.
		pCode, _, pBody := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/rollback/preview", srv.Token, map[string]any{
			"targetId": turn2UserID,
			"mode":     "before",
			"scope":    "both",
		})
		if pCode != http.StatusOK {
			t.Fatalf("preview = %d %s", pCode, pBody)
		}
		var preview core.RollbackPreview
		if err := json.Unmarshal([]byte(pBody), &preview); err != nil {
			t.Fatal(err)
		}
		if !preview.WorkspaceAvailable || preview.DroppedMessages == 0 || len(preview.Files) < 2 {
			t.Fatalf("unexpected rollback preview: %+v", preview)
		}
		stillTurn2, _ := os.ReadFile(filepath.Join(repoDir, "a.txt"))
		if string(stillTurn2) != "turn2 content\n" {
			t.Fatalf("preview mutated disk: %q", string(stillTurn2))
		}

		// Apply rollback before turn 2 (restores turn 1 workspace state + deletes side2.txt).
		rCode, _, rBody := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/rollback", srv.Token, map[string]any{
			"targetId": turn2UserID,
			"mode":     "before",
			"scope":    "both",
		})
		if rCode != http.StatusOK {
			t.Fatalf("rollback = %d %s", rCode, rBody)
		}
		var rbRes core.RollbackResult
		if err := json.Unmarshal([]byte(rBody), &rbRes); err != nil {
			t.Fatal(err)
		}
		if rbRes.UndoSnapshotID == "" || len(rbRes.RestoredFiles) < 2 {
			t.Fatalf("unexpected rollback result: %+v", rbRes)
		}

		afterA, _ := os.ReadFile(filepath.Join(repoDir, "a.txt"))
		if string(afterA) != "turn1 content\n" {
			t.Fatalf("expected a.txt restored to turn1 content, got %q", string(afterA))
		}
		if _, err := os.Stat(filepath.Join(repoDir, "side1.txt")); err != nil {
			t.Fatalf("expected side1.txt preserved after rollback before turn 2: %v", err)
		}
		if _, err := os.Stat(filepath.Join(repoDir, "side2.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected side2.txt removed after rollback before turn 2, stat err=%v", err)
		}

		// Confirm user repo HEAD and .git/index are 100% untouched.
		afterHead := strings.TrimSpace(runTestGit(t, repoDir, "rev-parse", "HEAD"))
		afterIndex, _ := os.ReadFile(filepath.Join(repoDir, ".git", "index"))
		if afterHead != beforeHead || string(afterIndex) != string(beforeIndex) {
			t.Fatalf("git shadow rollback touched user repository git state")
		}

		// Verify DELETE /sessions/:id removes snapshot directory for that session.
		// Start another session first so panel manager remains valid, or just delete sid directly.
		sessSnapPath := filepath.Join(snapDir, sid)
		if _, err := os.Stat(sessSnapPath); err != nil {
			t.Fatalf("expected session snapshots dir before delete: %v", err)
		}
		dCode, _, dBody := httpJSON(t, base, http.MethodDelete, "/sessions/"+sid, srv.Token, nil)
		if dCode != http.StatusOK {
			t.Fatalf("DELETE /sessions/%s = %d %s", sid, dCode, dBody)
		}
		if _, err := os.Stat(sessSnapPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected session snapshots dir removed after delete, stat err=%v", err)
		}
	})

	t.Run("non-git file backup fallback, partial warning on run_command, and 409 conflict while running", func(t *testing.T) {
		wsDir := t.TempDir()
		storeDir := filepath.Join(t.TempDir(), "sessions")
		snapDir := filepath.Join(t.TempDir(), "snapshots")
		if err := os.WriteFile(filepath.Join(wsDir, "note.txt"), []byte("initial"), 0o644); err != nil {
			t.Fatal(err)
		}

		runningStarted := make(chan struct{})
		runningRelease := make(chan struct{})
		sp := provider.NewScriptedProvider([]provider.ScriptStep{
			{
				ToolCalls: []provider.ScriptedToolCall{
					{ID: "ng1", Name: "write_file", Input: map[string]any{"path": "note.txt", "contents": "changed"}},
					{ID: "ng2", Name: "run_command", Input: map[string]any{"command": "echo hi"}},
				},
			},
			{Text: "Done turn"},
			{
				Text: "Slow turn done",
				DelayFn: func(c context.Context) error {
					close(runningStarted)
					select {
					case <-runningRelease:
						return nil
					case <-c.Done():
						return c.Err()
					}
				},
			},
		}, "scripted")

		mgr := NewSessionManager(ManagerOptions{
			Registry:             makeServerScriptedRegistry(sp),
			AutoApprove:          []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec},
			Store:                store.NewSessionStore(storeDir),
			Provider:             "scripted",
			DefaultFolders:       []string{wsDir},
			DefaultWorkspaceMode: types.WorkspaceModeCoding,
			SnapshotsDir:         snapDir,
		})
		defer func() { _ = mgr.Dispose(ctx) }()
		srv, err := StartPanelServer(mgr, PanelServerOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = srv.Close(ctx) }()
		base := "http://" + srv.Addr
		ms, err := mgr.Create(ctx, CreateSessionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sid := ms.ID

		sse := openTestSSE(t, base, srv.Token, sid)
		defer sse.Close()
		sse.WaitFor(t, "snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })

		i1 := len(sseSnapshot(sse))
		httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": sid, "type": "send", "text": "edit and run"})
		waitSessionIdle(t, sse, i1)

		// While turn 2 is running, rollback must return 409 Conflict.
		i2 := len(sseSnapshot(sse))
		httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{"session": sid, "type": "send", "text": "slow turn"})
		<-runningStarted
		confCode, _, confBody := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/rollback", srv.Token, map[string]any{
			"scope": "both",
		})
		if confCode != http.StatusConflict {
			t.Fatalf("expected 409 Conflict while running, got %d %s", confCode, confBody)
		}
		close(runningRelease)
		waitSessionIdle(t, sse, i2)

		cCode, _, cBody := httpJSON(t, base, http.MethodGet, "/checkpoints?session="+sid, srv.Token, nil)
		if cCode != http.StatusOK {
			t.Fatalf("GET /checkpoints = %d %s", cCode, cBody)
		}
		var cpResp CheckpointsResponse
		if err := json.Unmarshal([]byte(cBody), &cpResp); err != nil {
			t.Fatal(err)
		}
		firstUser := cpResp.Checkpoints[0]
		if !firstUser.HasSnapshot || firstUser.SnapshotBackend != types.SnapshotBackendFile {
			t.Fatalf("expected file backup backend metadata, got %+v", firstUser)
		}

		// Preview rollback to root -> must flag Partial warning from run_command in non-git dir.
		pCode, _, pBody := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/rollback/preview", srv.Token, map[string]any{
			"targetId": firstUser.ID,
			"mode":     "before",
			"scope":    "both",
		})
		if pCode != http.StatusOK {
			t.Fatalf("preview = %d %s", pCode, pBody)
		}
		var preview core.RollbackPreview
		if err := json.Unmarshal([]byte(pBody), &preview); err != nil {
			t.Fatal(err)
		}
		if !preview.Partial || len(preview.Warnings) == 0 {
			t.Fatalf("expected partial warning for non-git run_command, got %+v", preview)
		}

		// Rollback restores note.txt back to "initial".
		rCode, _, rBody := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/rollback", srv.Token, map[string]any{
			"targetId": firstUser.ID,
			"mode":     "before",
			"scope":    "both",
		})
		if rCode != http.StatusOK {
			t.Fatalf("rollback = %d %s", rCode, rBody)
		}
		restored, _ := os.ReadFile(filepath.Join(wsDir, "note.txt"))
		if string(restored) != "initial" {
			t.Fatalf("expected note.txt restored to initial, got %q", string(restored))
		}
	})
}
