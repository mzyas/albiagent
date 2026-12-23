// Package snapshot captures workspace filesystem checkpoints outside user repositories
// (via isolated Git shadow object databases, falling back to file pre-image backups in non-Git directories).
package snapshot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// DefaultMaxUntrackedFileBytes skips copying huge single untracked files into snapshot storage (20 MB).
const DefaultMaxUntrackedFileBytes int64 = 20 * 1024 * 1024

// FileChangeAction describes a workspace disk operation required to restore a snapshot.
type FileChangeAction string

const (
	ActionRestore  FileChangeAction = "restore"
	ActionRecreate FileChangeAction = "recreate"
	ActionDelete   FileChangeAction = "delete"
)

// FileDiffEntry represents a single workspace-relative file change for rollback preview or result.
type FileDiffEntry struct {
	Path   string           `json:"path"`
	Action FileChangeAction `json:"action"`
}

// SnapshotMeta records one captured workspace state tied to a conversation node or pre-rollback point.
type SnapshotMeta struct {
	ID       string                    `json:"id"`
	NodeID   string                    `json:"nodeId"`
	Phase    string                    `json:"phase"` // "before_turn" | "after_turn" | "pre_rollback"
	At       int64                     `json:"at"`
	Cwd      string                    `json:"cwd"`
	Backend  types.SnapshotBackendKind `json:"backend"`
	TreeHash string                    `json:"treeHash,omitempty"`
	OpIndex  int                       `json:"opIndex,omitempty"`
	Partial  bool                      `json:"partial,omitempty"`
	Warnings []string                  `json:"warnings,omitempty"`
}

// RestoreResult summarizes a workspace restore operation and its safety undo snapshot.
type RestoreResult struct {
	UndoSnapshotID string          `json:"undoSnapshotId"`
	RestoredFiles  []FileDiffEntry `json:"restoredFiles"`
	Warnings       []string        `json:"warnings,omitempty"`
}

// ManagerOptions configures a session snapshot Manager.
type ManagerOptions struct {
	Dir          string
	SessionID    string
	MaxFileBytes int64
}

type manifestDisk struct {
	V         int            `json:"v"`
	Snapshots []SnapshotMeta `json:"snapshots"`
}

type backend interface {
	Kind() types.SnapshotBackendKind
	CaptureBeforeTurn(ctx context.Context) (treeHash string, opIndex int, partial bool, warnings []string, err error)
	CaptureAfterTurn(ctx context.Context, sinceOp int) (treeHash string, opIndex int, partial bool, warnings []string, err error)
	Diff(ctx context.Context, snap SnapshotMeta) ([]FileDiffEntry, []string, error)
	Restore(ctx context.Context, snap SnapshotMeta) (undoTree string, undoOp int, files []FileDiffEntry, warnings []string, err error)
}

// Manager coordinates workspace snapshot capture and restoration for a single Session.
type Manager struct {
	dir          string
	sessionID    string
	maxFileBytes int64

	mu        sync.Mutex
	loaded    bool
	snapshots []SnapshotMeta
	byNode    map[string][]SnapshotMeta
	backends  map[string]backend // keyed by cleaned cwd
}

// NewManager creates a snapshot Manager storing session snapshots under opts.Dir/<sessionID>.
func NewManager(opts ManagerOptions) *Manager {
	maxBytes := opts.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxUntrackedFileBytes
	}
	return &Manager{
		dir:          opts.Dir,
		sessionID:    opts.SessionID,
		maxFileBytes: maxBytes,
		byNode:       make(map[string][]SnapshotMeta),
		backends:     make(map[string]backend),
	}
}

func (m *Manager) sessionDir() string {
	return filepath.Join(m.dir, m.sessionID)
}

func (m *Manager) manifestPath() string {
	return filepath.Join(m.sessionDir(), "manifest.json")
}

// CleanupSession removes persisted snapshot data when a session is deleted.
func CleanupSession(snapshotsDir, sessionID string) error {
	if strings.TrimSpace(snapshotsDir) == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	target := filepath.Join(snapshotsDir, sessionID)
	err := os.RemoveAll(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *Manager) ensureLoadedLocked() {
	if m.loaded || strings.TrimSpace(m.dir) == "" || strings.TrimSpace(m.sessionID) == "" {
		m.loaded = true
		return
	}
	m.loaded = true
	data, err := os.ReadFile(m.manifestPath())
	if err != nil {
		return
	}
	var disk manifestDisk
	if err := json.Unmarshal(data, &disk); err != nil {
		return
	}
	m.snapshots = disk.Snapshots
	m.rebuildIndexLocked()
}

func (m *Manager) rebuildIndexLocked() {
	m.byNode = make(map[string][]SnapshotMeta, len(m.snapshots))
	for _, s := range m.snapshots {
		if s.NodeID != "" {
			m.byNode[s.NodeID] = append(m.byNode[s.NodeID], s)
		}
	}
}

func (m *Manager) persistLocked() error {
	if strings.TrimSpace(m.dir) == "" || strings.TrimSpace(m.sessionID) == "" {
		return nil
	}
	encoded, err := fsutil.MarshalJSONIndentNoEscape(manifestDisk{V: 1, Snapshots: m.snapshots}, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(m.manifestPath(), encoded)
}

func (m *Manager) resolveBackend(ctx context.Context, cwd string) (backend, string, error) {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return nil, "", nil
	}
	absCwd, err := filepath.Abs(trimmed)
	if err != nil {
		absCwd = filepath.Clean(trimmed)
	}
	m.mu.Lock()
	if b, ok := m.backends[absCwd]; ok {
		m.mu.Unlock()
		return b, absCwd, nil
	}
	m.mu.Unlock()

	var chosen backend
	if gitBe, ok := newGitShadowBackend(ctx, absCwd, m.sessionDir(), m.maxFileBytes); ok {
		chosen = gitBe
	} else {
		chosen = newFileBackupBackend(absCwd, m.sessionDir(), m.maxFileBytes)
	}

	m.mu.Lock()
	if existing, ok := m.backends[absCwd]; ok {
		m.mu.Unlock()
		return existing, absCwd, nil
	}
	m.backends[absCwd] = chosen
	m.mu.Unlock()
	return chosen, absCwd, nil
}

// CaptureBeforeTurn records a workspace baseline snapshot associated with userNodeID.
func (m *Manager) CaptureBeforeTurn(ctx context.Context, cwd, userNodeID string) (SnapshotMeta, error) {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(userNodeID) == "" {
		return SnapshotMeta{}, nil
	}
	be, absCwd, err := m.resolveBackend(ctx, cwd)
	if err != nil || be == nil {
		return SnapshotMeta{}, err
	}
	treeHash, opIdx, partial, warnings, err := be.CaptureBeforeTurn(ctx)
	if err != nil {
		return SnapshotMeta{}, err
	}
	meta := SnapshotMeta{
		ID:       newSnapshotID(),
		NodeID:   userNodeID,
		Phase:    "before_turn",
		At:       time.Now().UnixMilli(),
		Cwd:      absCwd,
		Backend:  be.Kind(),
		TreeHash: treeHash,
		OpIndex:  opIdx,
		Partial:  partial,
		Warnings: slices.Clone(warnings),
	}
	return m.appendSnapshot(meta)
}

// CaptureAfterTurn records a post-turn workspace snapshot after side-effecting tools run.
func (m *Manager) CaptureAfterTurn(ctx context.Context, cwd, headNodeID string) (SnapshotMeta, error) {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(headNodeID) == "" {
		return SnapshotMeta{}, nil
	}
	be, absCwd, err := m.resolveBackend(ctx, cwd)
	if err != nil || be == nil {
		return SnapshotMeta{}, err
	}

	m.mu.Lock()
	m.ensureLoadedLocked()
	sinceOp := 0
	for _, s := range slices.Backward(m.snapshots) {
		if s.Phase == "before_turn" {
			sinceOp = s.OpIndex
			break
		}
	}
	m.mu.Unlock()

	treeHash, opIdx, partial, warnings, err := be.CaptureAfterTurn(ctx, sinceOp)
	if err != nil {
		return SnapshotMeta{}, err
	}
	meta := SnapshotMeta{
		ID:       newSnapshotID(),
		NodeID:   headNodeID,
		Phase:    "after_turn",
		At:       time.Now().UnixMilli(),
		Cwd:      absCwd,
		Backend:  be.Kind(),
		TreeHash: treeHash,
		OpIndex:  opIdx,
		Partial:  partial,
		Warnings: slices.Clone(warnings),
	}
	return m.appendSnapshot(meta)
}

func (m *Manager) appendSnapshot(meta SnapshotMeta) (SnapshotMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()
	m.snapshots = append(m.snapshots, meta)
	m.rebuildIndexLocked()
	if err := m.persistLocked(); err != nil {
		return meta, err
	}
	return meta, nil
}

// RecordWriteBefore records the pre-image of relPath before write_file or edit_file mutates it
// when running under FileBackupBackend.
func (m *Manager) RecordWriteBefore(ctx context.Context, cwd, relPath string) error {
	be, _, err := m.resolveBackend(ctx, cwd)
	if err != nil || be == nil {
		return err
	}
	if fb, ok := be.(*fileBackupBackend); ok {
		return fb.RecordWriteBefore(relPath)
	}
	return nil
}

// RecordWriteAfter records post-write file state when running under FileBackupBackend.
func (m *Manager) RecordWriteAfter(ctx context.Context, cwd, relPath string) error {
	be, _, err := m.resolveBackend(ctx, cwd)
	if err != nil || be == nil {
		return err
	}
	if fb, ok := be.(*fileBackupBackend); ok {
		return fb.RecordWriteAfter(relPath)
	}
	return nil
}

// MarkExecUntracked flags partial coverage when run_command executes in a non-Git workspace.
func (m *Manager) MarkExecUntracked(ctx context.Context, cwd, command string) error {
	be, _, err := m.resolveBackend(ctx, cwd)
	if err != nil || be == nil {
		return err
	}
	if fb, ok := be.(*fileBackupBackend); ok {
		return fb.MarkExecUntracked(command)
	}
	return nil
}

// SnapshotsByNode returns the primary snapshot metadata indexed by NodeID.
func (m *Manager) SnapshotsByNode() map[string]SnapshotMeta {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()
	out := make(map[string]SnapshotMeta, len(m.byNode))
	for nodeID, list := range m.byNode {
		if len(list) == 0 {
			continue
		}
		// Prefer before_turn for user nodes and after_turn otherwise.
		chosen := list[len(list)-1]
		out[nodeID] = chosen
	}
	return maps.Clone(out)
}

// LookupByID returns snapshot metadata matching a snapshot ID.
func (m *Manager) LookupByID(id string) (SnapshotMeta, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()
	for _, s := range m.snapshots {
		if s.ID == id {
			return s, true
		}
	}
	return SnapshotMeta{}, false
}

// LookupForRollback selects the appropriate workspace snapshot for targetNodeID + mode
// by walking the branch ancestry backward when a pure-chat node had no side-effecting turn of its own.
func (m *Manager) LookupForRollback(branchNodeIDs []string, targetNodeID string, mode types.RollbackMode) (SnapshotMeta, bool) {
	return m.LookupForRollbackWith(branchNodeIDs, targetNodeID, mode, nil)
}

// LookupForRollbackWith is LookupForRollback for a branch some of whose nodes are copies. origin gives the id of
// the node a copy was made from (or "" for one that is not a copy); snapshots taken before the copy was made are
// filed under that id, those taken after it under the copy's own.
func (m *Manager) LookupForRollbackWith(branchNodeIDs []string, targetNodeID string, mode types.RollbackMode, origin func(nodeID string) string) (SnapshotMeta, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()

	findPhase := func(nodeID, wantPhase string) (SnapshotMeta, bool) {
		ids := []string{nodeID}
		if origin != nil {
			if o := origin(nodeID); o != "" && o != nodeID {
				ids = append(ids, o)
			}
		}
		for _, id := range ids {
			for _, s := range slices.Backward(m.byNode[id]) {
				if s.Phase == wantPhase {
					return s, true
				}
			}
		}
		return SnapshotMeta{}, false
	}

	if targetNodeID == "" {
		// Rolling back to empty root means restoring before the very first node in the branch.
		for _, nid := range branchNodeIDs {
			if s, ok := findPhase(nid, "before_turn"); ok {
				return s, true
			}
		}
		if len(m.snapshots) > 0 {
			return m.snapshots[0], true
		}
		return SnapshotMeta{}, false
	}

	if mode == types.RollbackBefore {
		if s, ok := findPhase(targetNodeID, "before_turn"); ok {
			return s, true
		}
		// Fallback: use after_turn of immediate ancestor in branchNodeIDs if available.
		idx := slices.Index(branchNodeIDs, targetNodeID)
		for i := idx - 1; i >= 0; i-- {
			if s, ok := findPhase(branchNodeIDs[i], "after_turn"); ok {
				return s, true
			}
			if s, ok := findPhase(branchNodeIDs[i], "before_turn"); ok {
				return s, true
			}
		}
		return SnapshotMeta{}, false
	}

	// RollbackAfter: exact after_turn on target node, or walk backward to nearest after_turn / before_turn.
	if s, ok := findPhase(targetNodeID, "after_turn"); ok {
		return s, true
	}
	idx := slices.Index(branchNodeIDs, targetNodeID)
	if idx < 0 {
		idx = len(branchNodeIDs) - 1
	}
	for i := idx; i >= 0; i-- {
		if s, ok := findPhase(branchNodeIDs[i], "after_turn"); ok {
			return s, true
		}
		if s, ok := findPhase(branchNodeIDs[i], "before_turn"); ok {
			return s, true
		}
	}
	return SnapshotMeta{}, false
}

// backendFor returns the backend that can put snap's files back into cwd. A snapshot only fits the folder it was taken
// in: anywhere else, restoring it would overwrite and delete files it knows nothing about.
func (m *Manager) backendFor(ctx context.Context, cwd string, snap SnapshotMeta) (backend, string, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return nil, "", errors.New("Workspace is not attached.")
	}
	if !fsutil.SameDir(snap.Cwd, cwd) {
		return nil, "", fmt.Errorf("This snapshot was taken in another folder (%s), so its files can't be restored here. The conversation can still be rolled back on its own.", snap.Cwd)
	}
	be, absCwd, err := m.resolveBackend(ctx, cwd)
	if err != nil {
		return nil, "", err
	}
	if be.Kind() != snap.Backend {
		return nil, "", fmt.Errorf("Snapshot backend mismatch (%s vs %s).", snap.Backend, be.Kind())
	}
	return be, absCwd, nil
}

// PreviewRestore computes the exact file changes required to restore snap without modifying disk.
func (m *Manager) PreviewRestore(ctx context.Context, cwd string, snap SnapshotMeta) ([]FileDiffEntry, []string, error) {
	be, _, err := m.backendFor(ctx, cwd, snap)
	if err != nil {
		return nil, nil, err
	}
	return be.Diff(ctx, snap)
}

// Restore saves a safety pre_rollback undo snapshot and applies target snap onto cwd.
func (m *Manager) Restore(ctx context.Context, cwd string, snap SnapshotMeta) (RestoreResult, error) {
	be, absCwd, err := m.backendFor(ctx, cwd, snap)
	if err != nil {
		return RestoreResult{}, err
	}
	undoTree, undoOp, files, warnings, err := be.Restore(ctx, snap)
	if err != nil {
		return RestoreResult{}, err
	}
	undoMeta := SnapshotMeta{
		ID:       newSnapshotID(),
		NodeID:   snap.NodeID,
		Phase:    "pre_rollback",
		At:       time.Now().UnixMilli(),
		Cwd:      absCwd,
		Backend:  be.Kind(),
		TreeHash: undoTree,
		OpIndex:  undoOp,
		Warnings: slices.Clone(warnings),
	}
	if _, err := m.appendSnapshot(undoMeta); err != nil {
		return RestoreResult{}, err
	}
	return RestoreResult{
		UndoSnapshotID: undoMeta.ID,
		RestoredFiles:  files,
		Warnings:       warnings,
	}, nil
}

func newSnapshotID() string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return "snap_" + time.Now().UTC().Format("20060102150405") + "_" + hex.EncodeToString(rnd[:])
}
