package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectStoreKeepsWhatItCannotRead(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cfg", "projects.json")
	s := NewProjectStore(file)
	if projects, err := s.Load(); err != nil || len(projects.Projects) != 0 {
		t.Fatalf("without a file: %+v, %v", projects, err)
	}
	add := func(all *Projects) error {
		all.Projects = append(all.Projects, Project{ID: "p1", Name: "<App>", Folders: []string{"/a"}})
		all.Assign("s1", "p1")
		return nil
	}
	if err := s.Update(add); err != nil {
		t.Fatal(err)
	}
	projects, err := NewProjectStore(file).Load()
	if err != nil || len(projects.Projects) != 1 || projects.Projects[0].Name != "<App>" {
		t.Fatalf("read again: %+v, %v", projects, err)
	}
	if p, ok := projects.Of("s1"); !ok || p.ID != "p1" {
		t.Errorf("the project of s1 is %+v", p)
	}
	if _, ok := projects.Of("s2"); ok {
		t.Error("s2 is in a project")
	}

	projects.Remove("p1")
	if _, ok := projects.Of("s1"); ok || len(projects.Sessions) != 0 {
		t.Errorf("after the project was removed: %+v", projects)
	}

	refused := errors.New("no")
	if err := s.Update(func(all *Projects) error { all.Remove("p1"); return refused }); !errors.Is(err, refused) {
		t.Errorf("a refused change: %v", err)
	}
	if projects, _ := s.Load(); len(projects.Projects) != 1 {
		t.Errorf("a refused change was saved: %+v", projects)
	}

	if err := os.WriteFile(file, []byte(`{"projects": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(add); !IsCode(err, ErrCorrupt) {
		t.Errorf("a damaged file: %v", err)
	}
	if raw, _ := os.ReadFile(file); string(raw) != `{"projects": [` {
		t.Errorf("a damaged file was replaced by %q", raw)
	}
}
