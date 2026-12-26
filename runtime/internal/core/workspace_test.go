package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// workspaceOf makes a workspace of folders with the given AGENTS.md; an empty one is not written.
func workspaceOf(t *testing.T, instructions ...string) []types.WorkspaceRoot {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for i, text := range instructions {
		path := filepath.Join(dir, string(rune('a'+i)))
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if text != "" {
			if err := os.WriteFile(filepath.Join(path, InstructionFileName), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		paths = append(paths, path)
	}
	return types.NameRoots(paths)
}

func TestLoadInstructionsOfSeveralFolders(t *testing.T) {
	long := strings.Repeat("x", MaxInstructionChars)
	files := LoadInstructions(workspaceOf(t, "Use tabs.", "", long, long))
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	if !slices.Equal(got, []string{"a/AGENTS.md", "c/AGENTS.md", "d/AGENTS.md"}) {
		t.Fatalf("loaded %q", got)
	}
	// Twice what one file may have, in four equal shares.
	if n := len(files[1].Content); n != MaxInstructionChars/2 || !files[1].Truncated || files[1].Bytes != MaxInstructionChars {
		t.Errorf("a long file: %d chars, truncated %v, %d bytes", n, files[1].Truncated, files[1].Bytes)
	}
	if files[0].Truncated {
		t.Error("a short file is marked as truncated")
	}
	if two := LoadInstructions(workspaceOf(t, long, long)); len(two[0].Content) != MaxInstructionChars || two[0].Truncated {
		t.Errorf("one of two files: %d chars, truncated %v", len(two[0].Content), two[0].Truncated)
	}

	const scope = "Each file applies only to the folder its path starts with."
	prompt := WithInstructions("SYS", files)
	if !strings.Contains(prompt, scope) || !strings.Contains(prompt, "<file path=\"a/AGENTS.md\">\nUse tabs.\n</file>") {
		t.Errorf("unexpected prompt: %.600s", prompt)
	}
	if one := WithInstructions("SYS", LoadInstructions(workspaceOf(t, "Use tabs."))); strings.Contains(one, scope) || !strings.Contains(one, `<file path="AGENTS.md">`) {
		t.Errorf("unexpected prompt for one folder: %s", one)
	}
	if none := LoadInstructions(nil); none != nil {
		t.Errorf("without a workspace: %+v", none)
	}
}

func TestSkillsOfAnEarlierFolderWin(t *testing.T) {
	roots := workspaceOf(t, "", "")
	user := t.TempDir()
	write := func(dir, name, description string) {
		dir = filepath.Join(dir, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		text := "---\nname: " + name + "\ndescription: " + description + "\n---\nBody"
		if err := os.WriteFile(filepath.Join(dir, SkillFileName), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(roots[0].Path, ".agents", "skills"), "test", "first")
	write(filepath.Join(roots[1].Path, ".albiagent", "skills"), "test", "second")
	write(filepath.Join(roots[1].Path, ".albiagent", "skills"), "deploy", "second")
	write(user, "deploy", "user")
	write(user, "own", "user")

	var got []string
	for _, s := range DiscoverSkills(DefaultWorkspaceSkillRoots(roots, user)) {
		got = append(got, s.Name+" "+s.Description)
	}
	if want := []string{"test first", "deploy second", "own user"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := DiscoverSkills(DefaultWorkspaceSkillRoots(nil, user)); len(got) != 2 {
		t.Errorf("without a workspace: %+v", got)
	}
}

// Everything that runs inside a session is told all of its folders, and cannot change them.
func TestSessionTellsItsFoldersToEveryone(t *testing.T) {
	ctx := context.Background()
	roots := workspaceOf(t, "", "")
	want := slices.Clone(roots)
	seen := map[string][]types.WorkspaceRoot{}
	saw := func(who, cwd string, got []types.WorkspaceRoot) {
		if cwd != want[0].Path {
			t.Errorf("%s: cwd %q", who, cwd)
		}
		seen[who] = slices.Clone(got)
	}
	look := &Tool{Name: "look", Description: "d", Risk: RiskWrite, Run: func(_ context.Context, _ map[string]any, tctx ToolContext) (types.ToolOutput, error) {
		saw("tool", tctx.Cwd, tctx.Roots)
		tctx.Roots[0].Path = "changed" // its own copy
		return types.ToolOutput{Text: "ok"}, nil
	}}
	plugin := &testFuncPlugin{id: "spy", onInstall: func(_ context.Context, host PluginHost) error {
		saw("plugin", host.Cwd(), host.Roots())
		return nil
	}}
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{ID: "1", Name: "look", Input: map[string]any{}}}},
		{Text: "done"},
	})
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Roots:     roots,
		Tools:     []*Tool{look},
		Plugins:   []Plugin{plugin},
		Policy: ApprovalPolicyFunc(func(_ context.Context, req PolicyRequest) (PolicyDecision, error) {
			saw("policy", req.Cwd, req.Roots)
			return PolicyDecision{Action: PolicyAllow}, nil
		}),
		TransformContext: []ContextTransform{func(_ context.Context, m []types.Message, tctx ContextTransformContext) ([]types.Message, error) {
			saw("transform", tctx.Cwd, tctx.Roots)
			return m, nil
		}},
		Hooks: []SessionHooks{{
			BeforeTurn: func(_ context.Context, c BeforeTurnContext) (*BeforeTurnResult, error) {
				saw("before turn", c.Cwd, c.Roots)
				return nil, nil
			},
			AfterTurn: func(_ context.Context, c AfterTurnContext) error { saw("after turn", c.Cwd, c.Roots); return nil },
			BeforeModelCall: func(_ context.Context, c BeforeModelCallContext) (*BeforeModelCallResult, error) {
				saw("before model call", c.Cwd, c.Roots)
				return nil, nil
			},
			BeforeToolCall: func(_ context.Context, c BeforeToolCallContext) (*BeforeToolCallResult, error) {
				saw("before tool call", c.Cwd, c.Roots)
				return nil, nil
			},
			AfterToolCall: func(_ context.Context, c AfterToolCallContext) (*AfterToolCallResult, error) {
				saw("after tool call", c.Cwd, c.Roots)
				return nil, nil
			},
			BeforeCompact: func(_ context.Context, c BeforeCompactContext) (*BeforeCompactResult, error) {
				saw("before compact", c.Cwd, c.Roots)
				return &BeforeCompactResult{Block: true}, nil
			},
			BeforeFork: func(_ context.Context, c BeforeForkContext) (*BeforeForkResult, error) {
				saw("before fork", c.Cwd, c.Roots)
				return nil, nil
			},
			BeforeRollback: func(_ context.Context, c BeforeRollbackContext) (*BeforeRollbackResult, error) {
				saw("before rollback", c.Cwd, c.Roots)
				return nil, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	_, _ = sess.Compact(ctx, CompactOptions{})
	if err := sess.RunBeforeForkHooks(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := sess.RunBeforeRollbackHooks(ctx, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{
		"tool", "plugin", "policy", "transform", "before turn", "after turn", "before model call", "before tool call",
		"after tool call", "before compact", "before fork", "before rollback",
	} {
		if !slices.Equal(seen[who], want) {
			t.Errorf("%s got %+v, want %+v", who, seen[who], want)
		}
	}
	if !slices.Equal(sess.Roots(), want) || sess.Cwd() != want[0].Path {
		t.Errorf("the session's own folders changed: %+v", sess.Roots())
	}

	// No pack describes the workspace here, so the session does.
	system := sp.Requests[0].System
	for _, line := range []string{"- a: " + want[0].Path, "- b: " + want[1].Path, "`a/README.md`"} {
		if !strings.Contains(system, line) {
			t.Errorf("the system prompt does not say %q: %s", line, system)
		}
	}
}

func TestSubagentWorksInAllFolders(t *testing.T) {
	ctx := context.Background()
	roots := workspaceOf(t, "", "")
	parent := provider.NewScriptedProvider(nil)
	child := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{ID: "1", Name: "look", Input: map[string]any{}}}},
		{Text: "found"},
	}, "child")
	reg := provider.NewRegistry().
		Register("scripted", func() types.Provider { return parent }).
		Register("child", func() types.Provider { return child })
	sess, err := NewSession(SessionOptions{Providers: reg, Provider: "scripted", Roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	var got []types.WorkspaceRoot
	look := &Tool{Name: "look", Description: "d", Risk: RiskRead, Run: func(_ context.Context, _ map[string]any, tctx ToolContext) (types.ToolOutput, error) {
		got = tctx.Roots
		return types.ToolOutput{Text: "ok"}, nil
	}}
	task, err := sess.SpawnSubagent(SubagentOptions{SubagentRequest: SubagentRequest{Label: "helper", Prompt: "p", Provider: "child"}, Tools: []*Tool{look}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sess.taskManager.WaitFor(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, roots) {
		t.Errorf("the subagent works in %+v, want %+v", got, roots)
	}
	system := child.Requests[0].System
	for _, r := range roots {
		if !strings.Contains(system, "- "+r.Name+": "+r.Path) {
			t.Errorf("the subagent is not told of %+v: %s", r, system)
		}
	}
}

func TestSessionRefusesUnusableFolders(t *testing.T) {
	sp := provider.NewScriptedProvider(nil)
	reg := makeTestRegistry(sp)
	roots := workspaceOf(t, "", "")
	twice := []types.WorkspaceRoot{roots[0], roots[0]}
	if _, err := NewSession(SessionOptions{Providers: reg, Provider: "scripted", Roots: twice}); err == nil {
		t.Error("a session started in the same folder twice")
	}

	sess, err := NewSession(SessionOptions{Providers: reg, Provider: "scripted", WorkspaceMode: types.WorkspaceModeNone})
	if err != nil {
		t.Fatal(err)
	}
	var changed []types.WorkspaceRoot
	sess.On(func(ev LoggedEvent) {
		if ev.Type == EventWorkspaceChanged {
			changed = ev.Roots
		}
	})
	attach := func(mode types.WorkspaceMode, roots []types.WorkspaceRoot) error {
		return sess.ConfigureWorkspace(context.Background(), WorkspaceUpdate{Roots: roots, Mode: mode})
	}
	if err := attach(types.WorkspaceModeGeneral, twice); err == nil {
		t.Error("the same folder was attached twice")
	}
	if err := attach(types.WorkspaceModeGeneral, roots); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changed, roots) || !slices.Equal(sess.Roots(), roots) {
		t.Errorf("attached %+v, told %+v; want %+v", sess.Roots(), changed, roots)
	}
	// Folders can only be added from here on: messages name files by them.
	swapped := []types.WorkspaceRoot{roots[1], roots[0]}
	for what, other := range map[string][]types.WorkspaceRoot{"fewer": roots[:1], "in another order": swapped} {
		if err := attach(types.WorkspaceModeCoding, other); err == nil {
			t.Errorf("%s: the folders of a running session changed", what)
		}
	}
	if err := attach(types.WorkspaceModeCoding, nil); err != nil || !slices.Equal(sess.Roots(), roots) {
		t.Errorf("upgrade: %v, %+v", err, sess.Roots())
	}
}

// Adding a folder puts new tools in place of the ones for the folders so far, and what was allowed for those is asked again.
func TestAddingAFolderReplacesTheToolsAndAsksAgain(t *testing.T) {
	ctx := context.Background()
	roots := workspaceOf(t, "", "")
	call := provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{{Name: "touch", Input: map[string]any{}}}}
	sp := provider.NewScriptedProvider([]provider.ScriptStep{call, {Text: "a"}, call, {Text: "b"}, call, {Text: "c"}})
	var used []string
	pack := func(version string) *CapabilityPack {
		return &CapabilityPack{ID: "workspace", Prompt: "PROMPT " + version, Tools: []*Tool{{
			Name: "touch", Risk: RiskWrite, InputSchema: map[string]any{"type": "object"},
			Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
				used = append(used, version)
				return types.ToolOutput{Text: "ok"}, nil
			},
		}}}
	}
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp), Provider: "scripted", Roots: roots[:1], WorkspaceMode: types.WorkspaceModeGeneral,
		Packs: []*CapabilityPack{pack("old")}, Instructions: []InstructionFile{{Path: "AGENTS.md", Content: "gone since"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	sess.On(func(ev LoggedEvent) {
		if ev.Type == EventApprovalRequest {
			asked++
			sess.Approve(ev.ID, ApprovalResponse{Allow: true, Remember: "session"})
		}
	})
	send := func(wantAsked int) {
		t.Helper()
		if err := sess.Send(ctx, "go"); err != nil {
			t.Fatal(err)
		}
		if asked != wantAsked {
			t.Errorf("asked %d times, want %d", asked, wantAsked)
		}
	}
	send(1)
	send(1)
	if err := sess.ConfigureWorkspace(ctx, WorkspaceUpdate{Roots: roots, Mode: types.WorkspaceModeGeneral, Packs: []*CapabilityPack{pack("new")}}); err != nil {
		t.Fatal(err)
	}
	send(2)
	if !slices.Equal(used, []string{"old", "old", "new"}) || !slices.Equal(sess.Roots(), roots) {
		t.Errorf("used %q in %+v", used, sess.Roots())
	}
	system := sp.Requests[len(sp.Requests)-1].System
	if !strings.Contains(system, "PROMPT new") || strings.Contains(system, "PROMPT old") || strings.Contains(system, "gone since") {
		t.Errorf("the prompt is still about the folder it had: %s", system)
	}
}
