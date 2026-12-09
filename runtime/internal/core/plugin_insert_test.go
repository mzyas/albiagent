package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

type testFuncPlugin struct {
	id          string
	onInstall   func(ctx context.Context, host PluginHost) error
	onUninstall func(ctx context.Context) error
}

func (p *testFuncPlugin) ID() string { return p.id }
func (p *testFuncPlugin) Install(ctx context.Context, host PluginHost) error {
	if p.onInstall != nil {
		return p.onInstall(ctx, host)
	}
	return nil
}
func (p *testFuncPlugin) Uninstall(ctx context.Context) error {
	if p.onUninstall != nil {
		return p.onUninstall(ctx)
	}
	return nil
}

func TestPluginLifecycleRollbackAndPolicyComposition(t *testing.T) {
	ctx := context.Background()
	var ranDangerous bool
	baseDenyPolicy := ApprovalPolicyFunc(func(_ context.Context, req PolicyRequest) (PolicyDecision, error) {
		if req.Tool == "danger_tool" {
			return PolicyDecision{Action: PolicyDeny, Reason: "blocked by host"}, nil
		}
		return PolicyDecision{Action: PolicyAllow}, nil
	})
	dangerTool := &Tool{
		Name:        "danger_tool",
		Description: "must stay denied",
		Risk:        RiskExec,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			ranDangerous = true
			return types.ToolOutput{Text: "bad"}, nil
		},
	}
	readTool := &Tool{
		Name:        "safe_read",
		Description: "readable until plugin denies",
		Risk:        RiskRead,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{Text: "ok"}, nil
		},
	}

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{
			{ID: "d1", Name: "danger_tool", Input: map[string]any{}},
			{ID: "r1", Name: "safe_read", Input: map[string]any{}},
		}},
		{Text: "turn finished"},
	})
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{dangerTool, readTool},
		Policy:    baseDenyPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Failing Install must roll back mounted packs and policies.
	failingPlugin := &testFuncPlugin{
		id: "broken-plugin",
		onInstall: func(_ context.Context, host PluginHost) error {
			if err := host.MountPack(&CapabilityPack{
				ID: "temp-pack",
				Tools: []*Tool{{Name: "leaked_tool", Risk: RiskRead, Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
					return types.ToolOutput{}, nil
				}}},
			}); err != nil {
				return err
			}
			host.AddHooks(SessionHooks{BeforeTurn: func(context.Context, BeforeTurnContext) (*BeforeTurnResult, error) {
				return &BeforeTurnResult{Block: true, Reason: "should rollback"}, nil
			}})
			return errors.New("boom during install")
		},
	}
	if err := sess.UsePlugin(ctx, failingPlugin); err == nil {
		t.Fatal("expected UsePlugin failure")
	}
	if len(sess.Plugins()) != 0 {
		t.Fatalf("expected failed plugin cleaned from registry, got %+v", sess.Plugins())
	}
	for _, tl := range sess.Tools() {
		if tl.Name == "leaked_tool" {
			t.Fatal("failed plugin leaked tool into registry")
		}
	}

	var mu sync.Mutex
	var uninstallOrder []string
	var sawBeforeTurn, sawAfterTurn bool

	// Permissive policy from plugin must NEVER override host's PolicyDeny,
	// while a tightening policy can deny safe_read.
	p1 := &testFuncPlugin{
		id: "p1",
		onInstall: func(_ context.Context, host PluginHost) error {
			host.AddPolicy(ApprovalPolicyFunc(func(_ context.Context, req PolicyRequest) (PolicyDecision, error) {
				if req.Tool == "safe_read" {
					return PolicyDecision{Action: PolicyDeny, Reason: "blocked by plugin p1"}, nil
				}
				return PolicyDecision{Action: PolicyAllow}, nil
			}))
			host.AddHooks(SessionHooks{
				BeforeTurn: func(_ context.Context, hctx BeforeTurnContext) (*BeforeTurnResult, error) {
					mu.Lock()
					sawBeforeTurn = hctx.UserNodeID != "" && hctx.SessionID == sess.SessionID()
					mu.Unlock()
					return nil, nil
				},
				AfterTurn: func(_ context.Context, hctx AfterTurnContext) error {
					mu.Lock()
					sawAfterTurn = hctx.HeadNodeID != "" && hctx.Status == "completed"
					mu.Unlock()
					return nil
				},
			})
			return nil
		},
		onUninstall: func(context.Context) error {
			mu.Lock()
			uninstallOrder = append(uninstallOrder, "p1")
			mu.Unlock()
			return nil
		},
	}
	p2 := &testFuncPlugin{
		id: "p2",
		onUninstall: func(context.Context) error {
			mu.Lock()
			uninstallOrder = append(uninstallOrder, "p2")
			mu.Unlock()
			return nil
		},
	}
	if err := sess.UsePlugin(ctx, p1); err != nil {
		t.Fatal(err)
	}
	if err := sess.UsePlugin(ctx, p2); err != nil {
		t.Fatal(err)
	}
	if len(sess.Plugins()) != 2 {
		t.Fatalf("expected 2 plugins, got %+v", sess.Plugins())
	}

	if err := sess.Send(ctx, "test tools"); err != nil {
		t.Fatal(err)
	}
	if ranDangerous {
		t.Fatal("plugin Allow policy must not bypass host Deny policy")
	}
	lastReq := sp.Requests[1]
	lastToolResults := lastReq.Messages[len(lastReq.Messages)-1]
	rawResults, _ := json.Marshal(lastToolResults)
	if !slices.Contains([]string{string(rawResults)}, string(rawResults)) ||
		!containsAll(string(rawResults), "blocked by host", "blocked by plugin p1") {
		t.Fatalf("expected both host and plugin deny reasons in tool results, got %s", rawResults)
	}
	mu.Lock()
	if !sawBeforeTurn || !sawAfterTurn {
		t.Fatalf("expected BeforeTurn (%v) and AfterTurn (%v) to run", sawBeforeTurn, sawAfterTurn)
	}
	mu.Unlock()

	if err := sess.Dispose(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(uninstallOrder, []string{"p2", "p1"}) {
		t.Fatalf("expected reverse uninstall order [p2 p1], got %v", uninstallOrder)
	}
}

func TestExternalHooksConfigValidation(t *testing.T) {
	dir := t.TempDir()
	missing, err := LoadExternalHooksConfig(filepath.Join(dir, "missing.json"))
	if err != nil || missing.Version != 1 || len(missing.Hooks) != 0 {
		t.Fatalf("expected empty v1 config for missing file, got (%+v, %v)", missing, err)
	}

	validJSON := `{
		"version": 1,
		"hooks": [
			{"id": "audit", "event": "before_turn", "command": ["echo", "ok"], "timeoutMs": 500}
		]
	}`
	validFile := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(validFile, []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadExternalHooksConfig(validFile)
	if err != nil || len(cfg.Hooks) != 1 || !cfg.Hooks[0].IsEnabled() {
		t.Fatalf("expected valid hooks config, got (%+v, %v)", cfg, err)
	}

	for name, bad := range map[string]string{
		"wrong version":    `{"version":2,"hooks":[]}`,
		"unknown event":    `{"version":1,"hooks":[{"id":"a","event":"nope","command":["x"]}]}`,
		"empty command":    `{"version":1,"hooks":[{"id":"a","event":"before_turn","command":[]}]}`,
		"duplicate id":     `{"version":1,"hooks":[{"id":"a","event":"before_turn","command":["x"]},{"id":"a","event":"after_turn","command":["y"]}]}`,
		"negative timeout": `{"version":1,"hooks":[{"id":"a","event":"before_turn","command":["x"],"timeoutMs":-1}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseExternalHooksConfig([]byte(bad)); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
}

func TestInsertQueueNonPreemptiveAndIdleDrain(t *testing.T) {
	ctx := context.Background()
	var ranBatch1, ranBatch2 bool
	var sess *Session

	tool1 := &Tool{
		Name:        "step_one",
		Description: "first sequential tool",
		Risk:        RiskRead,
		Concurrency: ConcurrencySequential,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			ranBatch1 = true
			// Queue mid-turn insert while tool batches are running: must NOT skip step_two!
			if _, err := sess.Insert("Keep backwards compatibility.", InsertOptions{Source: "test"}); err != nil {
				return types.ToolOutput{}, err
			}
			return types.ToolOutput{Text: "batch1 done"}, nil
		},
	}
	tool2 := &Tool{
		Name:        "step_two",
		Description: "second sequential tool",
		Risk:        RiskRead,
		Concurrency: ConcurrencySequential,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			ranBatch2 = true
			return types.ToolOutput{Text: "batch2 done"}, nil
		},
	}

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{
			{ID: "c1", Name: "step_one", Input: map[string]any{}},
			{ID: "c2", Name: "step_two", Input: map[string]any{}},
		}},
		{Text: "Used batch1, batch2, and inserted note."},
		{Text: "Started directly from idle Insert."},
	})
	var err error
	sess, err = NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{tool1, tool2},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()

	var evMu sync.Mutex
	var sawInsertEvent bool
	off := sess.On(func(ev LoggedEvent) {
		if ev.Type == EventUser && ev.Kind == "insert" && ev.NodeID != "" && ev.Source == "test" {
			evMu.Lock()
			sawInsertEvent = true
			evMu.Unlock()
		}
	})
	defer off()

	if err := sess.Send(ctx, "run both tools"); err != nil {
		t.Fatal(err)
	}
	if !ranBatch1 || !ranBatch2 {
		t.Fatalf("Insert must be non-preemptive (ranBatch1=%v, ranBatch2=%v)", ranBatch1, ranBatch2)
	}
	req1 := sp.Requests[1]
	foundInsertMsg := false
	for _, m := range req1.Messages {
		if m.Role == "user" && m.Kind == "insert" && messagePreview(m) == "Keep backwards compatibility." {
			foundInsertMsg = true
		}
	}
	if !foundInsertMsg {
		t.Fatalf("expected step 2 model request to include inserted user message, got %+v", req1.Messages)
	}
	evMu.Lock()
	if !sawInsertEvent {
		t.Fatal("expected EventUser with kind=insert and nodeId")
	}
	evMu.Unlock()

	// Idle Insert starts a turn automatically and drains cleanly.
	if _, err := sess.Insert("idle follow-on"); err != nil {
		t.Fatal(err)
	}
	if err := sess.WaitForIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sp.Requests) != 3 {
		t.Fatalf("expected 3 total requests after idle Insert, got %d", len(sp.Requests))
	}
}

func TestExportForkPrefixAndBranchTips(t *testing.T) {
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{Text: "a1"},
		{Text: "a2"},
		{Text: "a3"},
	})
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()

	if err := sess.Send(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	cps1 := sess.Checkpoints()
	if len(cps1) != 2 {
		t.Fatalf("expected 2 checkpoints, got %d", len(cps1))
	}
	a1ID := cps1[1].ID

	if err := sess.Send(ctx, "u2"); err != nil {
		t.Fatal(err)
	}
	cps2 := sess.Checkpoints()
	a2ID := cps2[3].ID

	// Branch back to a1 and send u3 to create a two-tip tree.
	if err := sess.Branch(&a1ID); err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "u3"); err != nil {
		t.Fatal(err)
	}
	cps3 := sess.Checkpoints()
	tips := 0
	for _, c := range cps3 {
		if c.IsBranchTip {
			tips++
		}
	}
	if tips != 2 {
		t.Fatalf("expected 2 branch tips (a2 and a3), got %d in %+v", tips, cps3)
	}

	prefix, resolved, err := sess.ExportForkPrefix(&a2ID)
	if err != nil {
		t.Fatal(err)
	}
	if resolved == nil || *resolved != a2ID || len(prefix.Nodes) != 4 || prefix.Nodes[0].ParentID != nil {
		t.Fatalf("unexpected exported fork prefix: resolved=%v nodes=%+v", resolved, prefix.Nodes)
	}
}

func containsAll(haystack string, needles ...string) bool {
	for _, n := range needles {
		if !strings.Contains(haystack, n) {
			return false
		}
	}
	return true
}
