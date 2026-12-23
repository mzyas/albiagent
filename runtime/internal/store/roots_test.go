package store

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func userSays(id, text string) types.HistoryEvent {
	return types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{
		ID: id, At: 5, Message: types.Message{Role: "user", Content: []types.ContentPart{{Type: "text", Text: text}}},
	}}
}

func readSaved(t *testing.T, ss *SessionStore, id, ext string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(ss.Dir, id+"."+ext))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSeveralFoldersAreSavedWithTheSession(t *testing.T) {
	ss := NewSessionStore(t.TempDir())
	dir := t.TempDir()
	// Names are kept as they are, not worked out from the paths again.
	roots := []types.WorkspaceRoot{{Name: "api", Path: filepath.Join(dir, "api")}, {Name: "front", Path: filepath.Join(dir, "web")}}
	check := func(what string, meta SessionMeta) {
		t.Helper()
		if meta.Cwd != roots[0].Path || !slices.Equal(meta.Roots, roots) || !slices.Equal(meta.Workspace(), roots) {
			t.Errorf("%s: cwd %q, roots %+v", what, meta.Cwd, meta.Roots)
		}
	}
	reload := func(what, id string) LoadedSession {
		t.Helper()
		loaded, err := ss.Load(id)
		if err != nil || loaded.Skipped != 0 {
			t.Fatalf("%s: %v, %d skipped", what, err, loaded.Skipped)
		}
		check(what, loaded.Meta)
		return loaded
	}

	rec := ss.Record("p", "m", roots, RecordingOptions{WorkspaceMode: types.WorkspaceModeGeneral})
	rec.RecordEvent(userSays("a", "hi"))
	rec.Stop()
	created := reload("created", rec.ID)

	resumed, err := ss.Resume("p", "m", roots, created.Meta, 1, RecordingOptions{WorkspaceMode: types.WorkspaceModeCoding})
	if err != nil {
		t.Fatal(err)
	}
	resumed.Stop()
	upgraded := reload("upgraded", rec.ID)
	if upgraded.Meta.WorkspaceMode != types.WorkspaceModeCoding {
		t.Errorf("mode %q", upgraded.Meta.WorkspaceMode)
	}
	before := readSaved(t, ss, rec.ID, "jsonl")
	if resumed, err = ss.Resume("p", "m", roots, upgraded.Meta, 1, RecordingOptions{WorkspaceMode: types.WorkspaceModeCoding}); err != nil {
		t.Fatal(err)
	}
	resumed.Stop()
	if after := readSaved(t, ss, rec.ID, "jsonl"); after != before {
		t.Errorf("resuming in the same folders wrote to the file:\n%s", after)
	}

	late := ss.Record("p", "m", nil, RecordingOptions{})
	late.RecordEvent(userSays("a", "hi"))
	late.Flush() // the header is written, so the folders get a record of their own
	late.UpdateWorkspace(roots, types.WorkspaceModeGeneral)
	late.Stop()
	reload("attached later", late.ID)

	fork, err := ss.CreateFork("p", "m", roots, *created.Tree, types.ForkOrigin{SessionID: rec.ID, At: 1}, RecordingOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fork.Stop()
	reload("forked", fork.ID)

	if _, err := ss.Rename(rec.ID, "New title"); err != nil {
		t.Fatal(err)
	}
	list, err := ss.List(ListFilter{Folder: roots[1].Path})
	if err != nil || len(list) != 3 {
		t.Fatalf("listed %+v, %v", list, err)
	}
	for _, meta := range list {
		check("listed", meta)
	}
}

// --continue goes on with the latest session in the same folders: not one that works in others as well, or in fewer.
func TestLatestWorksInTheSameFolders(t *testing.T) {
	ss := NewSessionStore(t.TempDir())
	dir := t.TempDir()
	api, web := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	save := func(at int64, paths ...string) string {
		rec := ss.Record("p", "m", types.NameRoots(paths), RecordingOptions{})
		ev := userSays("a", "hi")
		ev.Node.At = at
		rec.RecordEvent(ev)
		rec.Stop()
		return rec.ID
	}
	both := save(9, api, web)
	if meta, err := ss.Latest([]string{api}); err != nil || meta != nil {
		t.Errorf("got %+v, %v; want none", meta, err)
	}
	alone := save(5, api)
	if meta, err := ss.Latest([]string{api}); err != nil || meta == nil || meta.ID != alone {
		t.Errorf("got %+v, %v; want %s", meta, err, alone)
	}
	if meta, err := ss.Latest([]string{web, api}); err != nil || meta == nil || meta.ID != both {
		t.Errorf("got %+v, %v; want %s", meta, err, both)
	}
	if meta, err := ss.Latest(nil); err != nil || meta != nil {
		t.Errorf("got %+v, %v; want none", meta, err)
	}
	none := save(1)
	if meta, err := ss.Latest(nil); err != nil || meta == nil || meta.ID != none {
		t.Errorf("got %+v, %v; want %s", meta, err, none)
	}
}

func TestOneFolderIsSavedAsBefore(t *testing.T) {
	ss := NewSessionStore(t.TempDir())
	dir := t.TempDir()
	rec := ss.Record("p", "m", nil, RecordingOptions{ID: "s"})
	rec.RecordEvent(userSays("a", "hi"))
	rec.Flush()
	rec.UpdateWorkspace(types.SingleRoot(dir), types.WorkspaceModeGeneral)
	rec.Stop()
	for _, ext := range []string{"jsonl", "json"} {
		if saved := readSaved(t, ss, "s", ext); strings.Contains(saved, "roots") || strings.Contains(saved, `"name"`) {
			t.Errorf("%s names the only folder:\n%s", ext, saved)
		}
	}
	loaded, err := ss.Load("s")
	if err != nil || loaded.Meta.Roots != nil || !slices.Equal(loaded.Meta.Workspace(), types.SingleRoot(dir)) {
		t.Errorf("loaded %+v, %v", loaded.Meta, err)
	}
}

// Going on in the first folder alone would give every path in the history another meaning, so it must not load at all.
func TestDamagedFoldersAreRefused(t *testing.T) {
	const good = `[{"name":"api","path":"/w/api"},{"name":"web","path":"/w/web"}]`
	header := func(roots string) string {
		return fmt.Sprintf(`{"type":"session","v":2,"id":"s","createdAt":1,"cwd":"/w/api","workspaceMode":"coding","roots":%s}`, roots)
	}
	record := func(cwd, mode, roots string) string {
		return fmt.Sprintf(`{"type":"workspace","at":2,"cwd":%q,"workspaceMode":%q,"roots":%s}`, cwd, mode, roots)
	}
	damaged := map[string]string{
		"not a list":        `"api"`,
		"empty":             `[]`,
		"one":               `[{"name":"api","path":"/w/api"}]`,
		"another first":     `[{"name":"web","path":"/w/web"},{"name":"api","path":"/w/api"}]`,
		"a name with parts": `[{"name":"api","path":"/w/api"},{"name":"../web","path":"/w/web"}]`,
		"a number":          `[{"name":"api","path":"/w/api"},{"name":"web","path":5}]`,
	}

	if _, err := ParseHeader(header(good), "s"); err != nil {
		t.Fatalf("good roots: %v", err)
	}
	if loaded := loadLines(t, record("/w/api", "general", good)); len(loaded.Meta.Roots) != 2 {
		t.Fatalf("good roots: %+v", loaded.Meta)
	}
	for what, roots := range damaged {
		if _, err := ParseHeader(header(roots), "s"); !IsCode(err, ErrCorrupt) {
			t.Errorf("header, %s: %v", what, err)
		}
		if _, err := writeSession(t, FormatVersion, record("/w/api", "general", roots)).Load("s"); !IsCode(err, ErrCorrupt) {
			t.Errorf("record, %s: %v", what, err)
		}
		meta := `{"id":"s","createdAt":1,"updatedAt":2,"cwd":"/w/api","title":"","provider":"","model":"","messageCount":0,"roots":` + roots + `}`
		if _, ok := ParseMeta([]byte(meta), "s"); ok {
			t.Errorf("metadata, %s: accepted", what)
		}
	}
	for what, line := range map[string]string{
		"without a cwd":  record("", "general", good),
		"mode none":      record("", "none", good),
		"unknown mode":   record("/w/api", "bogus", good),
		"mode of a type": `{"type":"workspace","at":2,"cwd":"/w/api","workspaceMode":5,"roots":` + good + `}`,
	} {
		if _, err := writeSession(t, FormatVersion, line).Load("s"); !IsCode(err, ErrCorrupt) {
			t.Errorf("record, %s: %v", what, err)
		}
	}
	// A later record does not repair it: the messages in between were about folders nobody knows.
	if _, err := writeSession(t, FormatVersion, record("/w/api", "general", `[]`), record("/w/api", "coding", good)).Load("s"); !IsCode(err, ErrCorrupt) {
		t.Errorf("a good record after a damaged one: %v", err)
	}
	// Without folders, an unusable workspace record is skipped and counted as it always was.
	if loaded := loadLines(t, `{"type":"workspace","at":2,"cwd":"/w/api","workspaceMode":"bogus"}`); loaded.Skipped != 1 {
		t.Errorf("%d records skipped", loaded.Skipped)
	}
}

func TestGoldenSessionWithSeveralFolders(t *testing.T) {
	const id = "20261223-090000-roots2"
	ss := NewSessionStore(goldenPath("sessions"))
	want := []types.WorkspaceRoot{{Name: "api", Path: "/tmp/albiagent-golden-a/api"}, {Name: "API-2", Path: "/tmp/albiagent-golden-b/API"}}
	loaded, err := ss.Load(id)
	if err != nil || loaded.Skipped != 0 || len(loaded.Messages) != 3 {
		t.Fatalf("loaded %+v, %v", loaded, err)
	}
	cached, ok := ParseMeta([]byte(readSaved(t, ss, id, "json")), id)
	if !ok {
		t.Fatal("the metadata file is not accepted")
	}
	for what, meta := range map[string]SessionMeta{"session": loaded.Meta, "metadata": cached} {
		if !slices.Equal(meta.Roots, want) || meta.Cwd != want[0].Path || meta.WorkspaceMode != types.WorkspaceModeCoding {
			t.Errorf("%s: %+v", what, meta)
		}
	}
	// What is written today is what the fixture holds.
	path := filepath.Join(t.TempDir(), "meta.json")
	if err := writeMetaDisk(path, cached); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != readSaved(t, ss, id, "json") {
		t.Errorf("the metadata file is written differently: %v\n%s", err, data)
	}
}
