package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func goldenPath(parts ...string) string {
	all := append([]string{"..", "..", "testdata", "golden"}, parts...)
	return filepath.Join(all...)
}

// writeSession saves session "s": a header of the given format version, then the record lines.
func writeSession(t *testing.T, version int, lines ...string) *SessionStore {
	t.Helper()
	dir := t.TempDir()
	header := fmt.Sprintf(`{"type":"session","v":%d,"id":"s","createdAt":1,"cwd":""}`, version)
	data := strings.Join(append([]string{header}, lines...), "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewSessionStore(dir)
}

// loadLines loads a session of the current format made of the given record lines.
func loadLines(t *testing.T, lines ...string) LoadedSession {
	t.Helper()
	loaded, err := writeSession(t, FormatVersion, lines...).Load("s")
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

// Native payloads and tool inputs come back byte for byte, so a resumed session replays what the live one did.
func TestLoadKeepsRawJSONBytes(t *testing.T) {
	const payload = `[{"type":"reasoning","id":"r1","encrypted_content":"x"}]`
	const input = `{"path":"a.go","limit":10}`
	loaded := loadLines(t, `{"type":"message","at":1,"id":"a","parentId":null,"message":{"role":"assistant",`+
		`"content":[{"type":"tool_call","id":"c","name":"read_file","input":`+input+`}],`+
		`"native":{"provider":"p","model":"m","payload":`+payload+`}}}`)

	if len(loaded.Messages) != 1 || loaded.Messages[0].Native == nil {
		t.Fatalf("unexpected messages: %+v", loaded.Messages)
	}
	if got := string(loaded.Messages[0].Native.Payload); got != payload {
		t.Errorf("native payload changed:\n got %s\nwant %s", got, payload)
	}
	if got := string(loaded.Messages[0].Content[0].Input); got != input {
		t.Errorf("tool input changed:\n got %s\nwant %s", got, input)
	}
}

func TestOlderFormatVersionIsUnsupported(t *testing.T) {
	if _, err := writeSession(t, FormatVersion-1).Load("s"); !IsCode(err, ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}

// A history node nothing can point at is not part of the tree.
func TestRecordWithoutNodeIDIsSkipped(t *testing.T) {
	loaded := loadLines(t, `{"type":"message","at":1,"parentId":null,"message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`)
	if loaded.Skipped != 1 || len(loaded.Messages) != 0 {
		t.Fatalf("expected the line skipped, got skipped=%d messages=%+v", loaded.Skipped, loaded.Messages)
	}
}

// An unknown block type costs that block, not the line. What is left can still be written back, which a fork
// or a compaction does.
func TestUnknownTypesDoNotCostTheLine(t *testing.T) {
	loaded := loadLines(t, `{"type":"message","at":1,"id":"a","parentId":null,"message":{"role":"user","kind":"someday","content":[`+
		`{"type":"audio"},{"type":"text","text":"hi"},`+
		`{"type":"tool_result","callId":"c","content":"ok","parts":[{"type":"audio"},{"type":"text","text":"out"}]}]}}`)

	if loaded.Skipped != 0 || len(loaded.Messages) != 1 {
		t.Fatalf("expected the line kept, got skipped=%d messages=%+v", loaded.Skipped, loaded.Messages)
	}
	m := loaded.Messages[0]
	if m.Kind != "someday" {
		t.Errorf("unknown kind changed to %q", m.Kind)
	}
	if len(m.Content) != 2 || m.Content[0].Type != "text" || m.Content[1].Type != "tool_result" {
		t.Fatalf("expected the unknown block dropped, got %+v", m.Content)
	}
	if parts := m.Content[1].Parts; len(parts) != 1 || parts[0].Type != "text" {
		t.Fatalf("expected the unknown tool_result part dropped, got %+v", parts)
	}
	if _, err := EncodeRecord(MessageRecord{Type: "message", At: 1, ID: "a", Message: m}); err != nil {
		t.Fatalf("the loaded message cannot be written back: %v", err)
	}
}

// A line without a message from the user or the assistant has no place in the history.
func TestUnusableMessagesAreSkipped(t *testing.T) {
	for name, message := range map[string]string{
		"no message":   `null`,
		"unknown role": `{"role":"system","content":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			loaded := loadLines(t, `{"type":"message","at":1,"id":"a","parentId":null,"message":`+message+`}`)
			if loaded.Skipped != 1 || len(loaded.Messages) != 0 {
				t.Fatalf("expected the line skipped, got skipped=%d messages=%+v", loaded.Skipped, loaded.Messages)
			}
		})
	}
}

// eachBrokenDoc calls check with doc once per key with that key removed, and once with it set to null.
func eachBrokenDoc(t *testing.T, doc map[string]any, check func(name string, data []byte)) {
	t.Helper()
	for key := range doc {
		for _, null := range []bool{false, true} {
			broken := maps.Clone(doc)
			if null {
				broken[key] = nil
			} else {
				delete(broken, key)
			}
			data, err := json.Marshal(broken)
			if err != nil {
				t.Fatal(err)
			}
			check(fmt.Sprintf("%s null=%t", key, null), data)
		}
	}
}

var badForkOrigins = []string{`{}`, `{"sessionId":" ","at":1}`, `{"sessionId":"a"}`, `{"sessionId":"a","at":1,"nodeId":2}`, `"a"`}

func TestHeaderRequiredFields(t *testing.T) {
	doc := map[string]any{"type": "session", "v": FormatVersion, "id": "s", "createdAt": 1, "cwd": ""}
	eachBrokenDoc(t, doc, func(name string, data []byte) {
		if _, err := ParseHeader(string(data), "s"); !IsCode(err, ErrCorrupt) {
			t.Errorf("%s: want corrupt, got %v", name, err)
		}
	})
	for _, fork := range badForkOrigins {
		line := `{"type":"session","v":2,"id":"s","createdAt":1,"cwd":"","forkedFrom":` + fork + `}`
		if _, err := ParseHeader(line, "s"); !IsCode(err, ErrCorrupt) {
			t.Errorf("forkedFrom %s: want corrupt, got %v", fork, err)
		}
	}
	// A later format may change any field, so the version is judged before the rest is read.
	if _, err := ParseHeader(`{"type":"session","v":3,"id":5,"cwd":[]}`, "s"); !IsCode(err, ErrUnsupported) {
		t.Errorf("newer format: want unsupported, got %v", err)
	}
	h, err := ParseHeader(`{"type":"session","v":2,"id":"s","createdAt":1,"cwd":"","workspaceMode":"coding"}`, "s")
	if err != nil || h.WorkspaceMode != types.WorkspaceModeNone {
		t.Errorf("a mode that does not fit the folder is derived from it, got %q, %v", h.WorkspaceMode, err)
	}
}

func TestMetaRequiredFields(t *testing.T) {
	doc := map[string]any{"id": "s", "createdAt": 1, "updatedAt": 2, "cwd": "w", "title": "", "provider": "p", "model": "m", "messageCount": 0}
	eachBrokenDoc(t, doc, func(name string, data []byte) {
		if _, ok := ParseMeta(data, "s"); ok {
			t.Errorf("%s: accepted", name)
		}
	})
	const valid = `{"id":"s","createdAt":1,"updatedAt":2,"cwd":"w","title":"","provider":"p","model":"m","messageCount":0`
	meta, ok := ParseMeta([]byte(valid+`,"workspaceMode":"bogus"}`), "s")
	if !ok || meta.WorkspaceMode != types.WorkspaceModeCoding {
		t.Errorf("unknown mode: got %q, %t", meta.WorkspaceMode, ok)
	}
	if _, ok := ParseMeta([]byte(valid+`}`), "other"); ok {
		t.Error("accepted another session's metadata")
	}
	for _, fork := range badForkOrigins {
		if _, ok := ParseMeta([]byte(valid+`,"forkedFrom":`+fork+`}`), "s"); ok {
			t.Errorf("forkedFrom %s: accepted", fork)
		}
	}
	if _, ok := ParseMeta([]byte(strings.Replace(valid, `"createdAt":1`, `"createdAt":1.5`, 1)+`}`), "s"); ok {
		t.Error("accepted a fractional timestamp")
	}
}

func TestArtifactMetaRequiredFields(t *testing.T) {
	doc := map[string]any{"id": "a", "mimeType": "text/plain", "bytes": 0, "summary": "", "createdAt": 1}
	eachBrokenDoc(t, doc, func(name string, data []byte) {
		if _, ok := parseArtifactMeta(data, "a"); ok {
			t.Errorf("%s: accepted", name)
		}
	})
	if _, ok := parseArtifactMeta([]byte(`{"id":"a","mimeType":"t","bytes":0,"summary":"","createdAt":1}`), "a"); !ok {
		t.Error("rejected complete metadata")
	}
}

func TestGoldenSessionsAndArtifacts(t *testing.T) {
	ctx := context.Background()
	ss := NewSessionStore(goldenPath("sessions"))

	// 1. tree session (compaction + clear + branch + artifact_ref + native)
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

	// 2. Golden artifact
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
	rec := ss.Record("anthropic", "claude-opus-5-5", types.SingleRoot(work), RecordingOptions{})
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
	resumed, err := ss.Resume("openai", "gpt-5", types.SingleRoot(loaded.Meta.Cwd), loaded.Meta, len(loaded.Messages), RecordingOptions{WorkspaceMode: loaded.Meta.WorkspaceMode})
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
	rec := ssBad.Record("anthropic", "claude-opus-5-5", types.SingleRoot(root), RecordingOptions{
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
	r1 := ss.Record("anthropic", "m", types.SingleRoot(root), RecordingOptions{})
	r1.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{ID: "a", At: 1000, Message: types.Message{ID: "a", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "older"}}}},
	})
	r1.Stop()

	r2 := ss.Record("anthropic", "m", types.SingleRoot(root), RecordingOptions{})
	r2.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{ID: "b", At: 2000, Message: types.Message{ID: "b", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "newer"}}}},
	})
	r2.Stop()

	list, err := ss.List(ListFilter{Folder: root})
	if err != nil || len(list) != 2 || list[0].ID != r2.ID {
		t.Fatalf("unexpected list order: %+v err=%v", list, err)
	}
	if runtime.GOOS == "windows" {
		upperList, err := ss.List(ListFilter{Folder: strings.ToUpper(root)})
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
	root := t.TempDir()
	sessDir := filepath.Join(root, "sessions")
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	ss := NewSessionStore(sessDir)

	// 1. Lazy empty-cwd session upgraded before first write stays clean until first message
	rLazy := ss.Record("anthropic", "claude-opus-5-5", nil, RecordingOptions{WorkspaceMode: types.WorkspaceModeNone})
	rLazy.UpdateWorkspace(types.SingleRoot(ws), types.WorkspaceModeGeneral)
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
	r := ss.Record("anthropic", "claude-opus-5-5", nil, RecordingOptions{WorkspaceMode: types.WorkspaceModeNone})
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

	r.UpdateWorkspace(types.SingleRoot(ws), types.WorkspaceModeGeneral)
	r.Flush()
	r.UpdateWorkspace(types.SingleRoot(ws), types.WorkspaceModeCoding)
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
	rec, err := ss.CreateFork("openai", "gpt-5", types.SingleRoot(ws), tree, origin, RecordingOptions{WorkspaceMode: types.WorkspaceModeGeneral})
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
	if loaded.Meta.WorkspaceMode != types.WorkspaceModeGeneral || !fsutil.SameDir(loaded.Meta.Cwd, ws) {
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
	rec := ss.Record("anthropic", "claude-opus-5-5", types.SingleRoot(root), RecordingOptions{})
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
	emptyRec := ss.Record("openai", "gpt-5", types.SingleRoot(root), RecordingOptions{})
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

// A compaction record remembers which node each kept message was copied from, and reads back without it for
// records written before the field existed.
func TestCompactionRecordKeepsOriginIDs(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	_ = os.MkdirAll(work, 0o700)
	ss := NewSessionStore(filepath.Join(root, "sessions"))
	rec := ss.Record("anthropic", "claude-opus-5-5", types.SingleRoot(work), RecordingOptions{})

	msg := func(id, role, text string) types.Message {
		return types.Message{ID: id, Role: role, Content: []types.ContentPart{{Type: "text", Text: text}}}
	}
	u1, a1 := "u1", "a1"
	rec.RecordEvent(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{ID: u1, At: 1000, Message: msg(u1, "user", "hello")}})
	rec.RecordEvent(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{ID: a1, ParentID: &u1, At: 2000, Message: msg(a1, "assistant", "hi")}})

	summary := types.Message{ID: "c1", Role: "user", Kind: "compaction", Content: []types.ContentPart{{Type: "text", Text: "[Compacted conversation summary]\nsum"}}}
	head := a1
	cNode := types.HistoryNode{ID: "c1", ParentID: &head, At: 3000, Message: summary, ResetBranch: true}
	rec.RecordEvent(types.HistoryEvent{
		Type:    types.HistoryEventCompaction,
		Node:    &cNode,
		Summary: "sum",
		Kept:    []types.HistoryNode{{ID: "k1", At: 3000, Message: msg("k1", "assistant", "hi"), OriginID: a1}},
	})
	rec.Stop()

	raw, err := os.ReadFile(filepath.Join(ss.Dir, rec.ID+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"originId":"a1"`) {
		t.Fatalf("the record does not carry the origin:\n%s", raw)
	}

	loaded, err := ss.Load(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kept *types.HistoryNode
	for i := range loaded.Tree.Nodes {
		if loaded.Tree.Nodes[i].ID == "k1" {
			kept = &loaded.Tree.Nodes[i]
		}
	}
	if kept == nil || kept.OriginID != a1 {
		t.Fatalf("the loaded node lost its origin: %+v", kept)
	}

	// A record from before the field existed still parses, with no origin.
	legacy := `{"type":"compaction","at":3000,"id":"c2","parentId":null,"summary":"s","message":{"id":"c2","role":"user","kind":"compaction","content":[{"type":"text","text":"x"}]},"kept":[{"id":"k2","at":3000,"message":{"id":"k2","role":"user","content":[{"type":"text","text":"y"}]}}]}`
	parsed, ok := ParseRecord([]byte(legacy))
	if !ok {
		t.Fatal("a compaction record without originId must still parse")
	}
	if got := parsed.(CompactionRecord).Kept[0].OriginID; got != "" {
		t.Fatalf("origin = %q, want none", got)
	}
}
