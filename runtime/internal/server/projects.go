package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// ProjectOptions is what the user decides about a project.
type ProjectOptions struct {
	// Name is that of the first folder if blank.
	Name string
	// Folders are absolute paths, the primary one first. There may be none: the project then only keeps sessions together.
	Folders []string
}

func projectInfo(p store.Project) ProjectInfo {
	return ProjectInfo{ID: p.ID, Name: p.Name, Folders: append([]string{}, p.Folders...), CreatedAt: p.CreatedAt}
}

// projects is all projects, or none where there are none to be had: a list of sessions is of use without them, and
// changing a project says what is wrong.
func (m *SessionManager) projects() store.Projects {
	if m.options.Projects == nil {
		return store.Projects{}
	}
	all, err := m.options.Projects.Load()
	if err != nil {
		return store.Projects{}
	}
	return all
}

// projectOf is the id of the project that a session is in, or "".
func (m *SessionManager) projectOf(sessionID string) string {
	all := m.projects()
	return all.Sessions[sessionID]
}

func (m *SessionManager) project(id string) (store.Project, error) {
	if m.options.Projects == nil {
		return store.Project{}, noProjects()
	}
	all, err := m.options.Projects.Load()
	if err != nil {
		return store.Project{}, toManagerError(err)
	}
	i := all.Index(id)
	if i < 0 {
		return store.Project{}, noSuchProject()
	}
	return all.Projects[i], nil
}

func noSuchProject() error {
	return &ManagerError{Code: ManagerErrNotFound, Message: "No such project."}
}

func noProjects() error {
	return &ManagerError{Code: ManagerErrUnsupported, Message: "This server keeps no projects."}
}

func (m *SessionManager) updateProjects(change func(*store.Projects) error) error {
	if m.options.Projects == nil {
		return noProjects()
	}
	if err := m.options.Projects.Update(change); err != nil {
		return toManagerError(err)
	}
	m.changed()
	return nil
}

// checkProject validates what the user decided. The folders have to be ones that a session could work in together.
// Those in had are not looked at again while nothing else changes, so that a project can still be renamed when one of
// its folders is gone.
func checkProject(opts ProjectOptions, had []string) (ProjectOptions, error) {
	name := store.NormalizeTitle(opts.Name)
	folders := opts.Folders
	if len(folders) > 0 && !slices.Equal(folders, had) {
		roots, err := CheckWorkspaces(folders)
		if err != nil {
			return ProjectOptions{}, err
		}
		folders = types.RootPaths(roots)
	}
	if name == "" && len(folders) > 0 {
		name = store.NormalizeTitle(filepath.Base(folders[0]))
	}
	if name == "" {
		return ProjectOptions{}, &ManagerError{Code: ManagerErrInvalid, Message: "Give the project a name."}
	}
	return ProjectOptions{Name: name, Folders: append([]string{}, folders...)}, nil
}

// CreateProject makes a project and moves the sessions at sessionIDs into it. The warnings are those of MoveSession.
func (m *SessionManager) CreateProject(ctx context.Context, opts ProjectOptions, sessionIDs []string) (ProjectInfo, []string, error) {
	done, err := m.admit()
	if err != nil {
		return ProjectInfo{}, nil, err
	}
	defer done()
	if opts, err = checkProject(opts, nil); err != nil {
		return ProjectInfo{}, nil, err
	}
	for _, id := range sessionIDs {
		if !m.exists(id) {
			return ProjectInfo{}, nil, &ManagerError{Code: ManagerErrNotFound, Message: "No session with that id."}
		}
	}
	p := store.Project{ID: store.NewSessionID(), Name: opts.Name, Folders: opts.Folders, CreatedAt: time.Now().UnixMilli()}
	err = m.updateProjects(func(all *store.Projects) error {
		all.Projects = append(all.Projects, p)
		for _, id := range sessionIDs {
			all.Assign(id, p.ID)
		}
		return nil
	})
	if err != nil {
		return ProjectInfo{}, nil, err
	}
	return projectInfo(p), m.shareFolders(ctx, p.ID), nil
}

// UpdateProject renames a project and replaces its folders. Its sessions get the folders that are new to them; the
// warnings say which did not. None of them loses a folder or gets another first one, because its history is about the
// files in those it has: that is only for sessions that start later.
func (m *SessionManager) UpdateProject(ctx context.Context, id string, opts ProjectOptions) (ProjectInfo, []string, error) {
	done, err := m.admit()
	if err != nil {
		return ProjectInfo{}, nil, err
	}
	defer done()
	old, err := m.project(id)
	if err != nil {
		return ProjectInfo{}, nil, err
	}
	if opts, err = checkProject(opts, old.Folders); err != nil {
		return ProjectInfo{}, nil, err
	}
	var saved store.Project
	err = m.updateProjects(func(all *store.Projects) error {
		i := all.Index(id)
		if i < 0 {
			return noSuchProject()
		}
		all.Projects[i].Name, all.Projects[i].Folders = opts.Name, opts.Folders
		saved = all.Projects[i]
		return nil
	})
	if err != nil {
		return ProjectInfo{}, nil, err
	}
	return projectInfo(saved), m.shareFolders(ctx, id), nil
}

// DeleteProject removes a project. Its sessions stay, as they are, in no project; so do the folders on disk.
func (m *SessionManager) DeleteProject(id string) error {
	done, err := m.admit()
	if err != nil {
		return err
	}
	defer done()
	return m.updateProjects(func(all *store.Projects) error {
		if all.Index(id) < 0 {
			return noSuchProject()
		}
		all.Remove(id)
		return nil
	})
}

// MoveSession puts a session into a project, out of the one it was in, or only out of that one if projectID is empty.
// It keeps the folders it has and gets those of the project as well; a warning says so if it could not get them all.
func (m *SessionManager) MoveSession(ctx context.Context, id, projectID string) ([]string, error) {
	done, err := m.admit()
	if err != nil {
		return nil, err
	}
	defer done()
	if !m.exists(id) {
		return nil, &ManagerError{Code: ManagerErrNotFound, Message: "No session with that id."}
	}
	if err := m.assignProject(id, projectID); err != nil {
		return nil, err
	}
	if ms := m.Get(id); ms != nil {
		return m.takeProjectFolders(ctx, ms), nil
	}
	return nil, nil
}

func (m *SessionManager) exists(id string) bool {
	return m.Get(id) != nil || m.options.Store != nil && m.options.Store.Has(id)
}

// assignProject notes that a session is in a project, or in none if projectID is empty. A session that is about to be
// added is assigned first, because add gives it the folders.
func (m *SessionManager) assignProject(id, projectID string) error {
	return m.updateProjects(func(all *store.Projects) error {
		if projectID != "" && all.Index(projectID) < 0 {
			return noSuchProject()
		}
		all.Assign(id, projectID)
		return nil
	})
}

// shareFolders is giveFolders for all live sessions of a project. The others get the folders when they are opened.
func (m *SessionManager) shareFolders(ctx context.Context, projectID string) []string {
	var warnings []string
	all := m.projects()
	for _, ms := range m.Sessions() {
		if p, ok := all.Of(ms.ID); ok && p.ID == projectID {
			warnings = append(warnings, m.giveFolders(ctx, ms, p)...)
		}
	}
	return warnings
}

// takeProjectFolders is giveFolders for whatever project a live session is in.
func (m *SessionManager) takeProjectFolders(ctx context.Context, ms *ManagedSession) []string {
	all := m.projects()
	p, ok := all.Of(ms.ID)
	if !ok {
		return nil
	}
	return m.giveFolders(ctx, ms, p)
}

// afterTurn gives a session what its project got while it was in a turn. Folders that it was offered before are not
// tried again after every turn: those it did not get, it still can't have.
func (m *SessionManager) afterTurn(ms *ManagedSession) {
	done, err := m.admit()
	if err != nil {
		return
	}
	defer done()
	all := m.projects()
	p, ok := all.Of(ms.ID)
	if !ok {
		return
	}
	m.mu.Lock()
	offered := slices.Equal(p.Folders, ms.offered)
	m.mu.Unlock()
	if !offered {
		m.giveFolders(context.Background(), ms, p)
	}
}

// giveFolders adds to a live session the folders of its project p that it does not work in yet. A session that is in a
// turn gets them after it, see afterTurn. The warnings are about folders that it can't have, such as one around a folder of
// its own.
func (m *SessionManager) giveFolders(ctx context.Context, ms *ManagedSession, p store.Project) []string {
	if ms.Session.Status() == "running" {
		return nil
	}
	had, mode := ms.Session.Roots(), ms.Session.WorkspaceMode()
	roots, problem := joinFolders(had, p.Folders)
	if len(roots) > len(had) {
		if mode == types.WorkspaceModeNone {
			// It has not been able to run commands, and nobody has said that it may.
			mode = types.WorkspaceModeGeneral
		}
		if err := m.setWorkspace(ctx, ms, roots, mode); errors.Is(err, core.ErrTurnRunning) {
			return nil
		} else if err != nil {
			problem = err
		}
	}
	m.mu.Lock()
	ms.offered = p.Folders
	m.mu.Unlock()
	if problem == nil {
		return nil
	}
	title := cmp.Or(m.summarize(ms, p.ID).Title, "New session")
	return []string{fmt.Sprintf("“%s” did not get every folder of the project “%s”. %v", title, p.Name, problem)}
}

// joinFolders is roots and after them those of more that are not in it and can be worked in together with the rest.
// The error is about the first that can't.
func joinFolders(roots []types.WorkspaceRoot, more []string) ([]types.WorkspaceRoot, error) {
	paths := types.RootPaths(roots)
	missing := slices.DeleteFunc(slices.Clone(more), func(folder string) bool { return fsutil.ContainsDir(paths, folder) })
	if len(missing) == 0 {
		return roots, nil
	}
	with := func(folders ...string) ([]types.WorkspaceRoot, error) {
		all := append(slices.Clone(paths), folders...)
		if len(roots) == 0 {
			return CheckWorkspaces(all)
		}
		return extendWorkspaces(roots, all)
	}
	joined, problem := with(missing...)
	if problem == nil {
		return joined, nil
	}
	// Not all of them. Those that can be had are found one by one.
	joined, problem = roots, nil
	for _, folder := range missing {
		if next, err := with(folder); err == nil {
			joined, paths = next, append(paths, folder)
		} else if problem == nil {
			problem = err
		}
	}
	return joined, problem
}

// handleProjects serves POST /projects, which makes a project, and POST and DELETE /projects/:id. Which projects there
// are is part of GET /sessions.
func (s *PanelServer) handleProjects(w http.ResponseWriter, r *http.Request, escapedPath string) {
	rawID, one := strings.CutPrefix(escapedPath, "/projects/")
	id, err := url.PathUnescape(rawID)
	if !one {
		id = ""
	}
	switch {
	case one && (err != nil || id == "" || strings.Contains(rawID, "/")):
		replyJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case one && r.Method == http.MethodDelete:
		if err := s.manager.DeleteProject(id); err != nil {
			replyManagerErr(w, err)
			return
		}
		replyJSON(w, http.StatusOK, map[string]any{})
	case r.Method == http.MethodPost:
		s.saveProject(w, r, id)
	default:
		replyJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

// saveProject changes the project with id, or makes one if id is empty.
func (s *PanelServer) saveProject(w http.ResponseWriter, r *http.Request, id string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	opts, sessions, err := projectRequest(body)
	if err != nil {
		replyManagerErr(w, err)
		return
	}
	var project ProjectInfo
	var warnings []string
	if id == "" {
		project, warnings, err = s.manager.CreateProject(r.Context(), opts, sessions)
	} else {
		project, warnings, err = s.manager.UpdateProject(r.Context(), id, opts)
	}
	if err != nil {
		replyManagerErr(w, err)
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"project": project, "warnings": append([]string{}, warnings...)})
}

func projectRequest(body map[string]any) (opts ProjectOptions, sessions []string, err error) {
	if opts.Name, err = optionalString(body, "name"); err != nil {
		return opts, nil, err
	}
	if opts.Folders, err = textList(body, "folders"); err != nil {
		return opts, nil, err
	}
	sessions, err = textList(body, "sessions")
	return opts, sessions, err
}
