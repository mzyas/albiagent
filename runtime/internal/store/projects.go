package store

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"sync"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
)

// Project is a named set of folders that sessions work in together.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Folders are absolute paths. The first is the primary one: the cwd of a session that starts in the project.
	Folders   []string `json:"folders"`
	CreatedAt int64    `json:"createdAt"`
}

// Projects is all projects and the sessions in them.
type Projects struct {
	Projects []Project `json:"projects"` // oldest first
	// Sessions has the project id of each session that is in one, by session id. Some may no longer exist, or not be
	// saved yet.
	Sessions map[string]string `json:"sessions"`
}

// Index is the position of the project with that id, or -1.
func (p *Projects) Index(id string) int {
	return slices.IndexFunc(p.Projects, func(one Project) bool { return one.ID == id })
}

// Of finds the project that a session is in.
func (p *Projects) Of(sessionID string) (Project, bool) {
	i := p.Index(p.Sessions[sessionID])
	if i < 0 {
		return Project{}, false
	}
	return p.Projects[i], true
}

// Assign puts a session into a project, out of the one it was in, or into none if projectID is empty.
func (p *Projects) Assign(sessionID, projectID string) {
	if projectID == "" {
		delete(p.Sessions, sessionID)
		return
	}
	if p.Sessions == nil {
		p.Sessions = map[string]string{}
	}
	p.Sessions[sessionID] = projectID
}

// Remove takes out a project. Its sessions are in none then.
func (p *Projects) Remove(id string) {
	p.Projects = slices.DeleteFunc(p.Projects, func(one Project) bool { return one.ID == id })
	maps.DeleteFunc(p.Sessions, func(_, projectID string) bool { return projectID == id })
}

// ProjectStore keeps all projects in one file. That a session is in a project is noted here and not with the session,
// whose own file is only ever appended to and says nothing that the conversation does not depend on.
type ProjectStore struct {
	file string
	mu   sync.Mutex
}

// NewProjectStore constructs a store over file, which need not exist yet.
func NewProjectStore(file string) *ProjectStore {
	return &ProjectStore{file: file}
}

// Load returns the projects as they are on disk now: another program may have changed them.
func (s *ProjectStore) Load() (Projects, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read()
}

func (s *ProjectStore) read() (Projects, error) {
	data, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return Projects{}, nil
	}
	if err != nil {
		return Projects{}, NewError(ErrInvalid, "The projects can't be read.")
	}
	var all Projects
	if err := json.Unmarshal(data, &all); err != nil {
		return Projects{}, NewError(ErrCorrupt, "The projects can't be read: projects.json is damaged. Fix or remove it.")
	}
	return all, nil
}

// Update saves what change does to the projects. Nothing is written if it fails, or if they can't be read: a damaged
// file is left for the user to look at.
func (s *ProjectStore) Update(change func(*Projects) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.read()
	if err != nil {
		return err
	}
	if err := change(&all); err != nil {
		return err
	}
	data, err := fsutil.MarshalJSONIndentNoEscape(all, "", "  ")
	if err == nil {
		err = fsutil.WriteFileAtomic(s.file, data)
	}
	if err != nil {
		return NewError(ErrInvalid, "The projects could not be saved.")
	}
	return nil
}
