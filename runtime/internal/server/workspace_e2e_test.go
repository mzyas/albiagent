package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestWorkspaceLifecycleE2E(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	otherDir := t.TempDir()
	storeDir := filepath.Join(t.TempDir(), "sessions")

	// Seed directory AGENTS.md, workspace skill, .git internal file, and non-HTML binary file.
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte("Follow general workspace notes.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(wsDir, ".albiagent", "skills", "workspace-note")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(skillDir, "SKILL.md"),
		[]byte("---\nname: workspace-note\ndescription: General workspace note helper\n---\nAlways format headings.\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, ".git", "index.html"), []byte("<h1>git internal</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "bad.exe"), []byte("bin"), 0o644); err != nil {
		t.Fatal(err)
	}
	hasSymlinkTest := os.Symlink(filepath.Join(wsDir, "bad.exe"), filepath.Join(wsDir, "link-to-exe.html")) == nil
	if !hasSymlinkTest {
		t.Log("skipping symlink open guard subtest: os.Symlink unsupported without elevated privileges")
	}

	busyStarted := make(chan struct{})
	busyRelease := make(chan struct{})
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{Text: "Ready without workspace"},
		{
			ToolCalls: []provider.ScriptedToolCall{
				{
					ID:    "w1",
					Name:  "write_file",
					Input: map[string]any{"path": "report.md", "contents": "# Sales Report\n\n- **Total**: 42\n"},
				},
				{
					ID:    "w2",
					Name:  "write_file",
					Input: map[string]any{"path": "demo.html", "contents": "<!doctype html><html><body><h1>Demo</h1></body></html>"},
				},
			},
		},
		{Text: "Created report.md and demo.html"},
		{
			Text: "Busy turn complete",
			DelayFn: func(context.Context) error {
				close(busyStarted)
				<-busyRelease
				return nil
			},
		},
		{Text: "Coding mode ready"},
	}, "scripted")

	ss := store.NewSessionStore(storeDir)
	mgr := NewSessionManager(ManagerOptions{
		Registry:             makeServerScriptedRegistry(sp),
		Store:                ss,
		Provider:             "scripted",
		DefaultWorkspaceMode: types.WorkspaceModeNone,
	})
	cleanupMgr := true
	defer func() {
		if cleanupMgr {
			_ = mgr.Dispose(ctx)
		}
	}()

	var openedMu sync.Mutex
	var openedPaths []string
	srv, err := StartPanelServer(mgr, PanelServerOptions{
		OpenFileInBrowser: func(absPath string) error {
			openedMu.Lock()
			openedPaths = append(openedPaths, absPath)
			openedMu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanupSrv := true
	defer func() {
		if cleanupSrv {
			_ = srv.Close(ctx)
		}
	}()
	base := "http://" + srv.Addr

	// 1. Create initial session in WorkspaceModeNone.
	cCode, _, cBody := httpJSON(t, base, http.MethodPost, "/sessions", srv.Token, map[string]any{})
	if cCode != http.StatusOK {
		t.Fatalf("POST /sessions failed: %d %s", cCode, cBody)
	}
	var cResp struct {
		Session SessionSummary `json:"session"`
	}
	if err := json.Unmarshal([]byte(cBody), &cResp); err != nil {
		t.Fatal(err)
	}
	sid := cResp.Session.ID
	if cResp.Session.WorkspaceMode != types.WorkspaceModeNone || cResp.Session.Cwd != "" {
		t.Fatalf("expected initial none workspace session, got %+v", cResp.Session)
	}

	sse := openTestSSE(t, base, srv.Token, sid)
	defer sse.Close()

	snap := sse.WaitFor(t, "initial snapshot", func(evs []map[string]any) bool {
		return len(evs) > 0 && evs[0]["type"] == "snapshot"
	})[0]
	if snap["workspaceMode"] != "none" || snap["cwd"] != "" {
		t.Fatalf("unexpected initial snapshot workspace: mode=%v cwd=%v", snap["workspaceMode"], snap["cwd"])
	}

	if code, _, body := httpReq(t, base, http.MethodGet, "/workspace/changes?session="+sid, srv.Token, "", nil); code != http.StatusOK || !strings.Contains(body, `"reason":"no-workspace"`) {
		t.Fatalf("unexpected no-workspace /workspace/changes: %d %s", code, body)
	}
	if code, _, body := httpReq(t, base, http.MethodGet, "/workspace/files?session="+sid, srv.Token, "", nil); code != http.StatusOK || !strings.Contains(body, `"total":0`) {
		t.Fatalf("unexpected no-workspace /workspace/files: %d %s", code, body)
	}
	if code, _, _ := httpJSON(t, base, http.MethodPost, "/workspace/open?session="+sid, srv.Token, map[string]any{"path": "demo.html"}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 from /workspace/open in none mode, got %d", code)
	}

	// 2. Turn 1 in none mode: unified baseSystem + no workspace tools.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "send",
		"text":    "hello in none mode",
	}); code != http.StatusAccepted {
		t.Fatalf("send turn 1 failed: %d %s", code, body)
	}
	sse.WaitFor(t, "turn 1 idle", func(evs []map[string]any) bool {
		return countEvents(evs, "assistant_end") >= 1 && idleAfterAssistantCount(evs, 1)
	})
	if len(sp.Requests) < 1 {
		t.Fatalf("expected scripted request #0, got %d", len(sp.Requests))
	}
	noneTools := toolSpecNames(sp.Requests[0].Tools)
	for _, forbidden := range []string{"read_file", "list_dir", "grep", "write_file", "edit_file", "run_command"} {
		if slices.Contains(noneTools, forbidden) {
			t.Fatalf("none mode must not expose %q tool, got %v", forbidden, noneTools)
		}
	}
	if !strings.Contains(sp.Requests[0].System, "general-purpose agent") || !strings.Contains(sp.Requests[0].System, "No workspace folder is attached") {
		t.Fatalf("unexpected none-mode system prompt: %s", sp.Requests[0].System)
	}

	// 3. Attach workspace in General mode while idle.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/workspace", srv.Token, map[string]any{
		"cwd":           wsDir,
		"workspaceMode": "general",
	}); code != http.StatusOK {
		t.Fatalf("attach general workspace failed: %d %s", code, body)
	}
	wsEvents := sse.WaitFor(t, "workspace_changed general", func(evs []map[string]any) bool {
		return countEvents(evs, "workspace_changed") >= 1
	})
	wsEv := lastEventOfType(wsEvents, "workspace_changed")
	if wsEv["workspaceMode"] != "general" {
		t.Fatalf("expected workspaceMode=general in workspace_changed event, got %+v", wsEv)
	}
	rawWS, _ := json.Marshal(wsEv)
	if !strings.Contains(string(rawWS), "AGENTS.md") || !strings.Contains(string(rawWS), "workspace-note") {
		t.Fatalf("expected workspace_changed event to include AGENTS.md and workspace-note skill, got %s", rawWS)
	}
	if code, _, _ := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/workspace", srv.Token, map[string]any{
		"workspaceMode": "none",
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting downgrade to none, got %d", code)
	}

	// 4. Turn 2 in General mode writes report.md and demo.html with approvals, without run_command.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "send",
		"text":    "create report.md and demo.html",
	}); code != http.StatusAccepted {
		t.Fatalf("send turn 2 failed: %d %s", code, body)
	}
	approved := map[string]bool{}
	deadline := time.Now().Add(6 * time.Second)
	for {
		sse.mu.Lock()
		snapEvs := append([]map[string]any(nil), sse.events...)
		sse.mu.Unlock()
		for _, ev := range snapEvs {
			if ev["type"] == "approval_request" {
				id, _ := ev["id"].(string)
				if id != "" && !approved[id] {
					approved[id] = true
					aCode, _, aBody := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
						"session": sid,
						"type":    "approve",
						"id":      id,
						"allow":   true,
					})
					if aCode != http.StatusAccepted {
						t.Fatalf("approve %s failed: %d %s", id, aCode, aBody)
					}
				}
			}
		}
		if countEvents(snapEvs, "assistant_end") >= 3 && idleAfterAssistantCount(snapEvs, 3) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for turn 2 completion; approved=%v events=%+v", approved, snapEvs)
		}
		time.Sleep(15 * time.Millisecond)
	}

	genTools := toolSpecNames(sp.Requests[1].Tools)
	for _, wantTool := range []string{"read_file", "list_dir", "grep", "write_file", "edit_file"} {
		if !slices.Contains(genTools, wantTool) {
			t.Fatalf("expected tool %q in general mode tools %v", wantTool, genTools)
		}
	}
	if slices.Contains(genTools, "run_command") {
		t.Fatalf("run_command must not be present in general mode: %v", genTools)
	}
	if !strings.Contains(sp.Requests[1].System, "Follow general workspace notes.") || !strings.Contains(sp.Requests[1].System, "workspace-note") {
		t.Fatalf("expected general mode system prompt to include AGENTS.md and skill, got %s", sp.Requests[1].System)
	}

	// 5. Inspect workspace files & previews.
	if code, _, body := httpReq(t, base, http.MethodGet, "/workspace/files?session="+sid, srv.Token, "", nil); code != http.StatusOK || !strings.Contains(body, `"report.md"`) || !strings.Contains(body, `"demo.html"`) {
		t.Fatalf("expected created files in /workspace/files: %d %s", code, body)
	}
	if code, _, body := httpReq(t, base, http.MethodGet, "/workspace/file?path=report.md&session="+sid, srv.Token, "", nil); code != http.StatusOK || !strings.Contains(body, "# Sales Report") {
		t.Fatalf("unexpected /workspace/file for report.md: %d %s", code, body)
	}
	if code, _, body := httpReq(t, base, http.MethodGet, "/workspace/file?path=demo.html&session="+sid, srv.Token, "", nil); code != http.StatusOK || !strings.Contains(body, "<h1>Demo</h1>") {
		t.Fatalf("unexpected /workspace/file for demo.html: %d %s", code, body)
	}

	// 6. Verify POST /workspace/open rules and sibling 404 invariant.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/workspace/open?session="+sid, srv.Token, map[string]any{"path": "demo.html"}); code != http.StatusOK {
		t.Fatalf("POST /workspace/open demo.html failed: %d %s", code, body)
	}
	openedMu.Lock()
	gotOpened := append([]string(nil), openedPaths...)
	openedMu.Unlock()
	if len(gotOpened) != 1 || filepath.Base(gotOpened[0]) != "demo.html" {
		t.Fatalf("expected OpenFileInBrowser called with demo.html, got %v", gotOpened)
	}
	for _, blocked := range []string{"report.md", "../evil.html", ".git/index.html", "bad.exe"} {
		if code, _, body := httpJSON(t, base, http.MethodPost, "/workspace/open?session="+sid, srv.Token, map[string]any{"path": blocked}); code != http.StatusBadRequest {
			t.Fatalf("POST /workspace/open %q must return 400, got %d %s", blocked, code, body)
		}
	}
	if hasSymlinkTest {
		if code, _, body := httpJSON(t, base, http.MethodPost, "/workspace/open?session="+sid, srv.Token, map[string]any{"path": "link-to-exe.html"}); code != http.StatusBadRequest {
			t.Fatalf("POST /workspace/open symlink to .exe must return 400, got %d %s", code, body)
		}
	}
	if code, _, body := httpJSON(t, base, http.MethodPost, "/workspace/open?session="+sid, srv.Token, map[string]any{"path": "missing.html"}); code != http.StatusNotFound {
		t.Fatalf("POST /workspace/open missing.html must return 404, got %d %s", code, body)
	}
	if code, _, _ := httpJSON(t, base, http.MethodPost, "/workspace/changes?session="+sid, srv.Token, map[string]any{}); code != http.StatusNotFound {
		t.Fatalf("POST /workspace/changes must still return 404, got %d", code)
	}

	// 7. Busy turn guard returns 409 Conflict during active turn.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "send",
		"text":    "busy turn",
	}); code != http.StatusAccepted {
		t.Fatalf("send turn 3 failed: %d %s", code, body)
	}
	<-busyStarted
	if code, _, body := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/workspace", srv.Token, map[string]any{
		"workspaceMode": "coding",
	}); code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict upgrading workspace while running, got %d %s", code, body)
	}
	close(busyRelease)
	sse.WaitFor(t, "turn 3 idle", func(evs []map[string]any) bool {
		return countEvents(evs, "assistant_end") >= 4 && idleAfterAssistantCount(evs, 4)
	})

	// 8. Upgrade general -> coding while idle, verify downgrade and cwd-change rejections.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/workspace", srv.Token, map[string]any{
		"workspaceMode": "coding",
	}); code != http.StatusOK {
		t.Fatalf("upgrade to coding failed: %d %s", code, body)
	}
	wsEvents2 := sse.WaitFor(t, "workspace_changed coding", func(evs []map[string]any) bool {
		return countEvents(evs, "workspace_changed") >= 2
	})
	if lastEventOfType(wsEvents2, "workspace_changed")["workspaceMode"] != "coding" {
		t.Fatalf("expected workspaceMode=coding in second workspace_changed event")
	}
	if code, _, _ := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/workspace", srv.Token, map[string]any{
		"workspaceMode": "general",
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting downgrade coding->general, got %d", code)
	}
	if code, _, _ := httpJSON(t, base, http.MethodPost, "/sessions/"+sid+"/workspace", srv.Token, map[string]any{
		"cwd":           otherDir,
		"workspaceMode": "coding",
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting cwd change once attached, got %d", code)
	}

	// 9. Turn 4 in coding mode unlocks run_command.
	if code, _, body := httpJSON(t, base, http.MethodPost, "/command", srv.Token, map[string]any{
		"session": sid,
		"type":    "send",
		"text":    "check coding mode",
	}); code != http.StatusAccepted {
		t.Fatalf("send turn 4 failed: %d %s", code, body)
	}
	sse.WaitFor(t, "turn 4 idle", func(evs []map[string]any) bool {
		return countEvents(evs, "assistant_end") >= 5 && idleAfterAssistantCount(evs, 5)
	})
	codingTools := toolSpecNames(sp.Requests[len(sp.Requests)-1].Tools)
	if !slices.Contains(codingTools, "run_command") {
		t.Fatalf("expected run_command in coding mode tools %v", codingTools)
	}

	// 10. Cold reopen from JSONL replay after removing the .json meta sidecar.
	sse.Close()
	cleanupSrv = false
	_ = srv.Close(ctx)
	cleanupMgr = false
	_ = mgr.Dispose(ctx)

	if err := os.Remove(filepath.Join(storeDir, sid+".json")); err != nil {
		t.Fatalf("removing meta cache for cold replay test: %v", err)
	}
	ss2 := store.NewSessionStore(storeDir)
	mgr2 := NewSessionManager(ManagerOptions{
		Registry:             makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "scripted")),
		Store:                ss2,
		Provider:             "scripted",
		DefaultWorkspaceMode: types.WorkspaceModeNone,
	})
	defer func() { _ = mgr2.Dispose(ctx) }()

	reopened, err := mgr2.Open(ctx, sid, OpenOverrides{})
	if err != nil {
		t.Fatalf("cold reopen failed: %v", err)
	}
	if reopened.Session.WorkspaceMode() != types.WorkspaceModeCoding {
		t.Fatalf("expected replayed WorkspaceMode=coding, got %q", reopened.Session.WorkspaceMode())
	}
	if !fsutil.SameDir(reopened.Session.Cwd(), wsDir) {
		t.Fatalf("expected replayed Cwd=%s, got %s", wsDir, reopened.Session.Cwd())
	}
}

func countEvents(evs []map[string]any, kind string) int {
	n := 0
	for _, ev := range evs {
		if ev["type"] == kind {
			n++
		}
	}
	return n
}

func idleAfterAssistantCount(evs []map[string]any, wantAssistants int) bool {
	seenAssistants := 0
	lastIdle := false
	for _, ev := range evs {
		switch ev["type"] {
		case "assistant_end":
			seenAssistants++
			lastIdle = false
		case "status":
			lastIdle = seenAssistants >= wantAssistants && ev["state"] == "idle"
		}
	}
	return lastIdle
}

func lastEventOfType(evs []map[string]any, kind string) map[string]any {
	for _, ev := range slices.Backward(evs) {
		if ev["type"] == kind {
			return ev
		}
	}
	return nil
}

func toolSpecNames(specs []types.ToolSpec) []string {
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Name
	}
	return out
}
