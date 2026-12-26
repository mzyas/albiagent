// Package server implements Albiagent's loopback-only HTTP/SSE panel server,
// multi-session SessionManager, and read-only git/workspace views.
package server

import "github.com/mzyas/albiagent/runtime/internal/types"

// ChangeStatus classifies git working-tree and index status entries.
type ChangeStatus string

const (
	StatusModified   ChangeStatus = "modified"
	StatusAdded      ChangeStatus = "added"
	StatusDeleted    ChangeStatus = "deleted"
	StatusRenamed    ChangeStatus = "renamed"
	StatusUntracked  ChangeStatus = "untracked"
	StatusConflicted ChangeStatus = "conflicted"
)

// ChangedFile describes one changed file. Like every path the /workspace/* routes take and give, its paths are relative
// to the session's folder, or start with the name of a folder when the session has several.
type ChangedFile struct {
	Path     string       `json:"path"`
	From     string       `json:"from,omitempty"`
	Status   ChangeStatus `json:"status"`
	Staged   bool         `json:"staged"`
	Unstaged bool         `json:"unstaged"`
}

// Changes is the response payload of GET /workspace/changes: what changed in each folder of the session, in their order.
// There are none in a session without a workspace.
type Changes struct {
	Folders []FolderChanges `json:"folders"`
}

// FolderChanges is what git reports about one folder.
type FolderChanges struct {
	Name      string        `json:"name"`
	Git       bool          `json:"git"`
	Reason    string        `json:"reason,omitempty"` // why Git is false: "no-git" | "no-repo" | "failed"
	Branch    string        `json:"branch,omitempty"`
	Detached  *bool         `json:"detached,omitempty"`
	Files     []ChangedFile `json:"files"`
	Truncated bool          `json:"truncated"`
}

// FileDiff is the response payload of GET /workspace/diff.
type FileDiff struct {
	Path      string `json:"path"`
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated"`
}

// FileList is the response payload of GET /workspace/files.
type FileList struct {
	Files []string `json:"files"`
	Total int      `json:"total"`
}

// FilePreview is the response payload of GET /workspace/file.
type FilePreview struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Binary    bool   `json:"binary"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
}

// Folder is one folder of a FolderList. Name is what to show for it.
type Folder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// FolderList is the response payload of GET /folders: the folders inside Path, or, with an empty Path, the places to
// start looking from.
type FolderList struct {
	Path string `json:"path"`
	// Parent is empty at a drive or filesystem root, which can be listed but can't be a workspace.
	Parent    string   `json:"parent"`
	Folders   []Folder `json:"folders"`
	Truncated bool     `json:"truncated"`
}

// SessionSummary describes one live or disk-persisted session in GET /sessions.
type SessionSummary struct {
	ID            string                `json:"id"`
	Title         string                `json:"title"`
	Cwd           string                `json:"cwd"` // the first of Roots
	Roots         []types.WorkspaceRoot `json:"roots"`
	WorkspaceMode types.WorkspaceMode   `json:"workspaceMode"`
	ForkedFrom    *types.ForkOrigin     `json:"forkedFrom,omitempty"`
	ProjectID     string                `json:"projectId,omitempty"`
	Provider      string                `json:"provider"`
	Model         string                `json:"model"`
	CreatedAt     int64                 `json:"createdAt"`
	UpdatedAt     int64                 `json:"updatedAt"`
	MessageCount  int                   `json:"messageCount"`
	Live          bool                  `json:"live"`
	Status        string                `json:"status"` // "idle" | "running"
	Pending       int                   `json:"pending"`
}

// ProjectInfo describes one project. Which sessions are in it, they say themselves.
type ProjectInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Folders are absolute paths, the primary one first.
	Folders   []string `json:"folders"` // never null
	CreatedAt int64    `json:"createdAt"`
}

// SessionsResponse is the response payload of GET /sessions.
type SessionsResponse struct {
	Sessions []SessionSummary `json:"sessions"`
	// Projects are oldest first, and null on a server that keeps none.
	Projects   []ProjectInfo `json:"projects"`
	Workspaces []string      `json:"workspaces"`
	Primary    *string       `json:"primary"`
	CanCreate  bool          `json:"canCreate"`
	// DefaultFolders and DefaultWorkspaceMode are what POST /sessions uses when the request names neither.
	DefaultFolders       []string            `json:"defaultFolders"` // never null
	DefaultWorkspaceMode types.WorkspaceMode `json:"defaultWorkspaceMode"`
}

// CheckpointsResponse is the response payload of GET /checkpoints.
type CheckpointsResponse struct {
	HeadID      *string                `json:"headId"`
	Checkpoints []types.CheckpointInfo `json:"checkpoints"`
}

// TasksResponse is the response payload of GET /tasks.
type TasksResponse struct {
	Tasks []types.BackgroundTaskState `json:"tasks"`
}
