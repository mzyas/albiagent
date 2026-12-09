package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func goldenPath(parts ...string) string {
	all := append([]string{"..", "..", "testdata", "golden"}, parts...)
	return filepath.Join(all...)
}

func TestGoldenSessionsAndArtifacts(t *testing.T) {
	ctx := context.Background()
	ss := NewSessionStore(goldenPath("sessions"))

	// 1. v1 session with 1 trailing malformed line
	v1, err := ss.Load("20261122-103045-v1test")
	if err != nil {
		t.Fatalf("load v1 golden failed: %v", err)
	}
	if v1.Skipped != 1 {
		t.Fatalf("expected skipped=1, got %d", v1.Skipped)
	}
	if len(v1.Messages) != 3 {
		t.Fatalf("expected 3 messages in v1, got %d", len(v1.Messages))
	}
	if v1.Messages[1].Native == nil || !strings.Contains(string(v1.Messages[1].Native.Payload), "sig==") {
		t.Fatalf("expected native payload preserved in v1, got %+v", v1.Messages[1].Native)
	}
	if v1.Messages[0].Content[0].Text != "Inspect file & check image" {
		t.Fatalf("unexpected text: %q", v1.Messages[0].Content[0].Text)
	}

	// 2. v2 tree session (compaction + clear + branch + artifact_ref + native)
	v2, err := ss.Load("20261122-103045-v2tree")
	if err != nil {
		t.Fatalf("load v2 golden failed: %v", err)
	}
	if v2.Skipped != 0 || len(v2.Messages) != 5 {
		t.Fatalf("expected skipped=0 and 5 active messages, got skipped=%d len=%d", v2.Skipped, len(v2.Messages))
	}
	if v2.Meta.Title != "First line title" || v2.Meta.Provider != "anthropic" || v2.Meta.Model != "claude-opus-5-5" {
		t.Fatalf("unexpected v2 meta: %+v", v2.Meta)
	}
	if v2.Tree == nil || v2.Tree.HeadID == nil || *v2.Tree.HeadID != "n7" {
		t.Fatalf("unexpected v2 headId: %+v", v2.Tree)
	}
	if len(v2.Messages[3].Content) != 1 || len(v2.Messages[3].Content[0].Parts) != 2 || v2.Messages[3].Content[0].Parts[1].Type != "artifact_ref" {
		t.Fatalf("expected artifact_ref preserved in tool_result parts: %+v", v2.Messages[3].Content)
	}

	// 3. Golden artifact
	as := NewFileArtifactStore(goldenPath("artifacts"))
	res, found, err := as.ReadText(ctx, "art_20261122103045_a1b2c3d4", types.ArtifactReadOptions{})
	if err != nil || !found {
		t.Fatalf("expected golden artifact found, err=%v found=%v", err, found)
	}
	if !strings.Contains(res.Text, "第二行中文内容 🚀") {
		t.Fatalf("unexpected artifact text: %q", res.Text)
	}
}

func TestInvalidIDsAndDeviceNames(t *testing.T) {
	bad := []string{
		"",
		".",
		"..",
		"../etc",
		"a/b",
		`a\b`,
		".hidden",
		"trailing.",
		"con",
		"CON",
		"prn.jsonl",
		"aux",
		"nul.txt",
		"COM1",
		"lpt9.json",
		strings.Repeat("a", 65),
	}
	for _, id := range bad {
		if IsValidID(id) {
			t.Fatalf("expected %q to be rejected", id)
		}
		if err := AssertValidID(id); !IsCode(err, ErrInvalidID) {
			t.Fatalf("expected ErrInvalidID for %q, got %v", id, err)
		}
	}
	good := []string{"a", "20261122-103045-a1b2c3", "art_20261122103045_a1b2c3d4", "console"}
	for _, id := range good {
		if !IsValidID(id) {
			t.Fatalf("expected %q to be valid", id)
		}
	}
}

func TestRecordingLazyCrashRecoveryAndBranchResume(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	sessDir := filepath.Join(root, "sessions")
	_ = os.MkdirAll(work, 0o700)

	ss := NewSessionStore(sessDir)
	rec := ss.Record("anthropic", "claude-opus-5-5", work, RecordingOptions{})
	rec.Flush()
	if _, err := os.Stat(sessDir); !os.IsNotExist(err) {
		t.Fatalf("expected no directory created before first message")
	}

	u1ID := "m1"
	rec.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:       u1ID,
			ParentID: nil,
			At:       1000,
			Message: types.Message{
				ID:      u1ID,
				Role:    "user",
				Content: []types.ContentPart{{Type: "text", Text: "  hello world & <test> \nmore"}},
			},
		},
	})
	a1ID := "m2"
	rec.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:       a1ID,
			ParentID: &u1ID,
			At:       2000,
			Message: types.Message{
				ID:      a1ID,
				Role:    "assistant",
				Content: []types.ContentPart{{Type: "text", Text: "hi"}},
				Native: &types.NativePayload{
					Provider: "anthropic",
					Model:    "claude-opus-5-5",
					API:      "anthropic-messages",
					Payload:  json.RawMessage(`{"sig":"ok"}`),
				},
			},
		},
	})
	rec.Stop()

	// Simulate crash leaving a truncated last line without trailing newline
	jsonlPath := filepath.Join(sessDir, rec.ID+".jsonl")
	raw, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `\u0026`) || strings.Contains(string(raw), `\u003c`) {
		t.Fatalf("HTML escaping found in jsonl: %s", raw)
	}
	raw = append(raw, []byte(`{"type":"message","at":3000,"broken":`)...)
	if err := os.WriteFile(jsonlPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := ss.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Skipped != 1 || len(loaded.Messages) != 2 {
		t.Fatalf("expected skipped=1 and 2 messages, got skipped=%d len=%d", loaded.Skipped, len(loaded.Messages))
	}

	// Resume must insert newline before appending next record
	resumed, err := ss.Resume("openai", "gpt-5", loaded.Meta, len(loaded.Messages), RecordingOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u2ID := "m3"
	resumed.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:       u2ID,
			ParentID: &a1ID,
			At:       4000,
			Message:  types.Message{ID: u2ID, Role: "user", Content: []types.ContentPart{{Type: "text", Text: "next"}}},
		},
	})
	resumed.Stop()

	reloaded, err := ss.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Skipped != 1 || len(reloaded.Messages) != 3 {
		t.Fatalf("expected 3 messages after crash resume, got len=%d skipped=%d", len(reloaded.Messages), reloaded.Skipped)
	}
	if reloaded.Meta.Provider != "openai" || reloaded.Meta.Model != "gpt-5" {
		t.Fatalf("expected updated provider/model, got %+v", reloaded.Meta)
	}
}

func TestRecordingNonFatalWriteErrorAndListSortDelete(t *testing.T) {
	root := t.TempDir()
	// Make sessions path point to a regular file so dir creation fails
	badDir := filepath.Join(root, "not-a-dir")
	_ = os.WriteFile(badDir, []byte("x"), 0o600)

	var errMu sync.Mutex
	var gotErrs []error
	ssBad := NewSessionStore(badDir)
	rec := ssBad.Record("anthropic", "claude-opus-5-5", root, RecordingOptions{
		OnError: func(err error) {
			errMu.Lock()
			gotErrs = append(gotErrs, err)
			errMu.Unlock()
		},
	})
	rec.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:      "m1",
			At:      1000,
			Message: types.Message{ID: "m1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
		},
	})
	rec.Stop()
	if len(gotErrs) == 0 {
		t.Fatalf("expected non-fatal OnError callback on failed write")
	}

	// List & Delete test
	sessDir := filepath.Join(root, "sessions")
	ss := NewSessionStore(sessDir)
	r1 := ss.Record("anthropic", "m", root, RecordingOptions{})
	r1.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{ID: "a", At: 1000, Message: types.Message{ID: "a", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "older"}}}},
	})
	r1.Stop()

	r2 := ss.Record("anthropic", "m", root, RecordingOptions{})
	r2.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{ID: "b", At: 2000, Message: types.Message{ID: "b", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "newer"}}}},
	})
	r2.Stop()

	list, err := ss.List(ListFilter{Cwd: root})
	if err != nil || len(list) != 2 || list[0].ID != r2.ID {
		t.Fatalf("unexpected list order: %+v err=%v", list, err)
	}
	if runtime.GOOS == "windows" {
		upperList, err := ss.List(ListFilter{Cwd: strings.ToUpper(root)})
		if err != nil || len(upperList) != 2 {
			t.Fatalf("expected case-insensitive cwd filter on Windows")
		}
	}
	if err := ss.Delete(r1.ID); err != nil {
		t.Fatal(err)
	}
	if err := ss.Delete(r1.ID); !IsCode(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete, got %v", err)
	}
}

func TestFileArtifactStorePaginationAndPutReader(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "artifacts")
	as := NewFileArtifactStore(dir)

	meta, err := as.Put(ctx, types.ArtifactPutInput{
		Data:     []byte("abcdefghij中文"),
		MimeType: "text/plain",
		Summary:  "sample",
	})
	if err != nil {
		t.Fatal(err)
	}

	off := 8
	lim := 3
	slice, found, err := as.ReadText(ctx, meta.ID, types.ArtifactReadOptions{Offset: &off, Limit: &lim})
	if err != nil || !found {
		t.Fatalf("ReadText failed: err=%v found=%v", err, found)
	}
	if slice.Text != "ij中" || !slice.Truncated || slice.TotalChars != 12 {
		t.Fatalf("unexpected slice: %+v", slice)
	}

	meta2, err := as.PutReader(ctx, strings.NewReader("streamed-content"), "text/plain", "streamed", 8)
	if err != nil {
		t.Fatal(err)
	}
	_, blob, found2, err := as.Get(ctx, meta2.ID)
	if err != nil || !found2 || string(blob) != "streamed" {
		t.Fatalf("unexpected PutReader result: %q found=%v err=%v", blob, found2, err)
	}
	if err := as.Delete(ctx, meta.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, f, err := as.Get(ctx, meta.ID); err != nil || f {
		t.Fatalf("expected deleted artifact gone, f=%v err=%v", f, err)
	}
}

func TestWorkspaceModePersistenceAndEmptyCwd(t *testing.T) {
	if !SameDir("", "") || SameDir("", t.TempDir()) || SameDir(t.TempDir(), "") {
		t.Fatalf("SameDir empty path invariant violated")
	}

	root := t.TempDir()
	sessDir := filepath.Join(root, "sessions")
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	ss := NewSessionStore(sessDir)

	// 1. Lazy empty-cwd session upgraded before first write stays clean until first message
	rLazy := ss.Record("anthropic", "claude-opus-5-5", "", RecordingOptions{WorkspaceMode: types.WorkspaceModeNone})
	rLazy.UpdateWorkspace(ws, types.WorkspaceModeGeneral)
	rLazy.Flush()
	if _, err := os.Stat(filepath.Join(sessDir, rLazy.ID+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("expected no file before first message")
	}
	rLazy.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:      "u0",
			At:      100,
			Message: types.Message{ID: "u0", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
		},
	})
	rLazy.Stop()
	loadedLazy, err := ss.Load(rLazy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedLazy.Meta.Cwd != ws || loadedLazy.Meta.WorkspaceMode != types.WorkspaceModeGeneral {
		t.Fatalf("unexpected lazy updated meta: %+v", loadedLazy.Meta)
	}

	// 2. Empty-cwd session written first, then attached (general) and upgraded (coding)
	r := ss.Record("anthropic", "claude-opus-5-5", "", RecordingOptions{WorkspaceMode: types.WorkspaceModeNone})
	r.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:      "u1",
			At:      200,
			Message: types.Message{ID: "u1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "start without workspace"}}},
		},
	})
	r.Flush()
	loadedEmpty, err := ss.Load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedEmpty.Meta.Cwd != "" || loadedEmpty.Meta.WorkspaceMode != types.WorkspaceModeNone {
		t.Fatalf("expected empty none meta, got %+v", loadedEmpty.Meta)
	}

	r.UpdateWorkspace(ws, types.WorkspaceModeGeneral)
	r.Flush()
	r.UpdateWorkspace(ws, types.WorkspaceModeCoding)
	r.Stop()

	// Delete <id>.json cache to force full JSONL replay.
	if err := os.Remove(filepath.Join(sessDir, r.ID+".json")); err != nil {
		t.Fatal(err)
	}
	replayed, err := ss.Load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Meta.Cwd != ws || replayed.Meta.WorkspaceMode != types.WorkspaceModeCoding {
		t.Fatalf("expected JSONL replay to preserve (%q, coding), got %+v", ws, replayed.Meta)
	}
}

func TestCreateForkAndInsertMessageColdReplay(t *testing.T) {
	root := t.TempDir()
	sessDir := filepath.Join(root, "sessions")
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	ss := NewSessionStore(sessDir)

	headID := "n2"
	parentID := "n1"
	tree := types.SessionTreeState{
		HeadID: &headID,
		Nodes: []types.HistoryNode{
			{
				ID:      "n1",
				At:      100,
				Message: types.Message{ID: "n1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "initial request"}}},
			},
			{
				ID:       "n2",
				ParentID: &parentID,
				At:       200,
				Message:  types.Message{ID: "n2", Role: "user", Kind: "insert", Content: []types.ContentPart{{Type: "text", Text: "inserted constraint"}}},
			},
		},
	}
	origin := types.ForkOrigin{SessionID: "parent-sess-1", NodeID: "n2", At: 300}
	rec, err := ss.CreateFork("openai", "gpt-5", ws, tree, origin, RecordingOptions{WorkspaceMode: types.WorkspaceModeGeneral})
	if err != nil {
		t.Fatalf("CreateFork failed: %v", err)
	}
	forkID := rec.ID
	rec.Stop()

	listed, err := ss.List(ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ForkedFrom == nil || listed[0].ForkedFrom.SessionID != "parent-sess-1" || listed[0].Title != "initial request" {
		t.Fatalf("unexpected listed fork meta: %+v", listed)
	}

	if err := os.Remove(filepath.Join(sessDir, forkID+".json")); err != nil {
		t.Fatal(err)
	}
	loaded, err := ss.Load(forkID)
	if err != nil {
		t.Fatalf("Load forked session without cache failed: %v", err)
	}
	if loaded.Skipped != 0 {
		t.Fatalf("expected 0 skipped lines (insert kind must validate), got %d", loaded.Skipped)
	}
	if loaded.Meta.ForkedFrom == nil || loaded.Meta.ForkedFrom.SessionID != "parent-sess-1" || loaded.Meta.ForkedFrom.NodeID != "n2" {
		t.Fatalf("unexpected cold replayed ForkedFrom: %+v", loaded.Meta.ForkedFrom)
	}
	if loaded.Meta.WorkspaceMode != types.WorkspaceModeGeneral || !SameDir(loaded.Meta.Cwd, ws) {
		t.Fatalf("unexpected workspace after fork replay: %+v", loaded.Meta)
	}
	if len(loaded.Messages) != 2 || loaded.Messages[1].Kind != "insert" {
		t.Fatalf("expected 2 messages including kind=insert, got %+v", loaded.Messages)
	}
}

func TestRenameTitlePersistenceAcrossLiveAndDiskSessions(t *testing.T) {
	root := t.TempDir()
	sessDir := filepath.Join(root, "sessions")
	ss := NewSessionStore(sessDir)

	// 1. Live session with messages: UpdateTitle preserves UpdatedAt and survives later messages + cache loss.
	rec := ss.Record("anthropic", "claude-opus-5-5", root, RecordingOptions{})
	rec.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:      "m1",
			At:      1000,
			Message: types.Message{ID: "m1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "initial question"}}},
		},
	})
	rec.Flush()
	initialAt := rec.Info().UpdatedAt

	gotTitle := rec.UpdateTitle("   Refactored   Architecture\nPlan   ")
	if gotTitle != "Refactored Architecture Plan" {
		t.Fatalf("unexpected normalized title: %q", gotTitle)
	}
	rec.Flush()
	if rec.Info().UpdatedAt != initialAt {
		t.Fatalf("expected UpdateTitle to preserve UpdatedAt=%d, got %d", initialAt, rec.Info().UpdatedAt)
	}
	rec.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID:      "m2",
			At:      2000,
			Message: types.Message{ID: "m2", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "follow up question"}}},
		},
	})
	rec.Stop()

	if err := os.Remove(filepath.Join(sessDir, rec.ID+".json")); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ss.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Meta.Title != "Refactored Architecture Plan" {
		t.Fatalf("expected custom title preserved on JSONL replay, got %q", reloaded.Meta.Title)
	}

	// 2. Brand-new lazy empty session renamed before any message still materializes header + title.
	emptyRec := ss.Record("openai", "gpt-5", root, RecordingOptions{})
	emptyRec.UpdateTitle("Empty scratchpad")
	emptyRec.Stop()
	loadedEmpty, err := ss.Load(emptyRec.ID)
	if err != nil {
		t.Fatalf("expected empty renamed session to load cleanly: %v", err)
	}
	if loadedEmpty.Meta.Title != "Empty scratchpad" {
		t.Fatalf("expected Empty scratchpad, got %q", loadedEmpty.Meta.Title)
	}

	// 3. On-disk SessionStore.Rename updates JSONL + JSON meta cache while preserving UpdatedAt.
	meta, err := ss.Rename(rec.ID, strings.Repeat("x", 90))
	if err != nil {
		t.Fatalf("SessionStore.Rename failed: %v", err)
	}
	wantTrunc := strings.Repeat("x", titleMaxRunes-1) + "…"
	if meta.Title != wantTrunc || meta.UpdatedAt != 2000 {
		t.Fatalf("unexpected renamed meta: %+v", meta)
	}
	listed, err := ss.List(ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	foundInList := false
	for _, item := range listed {
		if item.ID == rec.ID {
			foundInList = true
			if item.Title != wantTrunc {
				t.Fatalf("expected List title %q, got %q", wantTrunc, item.Title)
			}
		}
	}
	if !foundInList {
		t.Fatalf("renamed session %s missing from List", rec.ID)
	}

	if _, err := ss.Rename(rec.ID, "   \n  "); !IsCode(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid on empty title, got %v", err)
	}
	if _, err := ss.Rename("does-not-exist", "Valid title"); !IsCode(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on unknown session, got %v", err)
	}
}
