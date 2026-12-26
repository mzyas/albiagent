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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/tools"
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

// Changes are what restoring a snapshot changes, or would change.
type Changes struct {
	Files []FileDiffEntry
	// Partial reports that some files can't be restored, or were changed without having been saved. Only the backend
	// knows: a warning alone doesn't mean it.
	Partial  bool
	Warnings []string
}

// SnapshotMeta records one captured workspace state tied to a conversation node or pre-rollback point.
type SnapshotMeta struct {
	ID     string `json:"id"`
	NodeID string `json:"nodeId"`
	Phase  string `json:"phase"` // "before_turn" | "after_turn" | "pre_rollback"
	At     int64  `json:"at"`
	// Folders are all the folders the session had, in its order. A snapshot of only some of them is never kept. Folders
	// added to the session later come after these.
	Folders []FolderState `json:"folders"`
}

// FolderState is what a snapshot knows about one folder.
type FolderState struct {
	types.WorkspaceRoot
	Backend  types.SnapshotBackendKind `json:"backend"`
	TreeHash string                    `json:"treeHash,omitempty"`
	OpIndex  int                       `json:"opIndex,omitempty"`
	Partial  bool                      `json:"partial,omitempty"`
	Warnings []string                  `json:"warnings,omitempty"`
}

// Backend is how the files were saved. If that differs between the folders it is the file backup, which covers less.
func (s SnapshotMeta) Backend() types.SnapshotBackendKind {
	var kind types.SnapshotBackendKind
	for _, f := range s.Folders {
		if kind != types.SnapshotBackendFile {
			kind = f.Backend
		}
	}
	return kind
}

// Partial reports whether some changes to the files can't be rolled back.
func (s SnapshotMeta) Partial() bool {
	return slices.ContainsFunc(s.Folders, func(f FolderState) bool { return f.Partial })
}

// Warnings are those of all folders.
func (s SnapshotMeta) Warnings() []string {
	var out []string
	for _, f := range s.Folders {
		for _, text := range f.Warnings {
			out = append(out, about(len(s.Folders), f.WorkspaceRoot)+text)
		}
	}
	return out
}

// about is what a message about root starts with. The only folder of a session is never named.
func about(folders int, root types.WorkspaceRoot) string {
	if folders < 2 {
		return ""
	}
	return root.Name + ": "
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

// manifestVersion is of the manifest and of the folders beside it, each named by the position of the workspace folder
// whose files it holds. Snapshots of another version are not used.
const manifestVersion = 2

type manifestDisk struct {
	V         int            `json:"v"`
	Snapshots []SnapshotMeta `json:"snapshots"`
}

type backend interface {
	Kind() types.SnapshotBackendKind
	// Capture saves the folder as it is now. Given an earlier state, it also says which changes since then it missed.
	Capture(ctx context.Context, since *FolderState) (FolderState, error)
	// Diff lists what Restore would change.
	Diff(ctx context.Context, target FolderState) (Changes, error)
	// Restore makes the folder, which has just been captured as now, what it was in target. If it fails, restoring now
	// undoes what it did.
	Restore(ctx context.Context, now, target FolderState) (Changes, error)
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
	// backends are by the position of the folder, which also says where its files are saved: a session only ever gets
	// more folders at the end, and every other name for one could clash with that of another.
	backends map[int]backend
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
		backends:     make(map[int]backend),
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
	if err := json.Unmarshal(data, &disk); err != nil || disk.V != manifestVersion {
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
	encoded, err := fsutil.MarshalJSONIndentNoEscape(manifestDisk{V: manifestVersion, Snapshots: m.snapshots}, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(m.manifestPath(), encoded)
}

// resolveBackend returns the backend of the folder at pos in the session's folders. Which kind it is gets decided once.
func (m *Manager) resolveBackend(ctx context.Context, pos int, path string) backend {
	m.mu.Lock()
	be, ok := m.backends[pos]
	m.mu.Unlock()
	if ok {
		return be
	}

	store := filepath.Join(m.sessionDir(), strconv.Itoa(pos))
	if gitBe, ok := newGitShadowBackend(ctx, path, store, m.maxFileBytes); ok {
		be = gitBe
	} else {
		be = newFileBackupBackend(path, store, m.maxFileBytes)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.backends[pos]; ok {
		return existing
	}
	m.backends[pos] = be
	return be
}

// eachFolder runs do for all folders at once and returns the first error in their order.
func eachFolder(roots []types.WorkspaceRoot, do func(i int, root types.WorkspaceRoot) error) error {
	errs := make([]error, len(roots))
	var wg sync.WaitGroup
	for i, root := range roots {
		wg.Go(func() { errs[i] = do(i, root) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("%s%w", about(len(roots), roots[i]), err)
		}
	}
	return nil
}

// CaptureBeforeTurn records a workspace baseline snapshot associated with userNodeID.
func (m *Manager) CaptureBeforeTurn(ctx context.Context, roots []types.WorkspaceRoot, userNodeID string) (SnapshotMeta, error) {
	if len(roots) == 0 || strings.TrimSpace(userNodeID) == "" {
		return SnapshotMeta{}, nil
	}
	return m.capture(ctx, roots, userNodeID, "before_turn", nil)
}

// CaptureAfterTurn records a post-turn workspace snapshot after side-effecting tools run.
func (m *Manager) CaptureAfterTurn(ctx context.Context, roots []types.WorkspaceRoot, headNodeID string) (SnapshotMeta, error) {
	if len(roots) == 0 || strings.TrimSpace(headNodeID) == "" {
		return SnapshotMeta{}, nil
	}
	m.mu.Lock()
	m.ensureLoadedLocked()
	before := make([]FolderState, len(roots)) // without a snapshot, from the start
	for _, s := range slices.Backward(m.snapshots) {
		if s.Phase == "before_turn" && len(s.Folders) == len(roots) {
			before = s.Folders
			break
		}
	}
	m.mu.Unlock()
	return m.capture(ctx, roots, headNodeID, "after_turn", before)
}

// capture saves a snapshot of all folders, or of none. It warns about the changes since before, if given, that were
// missed.
func (m *Manager) capture(ctx context.Context, roots []types.WorkspaceRoot, nodeID, phase string, before []FolderState) (SnapshotMeta, error) {
	folders := make([]FolderState, len(roots))
	err := eachFolder(roots, func(i int, root types.WorkspaceRoot) error {
		var since *FolderState
		if before != nil {
			since = &before[i]
		}
		be := m.resolveBackend(ctx, i, root.Path)
		state, err := be.Capture(ctx, since)
		state.WorkspaceRoot, state.Backend = root, be.Kind()
		folders[i] = state
		return err
	})
	if err != nil {
		return SnapshotMeta{}, err
	}
	meta := SnapshotMeta{
		ID:      newSnapshotID(),
		NodeID:  nodeID,
		Phase:   phase,
		At:      time.Now().UnixMilli(),
		Folders: folders,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked()
	m.snapshots = append(m.snapshots, meta)
	m.rebuildIndexLocked()
	return meta, m.persistLocked()
}

// RecordWriteBefore saves the file that write_file or edit_file is about to change, if its folder has a file backup.
// path is as the tool was given it.
func (m *Manager) RecordWriteBefore(ctx context.Context, roots []types.WorkspaceRoot, path string) error {
	if fb, file := m.fileBackupOf(ctx, roots, path); fb != nil {
		return fb.RecordWriteBefore(file.Abs, file.Rel)
	}
	return nil
}

// RecordWriteAfter records that the tool has changed the file.
func (m *Manager) RecordWriteAfter(ctx context.Context, roots []types.WorkspaceRoot, path string) error {
	if fb, file := m.fileBackupOf(ctx, roots, path); fb != nil {
		return fb.RecordWriteAfter(file.Abs, file.Rel)
	}
	return nil
}

// fileBackupOf finds the file a tool means by path, and the backup of its folder. It is nil if git takes care of that
// folder, or if there is nothing to save: the tool refuses the path as well, or the file is git's own.
func (m *Manager) fileBackupOf(ctx context.Context, roots []types.WorkspaceRoot, path string) (*fileBackupBackend, tools.WorkspacePath) {
	file, err := tools.ResolveWorkspacePath(roots, path)
	if err != nil || isGitData(file.Rel) {
		return nil, file
	}
	fb, _ := m.resolveBackend(ctx, slices.Index(roots, file.Root), file.Root.Path).(*fileBackupBackend)
	return fb, file
}

// MarkExecUntracked flags partial coverage when run_command executes. Whichever folder it ran in, it may have changed
// files in any of them, and only git finds out which.
func (m *Manager) MarkExecUntracked(ctx context.Context, roots []types.WorkspaceRoot, command string) error {
	return eachFolder(roots, func(i int, root types.WorkspaceRoot) error {
		if fb, ok := m.resolveBackend(ctx, i, root.Path).(*fileBackupBackend); ok {
			return fb.MarkExecUntracked(command)
		}
		return nil
	})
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

// backendsFor returns the backends that can put snap's files back into roots, one for each folder of snap. A snapshot
// only fits the folders it was taken in: anywhere else, restoring it would overwrite and delete files it knows nothing
// about. Those must be the first of roots; the session may have been given more since, which are left alone.
func (m *Manager) backendsFor(ctx context.Context, roots []types.WorkspaceRoot, snap SnapshotMeta) ([]backend, error) {
	if len(roots) == 0 {
		return nil, errors.New("Workspace is not attached.")
	}
	if len(snap.Folders) == 0 || len(snap.Folders) > len(roots) {
		return nil, otherFolders(snap.Folders)
	}
	taken := roots[:len(snap.Folders)]
	if !slices.EqualFunc(snap.Folders, taken, func(was FolderState, is types.WorkspaceRoot) bool { return fsutil.SameDir(was.Path, is.Path) }) {
		return nil, otherFolders(snap.Folders)
	}
	backends := make([]backend, len(taken))
	err := eachFolder(taken, func(i int, root types.WorkspaceRoot) error {
		backends[i] = m.resolveBackend(ctx, i, root.Path)
		if was, is := snap.Folders[i].Backend, backends[i].Kind(); was != is {
			return fmt.Errorf("Snapshot backend mismatch (%s vs %s).", was, is)
		}
		return nil
	})
	return backends, err
}

func otherFolders(taken []FolderState) error {
	where := "another folder"
	paths := make([]string, len(taken))
	for i, f := range taken {
		paths[i] = f.Path
	}
	if len(paths) > 1 {
		where = "other folders"
	}
	return fmt.Errorf("This snapshot was taken in %s (%s), so its files can't be restored here. The conversation can still be rolled back on its own.", where, strings.Join(paths, ", "))
}

// together combines the changes to the folders of a snapshot, which are the first of roots, with the paths the tools give
// the files. It warns about the other folders: what was done in them since they were added stays.
func together(roots []types.WorkspaceRoot, folders []Changes) Changes {
	var all Changes
	for i, c := range folders {
		for _, f := range c.Files {
			f.Path = tools.WorkspacePath{Root: roots[i], Rel: f.Path}.ShownIn(roots)
			all.Files = append(all.Files, f)
		}
		for _, text := range c.Warnings {
			all.Warnings = append(all.Warnings, about(len(roots), roots[i])+text)
		}
		all.Partial = all.Partial || c.Partial
	}
	if later := roots[len(folders):]; len(later) > 0 {
		all.Partial = true
		all.Warnings = append(all.Warnings, fmt.Sprintf("Added to the session after this checkpoint, so the files in it stay as they are: %s.", types.RootNames(later)))
	}
	return all
}

// PreviewRestore computes the exact file changes required to restore snap without modifying disk.
func (m *Manager) PreviewRestore(ctx context.Context, roots []types.WorkspaceRoot, snap SnapshotMeta) (Changes, error) {
	backends, err := m.backendsFor(ctx, roots, snap)
	if err != nil {
		return Changes{}, err
	}
	changes := make([]Changes, len(backends))
	err = eachFolder(roots[:len(backends)], func(i int, _ types.WorkspaceRoot) (err error) {
		changes[i], err = backends[i].Diff(ctx, snap.Folders[i])
		return err
	})
	if err != nil {
		return Changes{}, err
	}
	return together(roots, changes), nil
}

// Restore makes all folders of snap what they were in it, or none: if one fails, those already changed are put back. The
// state from before, saved as a pre_rollback snapshot, serves for that and for undoing the restore later.
func (m *Manager) Restore(ctx context.Context, roots []types.WorkspaceRoot, snap SnapshotMeta) (RestoreResult, error) {
	backends, err := m.backendsFor(ctx, roots, snap)
	if err != nil {
		return RestoreResult{}, err
	}
	undo, err := m.capture(ctx, roots, snap.NodeID, "pre_rollback", nil)
	if err != nil {
		return RestoreResult{}, err
	}
	changes := make([]Changes, len(backends))
	for i, be := range backends {
		if changes[i], err = be.Restore(ctx, undo.Folders[i], snap.Folders[i]); err != nil {
			return RestoreResult{}, putBack(ctx, backends[:i+1], undo, err)
		}
	}
	all := together(roots, changes)
	return RestoreResult{
		UndoSnapshotID: undo.ID,
		RestoredFiles:  all.Files,
		Warnings:       append(undo.Warnings(), all.Warnings...),
	}, nil
}

// putBack undoes a restore that failed because of cause in the last of backends, and returns the error to report.
func putBack(ctx context.Context, backends []backend, undo SnapshotMeta, cause error) error {
	ctx = context.WithoutCancel(ctx) // that may be what made it fail
	var stuck []types.WorkspaceRoot
	for i, be := range backends {
		var back Changes
		now, err := be.Capture(ctx, nil)
		if err == nil {
			back, err = be.Restore(ctx, now, undo.Folders[i])
		}
		if err != nil || back.Partial {
			stuck = append(stuck, undo.Folders[i].WorkspaceRoot)
		}
	}
	switch {
	case len(stuck) == 0:
		return fmt.Errorf("Restoring the files failed, and they were put back as they were: %w", cause)
	case len(undo.Folders) == 1:
		return fmt.Errorf("Restoring the files failed halfway, and they could not be put back: %w", cause)
	default:
		return fmt.Errorf("Restoring the files failed halfway, and those in %s could not be put back: %w", types.RootNames(stuck), cause)
	}
}

func newSnapshotID() string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return "snap_" + time.Now().UTC().Format("20060102150405") + "_" + hex.EncodeToString(rnd[:])
}
