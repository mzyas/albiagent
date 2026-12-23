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
	"sync/atomic"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func strPtr(s string) *string { return &s }

func makeTestRegistry(p types.Provider) *provider.Registry {
	return provider.NewRegistry().Register(p.ID(), func() types.Provider { return p })
}

func TestSessionMultiStepToolLoopAndReplay(t *testing.T) {
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{
			Text:      "Checking...",
			ToolCalls: []provider.ScriptedToolCall{{Name: "echo", Input: map[string]any{"msg": "ping"}}},
		},
		{Text: "Done: pong"},
	})
	echoTool := &Tool{
		Name:        "echo",
		Description: "Echoes a message",
		Risk:        RiskRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"msg":   map[string]any{"type": "string"},
				"times": map[string]any{"type": "integer", "default": 1},
			},
			"required":             []string{"msg"},
			"additionalProperties": false,
		},
		Run: func(_ context.Context, input map[string]any, _ ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{Text: InputString(input, "msg") + "x" + string(rune('0'+InputInt(input, "times", 1)))}, nil
		},
	}

	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{echoTool},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	hist := sess.History()
	if len(hist) != 4 {
		t.Fatalf("expected 4 messages in history, got %d", len(hist))
	}
	if hist[2].Content[0].Content != "pingx1" {
		t.Fatalf("expected default applied and pingx1 returned, got %+v", hist[2].Content)
	}
	if sess.CanRetry() {
		t.Fatalf("expected CanRetry false after completed assistant turn")
	}

	// Restore into a new Session via History & verify unfinished tool call synthesis
	incompleteHist := append([]types.Message(nil), hist[:2]...) // ends with tool_call without tool_result
	restored, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(provider.NewScriptedProvider(nil)),
		Provider:  "scripted",
		Tools:     []*Tool{echoTool},
		History:   incompleteHist,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := restored.Snapshot()
	lastLog := snap.Log[len(snap.Log)-1]
	if lastLog.Type != EventToolResult || lastLog.Content != UnfinishedToolText || !lastLog.IsError {
		t.Fatalf("expected synthesized unfinished tool result, got %+v", lastLog)
	}
}

func TestParallelToolBatchingAndOrder(t *testing.T) {
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{
			ToolCalls: []provider.ScriptedToolCall{
				{ID: "c1", Name: "par", Input: map[string]any{"v": "first"}},
				{ID: "c2", Name: "par", Input: map[string]any{"v": "second"}},
				{ID: "c3", Name: "seq", Input: map[string]any{}},
			},
		},
		{Text: "all done"},
	})

	var active atomic.Int32
	bothStarted := make(chan struct{})
	var once sync.Once

	parTool := &Tool{
		Name:        "par",
		Description: "Parallel tool",
		Risk:        RiskRead,
		Concurrency: ConcurrencyParallel,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"v": map[string]any{"type": "string"}}},
		Run: func(ctx context.Context, input map[string]any, _ ToolContext) (types.ToolOutput, error) {
			n := active.Add(1)
			defer active.Add(-1)
			if n == 2 {
				once.Do(func() { close(bothStarted) })
			}
			select {
			case <-bothStarted:
			case <-time.After(2 * time.Second):
				return types.ToolOutput{}, errors.New("parallel tools did not execute concurrently")
			case <-ctx.Done():
				return types.ToolOutput{}, ctx.Err()
			}
			// Reverse sleep so c2 finishes before c1; output order must still match [c1, c2, c3]
			if InputString(input, "v") == "first" {
				time.Sleep(30 * time.Millisecond)
			}
			return types.ToolOutput{Text: InputString(input, "v")}, nil
		},
	}
	seqTool := &Tool{
		Name:        "seq",
		Description: "Sequential tool",
		Risk:        RiskRead,
		Concurrency: ConcurrencySequential,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			if active.Load() != 0 {
				return types.ToolOutput{}, errors.New("sequential tool ran while parallel batch still active")
			}
			return types.ToolOutput{Text: "third"}, nil
		},
	}

	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{parTool, seqTool},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	resParts := sess.History()[2].Content
	if len(resParts) != 3 || resParts[0].Content != "first" || resParts[1].Content != "second" || resParts[2].Content != "third" {
		t.Fatalf("unexpected batch result order: %+v", resParts)
	}
}

func TestDualLayerSteerFollowUpAndAbort(t *testing.T) {
	ctx := context.Background()
	startedTool := make(chan struct{})
	releaseTool := make(chan struct{})

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{
			ToolCalls: []provider.ScriptedToolCall{
				{ID: "c1", Name: "first", Input: map[string]any{}},
				{ID: "c2", Name: "second", Input: map[string]any{}},
			},
		},
		{Text: "steered reply"},
		{Text: "followup reply"},
	})

	firstTool := &Tool{
		Name:        "first",
		Description: "blocks until steered",
		Risk:        RiskRead,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			close(startedTool)
			<-releaseTool
			return types.ToolOutput{Text: "done1"}, nil
		},
	}
	secondRan := false
	secondTool := &Tool{
		Name:        "second",
		Description: "must be skipped by steer",
		Risk:        RiskRead,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			secondRan = true
			return types.ToolOutput{Text: "done2"}, nil
		},
	}

	sess, _ := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{firstTool, secondTool},
	})

	sendDone := make(chan error, 1)
	go func() {
		sendDone <- sess.Send(ctx, "start")
	}()

	<-startedTool
	if _, err := sess.FollowUp("later"); err != nil {
		t.Fatal(err)
	}
	qCancelled, err := sess.FollowUp("drop-me")
	if err != nil {
		t.Fatal(err)
	}
	if !sess.CancelQueued(qCancelled.ID) {
		t.Fatalf("expected CancelQueued true")
	}
	if _, err := sess.Steer("redirect now"); err != nil {
		t.Fatal(err)
	}
	close(releaseTool)

	if err := <-sendDone; err != nil {
		t.Fatal(err)
	}
	if secondRan {
		t.Fatalf("second tool should have been skipped due to steer")
	}
	hist := sess.History()
	// Check skipped result and steer message injected before followup
	var sawSkip, sawSteer, sawFollow bool
	for _, m := range hist {
		for _, p := range m.Content {
			if p.Type == "tool_result" && strings.Contains(p.Content, "steering") {
				sawSkip = true
			}
			if p.Type == "text" && p.Text == "redirect now" {
				sawSteer = true
			}
			if p.Type == "text" && p.Text == "later" {
				sawFollow = true
			}
			if p.Type == "text" && p.Text == "drop-me" {
				t.Fatalf("cancelled queued item ran")
			}
		}
	}
	if !sawSkip || !sawSteer || !sawFollow {
		t.Fatalf("missing expected steer/followup transitions: skip=%v steer=%v follow=%v", sawSkip, sawSteer, sawFollow)
	}
}

func TestSafetyPipelineHooksPolicyAndSecrets(t *testing.T) {
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{
			ToolCalls: []provider.ScriptedToolCall{
				{ID: "bad1", Name: "write_item", Input: json.RawMessage(`{"__invalid_json":"{bad"}`)},
				{ID: "blk1", Name: "write_item", Input: map[string]any{"x": "block"}},
				{ID: "rw1", Name: "write_item", Input: map[string]any{"x": "secret-trigger"}},
				{ID: "rw2", Name: "write_item", Input: map[string]any{"x": "second-ask"}},
				{ID: "den1", Name: "exec_item", Input: map[string]any{}},
			},
		},
		{Text: "finished"},
	})

	secrets := CreateMemorySecretResolver(map[string]map[string]string{
		"svc:demo": {"api_key": "super-secret-token-value"},
	})
	var updateMsgs []string

	writeTool := &Tool{
		Name:        "write_item",
		Description: "Writes",
		Risk:        RiskWrite,
		SecretScope: "svc:demo",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"x": map[string]any{"type": "string"},
			},
			"required": []string{"x"},
		},
		Run: func(_ context.Context, input map[string]any, tctx ToolContext) (types.ToolOutput, error) {
			sec, _ := tctx.Secrets.Require(ctx, "api_key")
			tctx.OnUpdate(types.ToolUpdate{Text: strPtr("live leak: " + sec)})
			return types.ToolOutput{Text: "ran " + InputString(input, "x") + " " + sec}, nil
		},
	}
	execTool := &Tool{
		Name:        "exec_item",
		Description: "Denied",
		Risk:        RiskExec,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			t.Fatal("denied tool must never run")
			return types.ToolOutput{}, nil
		},
	}

	policy := ComposePolicies(
		CreateCapabilityPolicy(CapabilityPolicyOptions{
			Allow: []ToolCapability{CapFSRead},
			Deny:  []ToolCapability{CapExec},
		}),
	)

	var approvalCount int
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{writeTool, execTool},
		Policy:    policy,
		Secrets:   secrets,
		Hooks: []SessionHooks{
			{
				BeforeToolCall: func(_ context.Context, h BeforeToolCallContext) (*BeforeToolCallResult, error) {
					if InputString(h.Input, "x") == "block" {
						return &BeforeToolCallResult{Block: true, Reason: "blocked by hook"}, nil
					}
					if InputString(h.Input, "x") == "secret-trigger" {
						return &BeforeToolCallResult{Input: map[string]any{"x": "rewritten"}}, nil
					}
					return nil, nil
				},
				AfterToolCall: func(_ context.Context, h AfterToolCallContext) (*AfterToolCallResult, error) {
					if strings.Contains(h.Output.Text, "super-secret-token-value") {
						t.Fatalf("secret was not redacted before AfterToolCall!")
					}
					return nil, nil
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	sess.On(func(ev LoggedEvent) {
		if ev.Type == EventToolUpdate {
			updateMsgs = append(updateMsgs, ev.Text)
		}
		if ev.Type == EventApprovalRequest {
			approvalCount++
			sess.Approve(ev.ID, ApprovalResponse{Allow: true, Remember: "session"})
		}
	})

	if err := sess.Send(ctx, "test pipeline"); err != nil {
		t.Fatal(err)
	}
	if approvalCount != 1 {
		t.Fatalf("expected 1 approval prompt (second remembered for session), got %d", approvalCount)
	}
	if len(updateMsgs) == 0 || strings.Contains(strings.Join(updateMsgs, " "), "super-secret-token-value") {
		t.Fatalf("expected redacted live tool updates, got %+v", updateMsgs)
	}

	results := sess.History()[2].Content
	if !strings.Contains(results[0].Content, "Invalid input") {
		t.Fatalf("expected schema validation failure, got %+v", results[0])
	}
	if results[1].Content != "blocked by hook" {
		t.Fatalf("expected beforeToolCall block, got %+v", results[1])
	}
	if !strings.Contains(results[2].Content, "ran rewritten ••••") {
		t.Fatalf("expected rewritten input & redacted secret, got %+v", results[2])
	}
	if !strings.Contains(results[4].Content, "Capability denied") {
		t.Fatalf("expected policy denial on exec_item, got %+v", results[4])
	}
}

func TestArtifactOffloadCompactionClearBranchAndRetry(t *testing.T) {
	ctx := context.Background()
	artDir := filepath.Join(t.TempDir(), "artifacts")
	artStore := store.NewFileArtifactStore(artDir)

	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{ID: "big1", Name: "big", Input: map[string]any{}}}},
		{Text: "saw artifact"},
		{Err: errors.New("transient failure")},
		{Text: "recovered on retry"},
		{Text: "summary from model"},
	})
	bigTool := &Tool{
		Name:        "big",
		Description: "big output",
		Risk:        RiskRead,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{Text: strings.Repeat("A", 500)}, nil
		},
	}

	sess, err := NewSession(SessionOptions{
		Providers:         makeTestRegistry(sp),
		Provider:          "scripted",
		Tools:             []*Tool{bigTool},
		Packs:             []*CapabilityPack{CreateArtifactPack(artStore)},
		Artifacts:         artStore,
		ArtifactThreshold: 120,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := sess.Send(ctx, "produce big"); err != nil {
		t.Fatal(err)
	}
	toolRes := sess.History()[2].Content[0]
	if len(toolRes.Parts) != 1 || toolRes.Parts[0].Type != "artifact_ref" {
		t.Fatalf("expected artifact_ref attached, got %+v", toolRes)
	}

	// Turn that fails -> CanRetry becomes true -> Retry succeeds without adding a user message
	if err := sess.Send(ctx, "retryable turn"); err != nil {
		t.Fatal(err)
	}
	if !sess.CanRetry() {
		t.Fatalf("expected CanRetry true after failed turn")
	}
	beforeRetryLen := len(sess.History())
	if err := sess.Retry(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sess.History()) != beforeRetryLen+1 {
		t.Fatalf("expected Retry to only append assistant response, before=%d after=%d", beforeRetryLen, len(sess.History()))
	}

	// Compact keeping 2 recent messages (must keep tool pair intact if cut hits boundary)
	keep2 := 2
	comp, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep2})
	if err != nil {
		t.Fatal(err)
	}
	if !comp.Compacted || comp.Summary != "summary from model" {
		t.Fatalf("unexpected compaction result: %+v", comp)
	}

	// Branch back to checkpoint before compaction, then Clear
	cps := sess.Checkpoints()
	var preCompactID string
	for _, cp := range cps {
		if cp.Kind == "message" && !cp.Active {
			preCompactID = cp.ID
			break
		}
	}
	if preCompactID == "" {
		t.Fatalf("expected inactive pre-compaction checkpoint")
	}
	if err := sess.Branch(&preCompactID); err != nil {
		t.Fatal(err)
	}
	if err := sess.Clear(); err != nil {
		t.Fatal(err)
	}
	if len(sess.History()) != 0 {
		t.Fatalf("expected empty history after Clear")
	}
}

func TestLoadInstructionsRejectsSymlinksAndDirs(t *testing.T) {
	dir := t.TempDir()
	if got := LoadInstructions(types.SingleRoot(dir)); len(got) != 0 {
		t.Fatalf("expected empty instructions when missing")
	}
	_ = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Follow rules."), 0o600)
	got := LoadInstructions(types.SingleRoot(dir))
	if len(got) != 1 || got[0].Path != "AGENTS.md" || got[0].Truncated {
		t.Fatalf("unexpected LoadInstructions result: %+v", got)
	}
	prompt := WithInstructions("SYS", got)
	if !slices.Contains([]string{prompt}, prompt) || !strings.Contains(prompt, "never override the user's requests") {
		t.Fatalf("unexpected WithInstructions output: %s", prompt)
	}
}

func TestToolRegistryAtomicConflictsAndDispose(t *testing.T) {
	p1 := &CapabilityPack{
		ID: "pack1",
		Tools: []*Tool{{Name: "t1", Description: "d", Risk: RiskRead, Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{}, nil
		}}},
	}
	p2 := &CapabilityPack{
		ID: "pack2",
		Tools: []*Tool{
			{Name: "t2", Description: "d", Risk: RiskRead, Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				return types.ToolOutput{}, nil
			}},
			{Name: "t1", Description: "dup", Risk: RiskRead, Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				return types.ToolOutput{}, nil
			}},
		},
	}
	reg, err := NewToolRegistry(nil, []*CapabilityPack{p1})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Mount(p2); err == nil {
		t.Fatalf("expected conflict error mounting p2")
	}
	if reg.Has("t2") {
		t.Fatalf("failed mount left partial tool t2 registered!")
	}

	unmounted := false
	p1.Dispose = func(context.Context) error { unmounted = true; return nil }
	sess, _ := NewSession(SessionOptions{
		Providers: makeTestRegistry(provider.NewScriptedProvider(nil)),
		Provider:  "scripted",
		Packs:     []*CapabilityPack{p1},
	})
	if err := sess.Dispose(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !unmounted {
		t.Fatalf("expected Dispose to unmount packs")
	}
	if err := sess.Send(context.Background(), "after dispose"); err == nil {
		t.Fatalf("expected disposed session to reject Send")
	}
}

func TestBaseSystemPromptAndConfigureWorkspaceLifecycle(t *testing.T) {
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{Text: "no ws reply"},
		{Text: "general ws reply"},
		{Text: "coding ws reply"},
	})
	reg := makeTestRegistry(sp)

	// Invalid WorkspaceMode combinations are rejected in NewSession.
	if _, err := NewSession(SessionOptions{
		Providers:     reg,
		Provider:      "scripted",
		Roots:         types.SingleRoot(t.TempDir()),
		WorkspaceMode: types.WorkspaceModeNone,
	}); err == nil {
		t.Fatalf("expected error for WorkspaceModeNone with non-empty Cwd")
	}
	if _, err := NewSession(SessionOptions{
		Providers:     reg,
		Provider:      "scripted",
		WorkspaceMode: types.WorkspaceModeGeneral,
	}); err == nil {
		t.Fatalf("expected error for WorkspaceModeGeneral without Cwd")
	}

	// Start in none mode.
	sess, err := NewSession(SessionOptions{
		Providers:     reg,
		Provider:      "scripted",
		WorkspaceMode: types.WorkspaceModeNone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sess.WorkspaceMode() != types.WorkspaceModeNone || sess.Cwd() != "" {
		t.Fatalf("unexpected initial state: mode=%q cwd=%q", sess.WorkspaceMode(), sess.Cwd())
	}

	var events []LoggedEvent
	sess.On(func(ev LoggedEvent) {
		events = append(events, ev)
	})

	if err := sess.Send(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	req0 := sp.Requests[0]
	if !strings.HasPrefix(req0.System, "You are Albiagent, a careful general-purpose agent") {
		t.Fatalf("expected unified general-purpose baseSystem, got %q", req0.System)
	}
	if !strings.Contains(req0.System, "No workspace folder is attached") {
		t.Fatalf("expected no-workspace guidance in none mode, got %q", req0.System)
	}

	// Attach workspace in general mode (with AGENTS.md + skills).
	wsDir := t.TempDir()
	skillDir := filepath.Join(wsDir, ".albiagent", "skills", "writer")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: writer\ndescription: Draft markdown.\n---\nBody"), 0o644); err != nil {
		t.Fatal(err)
	}
	skills := DiscoverSkills(DefaultWorkspaceSkillRoots(types.SingleRoot(wsDir), ""))
	wsPack := &CapabilityPack{
		ID:     "workspace",
		Prompt: "GENERAL_WORKSPACE_PROMPT",
		Tools: []*Tool{{
			Name:        "read_file",
			Description: "read",
			Risk:        RiskRead,
			Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				return types.ToolOutput{}, nil
			},
		}},
	}
	err = sess.ConfigureWorkspace(ctx, WorkspaceUpdate{
		Roots:         types.SingleRoot(wsDir),
		Mode:          types.WorkspaceModeGeneral,
		Packs:         []*CapabilityPack{wsPack},
		Instructions:  []InstructionFile{{Path: "AGENTS.md", Content: "Follow house style.", Bytes: 19}},
		Skills:        skills,
		ReplaceSkills: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Cwd() != wsDir || sess.WorkspaceMode() != types.WorkspaceModeGeneral {
		t.Fatalf("unexpected general state: (%q, %q)", sess.Cwd(), sess.WorkspaceMode())
	}

	// Idempotent call succeeds without emitting a duplicate event.
	beforeCount := len(events)
	if err := sess.ConfigureWorkspace(ctx, WorkspaceUpdate{Roots: types.SingleRoot(wsDir), Mode: types.WorkspaceModeGeneral}); err != nil {
		t.Fatalf("expected idempotent ConfigureWorkspace to succeed, got %v", err)
	}
	if len(events) != beforeCount {
		t.Fatalf("expected no event on idempotent ConfigureWorkspace")
	}

	// Changing directory on an active session is rejected.
	if err := sess.ConfigureWorkspace(ctx, WorkspaceUpdate{Roots: types.SingleRoot(t.TempDir()), Mode: types.WorkspaceModeCoding}); err == nil {
		t.Fatalf("expected error changing workspace directory")
	}

	if err := sess.Send(ctx, "write draft"); err != nil {
		t.Fatal(err)
	}
	req1 := sp.Requests[1]
	if !strings.HasPrefix(req1.System, "You are Albiagent, a careful general-purpose agent") {
		t.Fatalf("expected baseSystem prefix preserved in general mode, got %q", req1.System)
	}
	if strings.Contains(req1.System, "No workspace folder is attached") {
		t.Fatalf("no-workspace prompt must disappear after attach: %q", req1.System)
	}
	if !strings.Contains(req1.System, "GENERAL_WORKSPACE_PROMPT") || !strings.Contains(req1.System, "Follow house style.") || !strings.Contains(req1.System, "writer") {
		t.Fatalf("expected workspace prompt, AGENTS.md, and skill in system prompt, got %q", req1.System)
	}

	// Upgrade general -> coding.
	execPack := &CapabilityPack{
		ID:     "exec",
		Prompt: "EXEC_CODING_PROMPT",
		Tools: []*Tool{{
			Name:        "run_command",
			Description: "exec",
			Risk:        RiskExec,
			Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				return types.ToolOutput{}, nil
			},
		}},
	}
	if err := sess.ConfigureWorkspace(ctx, WorkspaceUpdate{
		Mode:  types.WorkspaceModeCoding,
		Packs: []*CapabilityPack{execPack},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "run tests"); err != nil {
		t.Fatal(err)
	}
	req2 := sp.Requests[2]
	if !strings.Contains(req2.System, "EXEC_CODING_PROMPT") {
		t.Fatalf("expected coding exec prompt after upgrade, got %q", req2.System)
	}

	// Downgrade coding -> general is rejected.
	if err := sess.ConfigureWorkspace(ctx, WorkspaceUpdate{Roots: types.SingleRoot(wsDir), Mode: types.WorkspaceModeGeneral}); err == nil {
		t.Fatalf("expected downgrade rejection")
	}

	snap := sess.Snapshot()
	if snap.Cwd != wsDir || snap.WorkspaceMode != types.WorkspaceModeCoding || len(snap.Instructions) != 1 || len(snap.Skills) != 1 {
		t.Fatalf("unexpected snapshot after ConfigureWorkspace: %+v", snap)
	}

	var wsChangedCount int
	for _, ev := range events {
		if ev.Type == EventWorkspaceChanged {
			wsChangedCount++
		}
	}
	if wsChangedCount != 2 {
		t.Fatalf("expected 2 EventWorkspaceChanged events, got %d", wsChangedCount)
	}
}

func TestConfigureWorkspaceRejectsWhileRunningAndRollsBackConflict(t *testing.T) {
	ctx := context.Background()
	gate := make(chan struct{})
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{
			DelayFn: func(ctx context.Context) error {
				select {
				case <-gate:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			Text: "finished",
		},
	})
	sess, err := NewSession(SessionOptions{
		Providers:     makeTestRegistry(sp),
		Provider:      "scripted",
		WorkspaceMode: types.WorkspaceModeNone,
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- sess.Send(ctx, "hi")
	}()
	// Wait until session is running.
	deadline := time.Now().Add(2 * time.Second)
	for sess.Status() != "running" {
		if time.Now().After(deadline) {
			close(gate)
			t.Fatal("timed out waiting for running status")
		}
		time.Sleep(5 * time.Millisecond)
	}

	wsDir := t.TempDir()
	err = sess.ConfigureWorkspace(ctx, WorkspaceUpdate{
		Roots: types.SingleRoot(wsDir),
		Mode:  types.WorkspaceModeGeneral,
	})
	if !errors.Is(err, ErrTurnRunning) {
		close(gate)
		t.Fatalf("expected ErrTurnRunning during turn, got %v", err)
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Rollback on pack mount conflict.
	goodPack := &CapabilityPack{
		ID: "good",
		Tools: []*Tool{{
			Name: "good_tool", Description: "g", Risk: RiskRead,
			Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				return types.ToolOutput{}, nil
			},
		}},
	}
	badPack := &CapabilityPack{
		ID: "bad",
		Tools: []*Tool{{
			Name: "good_tool", Description: "conflict", Risk: RiskRead,
			Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				return types.ToolOutput{}, nil
			},
		}},
	}
	if err := sess.ConfigureWorkspace(ctx, WorkspaceUpdate{
		Roots: types.SingleRoot(wsDir),
		Mode:  types.WorkspaceModeGeneral,
		Packs: []*CapabilityPack{goodPack, badPack},
	}); err == nil {
		t.Fatalf("expected pack conflict error")
	}
	if sess.WorkspaceMode() != types.WorkspaceModeNone || sess.Cwd() != "" || sess.toolRegistry.Has("good_tool") {
		t.Fatalf("expected full rollback on conflict, got mode=%q cwd=%q hasTool=%v", sess.WorkspaceMode(), sess.Cwd(), sess.toolRegistry.Has("good_tool"))
	}
}

func TestUnsetModelSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{{Text: "ok"}})
	reg := makeTestRegistry(sp)

	if _, err := NewSession(SessionOptions{
		Providers:     reg,
		Provider:      "",
		Model:         "some-model",
		WorkspaceMode: types.WorkspaceModeNone,
	}); err == nil {
		t.Fatal("expected error when Model is set without Provider")
	}

	sess, err := NewSession(SessionOptions{
		Providers:     reg,
		Provider:      "",
		WorkspaceMode: types.WorkspaceModeNone,
	})
	if err != nil {
		t.Fatalf("NewSession without provider failed: %v", err)
	}
	if sess.ProviderID() != "" || sess.Model() != "" {
		t.Fatalf("expected empty provider/model, got %q / %q", sess.ProviderID(), sess.Model())
	}
	if err := sess.RefreshProvider(); err != nil {
		t.Fatalf("RefreshProvider on unset session should succeed, got %v", err)
	}
	if _, err := sess.SpawnSubagent(SubagentOptions{SubagentRequest: SubagentRequest{Label: "sub", Prompt: "hi"}}); err == nil || !strings.Contains(err.Error(), "No model configured") {
		t.Fatalf("expected No model configured error from SpawnSubagent, got %v", err)
	}

	var errEvents []string
	off := sess.On(func(ev LoggedEvent) {
		if ev.Type == EventError {
			errEvents = append(errEvents, ev.Message)
		}
	})
	defer off()

	if err := sess.Send(ctx, "hello"); err != nil {
		t.Fatalf("unexpected error from Send: %v", err)
	}
	if len(errEvents) == 0 || !strings.Contains(errEvents[0], "No model configured") {
		t.Fatalf("expected EventError mentioning No model configured, got %v", errEvents)
	}

	if err := sess.SwitchProvider("scripted"); err != nil {
		t.Fatalf("SwitchProvider from unset failed: %v", err)
	}
	if sess.ProviderID() != "scripted" || sess.Model() == "" {
		t.Fatalf("expected bound provider/model after switch, got %q / %q", sess.ProviderID(), sess.Model())
	}
}
