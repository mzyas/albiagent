package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

type fileOpRecord struct {
	Path          string `json:"path,omitempty"`
	BeforeExisted bool   `json:"beforeExisted,omitempty"`
	BeforeHash    string `json:"beforeHash,omitempty"`
	BeforeMode    uint32 `json:"beforeMode,omitempty"`
	AfterExisted  bool   `json:"afterExisted,omitempty"`
	AfterHash     string `json:"afterHash,omitempty"`
	AfterMode     uint32 `json:"afterMode,omitempty"`
	Partial       bool   `json:"partial,omitempty"`
	Warning       string `json:"warning,omitempty"`
}

type filePendingWrite struct {
	RelPath string
	Existed bool
	Hash    string
	Mode    uint32
	Partial bool
	Warning string
}

type fileBackupBackend struct {
	cwd          string
	baseDir      string
	maxFileBytes int64

	mu      sync.Mutex
	loaded  bool
	ops     []fileOpRecord
	pending map[string]filePendingWrite
}

func newFileBackupBackend(absCwd, storeDir string, maxFileBytes int64) *fileBackupBackend {
	return &fileBackupBackend{
		cwd:          absCwd,
		baseDir:      filepath.Join(storeDir, "file"),
		maxFileBytes: maxFileBytes,
		pending:      make(map[string]filePendingWrite),
	}
}

func (f *fileBackupBackend) Kind() types.SnapshotBackendKind {
	return types.SnapshotBackendFile
}

func (f *fileBackupBackend) opsPath() string {
	return filepath.Join(f.baseDir, "ops.json")
}

func (f *fileBackupBackend) blobPath(hash string) string {
	return filepath.Join(f.baseDir, "blobs", hash)
}

func (f *fileBackupBackend) ensureLoadedLocked() {
	if f.loaded {
		return
	}
	f.loaded = true
	data, err := os.ReadFile(f.opsPath())
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &f.ops)
}

func (f *fileBackupBackend) persistOpsLocked() error {
	if strings.TrimSpace(f.baseDir) == "" {
		return nil
	}
	raw, err := fsutil.MarshalJSONNoEscape(f.ops)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(f.opsPath(), append(raw, '\n'))
}

func (f *fileBackupBackend) storeBlob(data []byte) (string, error) {
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	dst := f.blobPath(hash)
	if _, err := os.Stat(dst); err == nil {
		return hash, nil
	}
	if err := fsutil.WriteFileAtomic(dst, data); err != nil {
		return "", err
	}
	return hash, nil
}

func (f *fileBackupBackend) Capture(_ context.Context, since *FolderState) (FolderState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureLoadedLocked()
	state := FolderState{OpIndex: len(f.ops)}
	if since == nil {
		return state, nil
	}
	for _, op := range f.ops[min(max(since.OpIndex, 0), len(f.ops)):] {
		if op.Partial {
			state.Partial = true
		}
		if op.Warning != "" {
			state.Warnings = append(state.Warnings, op.Warning)
		}
	}
	return state, nil
}

func isGitData(rel string) bool {
	return rel == ".git" || strings.HasPrefix(rel, ".git/")
}

// readRegularFile saves the file as a blob. One it can't save counts as there, but has no hash: a rollback then leaves
// it alone instead of taking it for new.
func (f *fileBackupBackend) readRegularFile(absPath, rel string) (existed bool, hash string, mode uint32, partial bool, warning string, err error) {
	info, stErr := os.Lstat(absPath)
	if stErr != nil {
		if errors.Is(stErr, os.ErrNotExist) {
			return false, "", 0, false, "", nil
		}
		return false, "", 0, false, "", stErr
	}
	if !info.Mode().IsRegular() {
		return true, "", 0, true, fmt.Sprintf("Skipped non-regular path: %s", rel), nil
	}
	if info.Size() > f.maxFileBytes {
		return true, "", uint32(info.Mode().Perm()), true, fmt.Sprintf("Skipped large file backup (>%d MB): %s", f.maxFileBytes/(1024*1024), rel), nil
	}
	data, rerr := os.ReadFile(absPath)
	if rerr != nil {
		return false, "", 0, false, "", rerr
	}
	h, berr := f.storeBlob(data)
	if berr != nil {
		return false, "", 0, false, "", berr
	}
	return true, h, uint32(info.Mode().Perm()), false, "", nil
}

func (f *fileBackupBackend) RecordWriteBefore(abs, rel string) error {
	existed, hash, mode, partial, warn, rerr := f.readRegularFile(abs, rel)
	if rerr != nil {
		return rerr
	}
	f.mu.Lock()
	f.ensureLoadedLocked()
	f.pending[rel] = filePendingWrite{
		RelPath: rel,
		Existed: existed,
		Hash:    hash,
		Mode:    mode,
		Partial: partial,
		Warning: warn,
	}
	f.mu.Unlock()
	return nil
}

func (f *fileBackupBackend) RecordWriteAfter(abs, rel string) error {
	afterExisted, afterHash, afterMode, afterPartial, afterWarn, rerr := f.readRegularFile(abs, rel)
	if rerr != nil {
		return rerr
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureLoadedLocked()
	bef, hasPending := f.pending[rel]
	delete(f.pending, rel)
	if !hasPending {
		bef = filePendingWrite{RelPath: rel}
	}
	warn := bef.Warning
	if afterWarn != "" {
		if warn != "" {
			warn += "; " + afterWarn
		} else {
			warn = afterWarn
		}
	}
	f.ops = append(f.ops, fileOpRecord{
		Path:          rel,
		BeforeExisted: bef.Existed,
		BeforeHash:    bef.Hash,
		BeforeMode:    bef.Mode,
		AfterExisted:  afterExisted,
		AfterHash:     afterHash,
		AfterMode:     afterMode,
		Partial:       bef.Partial || afterPartial,
		Warning:       warn,
	})
	return f.persistOpsLocked()
}

func (f *fileBackupBackend) MarkExecUntracked(command string) error {
	trimmed := strings.TrimSpace(command)
	if runes := []rune(trimmed); len(runes) > 60 {
		trimmed = string(runes[:59]) + "…"
	}
	msg := "Non-Git workspace: changes made by `run_command` cannot be automatically rolled back."
	if trimmed != "" {
		msg = fmt.Sprintf("Non-Git workspace: changes made by `run_command` (%s) cannot be automatically rolled back.", trimmed)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureLoadedLocked()
	f.ops = append(f.ops, fileOpRecord{
		Partial: true,
		Warning: msg,
	})
	return f.persistOpsLocked()
}

type targetFileState struct {
	abs     string
	existed bool
	hash    string
	mode    uint32
}

func (f *fileBackupBackend) computeDiffLocked(targetOpIndex int) ([]FileDiffEntry, map[string]targetFileState, []string, error) {
	f.ensureLoadedLocked()
	if targetOpIndex > len(f.ops) {
		return nil, nil, nil, errors.New("The record of what the tools changed is damaged, so these files can't be restored.")
	}
	start := max(targetOpIndex, 0)
	targetStates := make(map[string]targetFileState)
	var pathOrder []string
	var warnings []string

	for _, op := range f.ops[start:] {
		if op.Warning != "" {
			warnings = append(warnings, op.Warning)
		}
		if op.Path == "" {
			continue
		}
		if _, seen := targetStates[op.Path]; seen {
			continue
		}
		abs, err := tools.ResolveInsideByName(f.cwd, op.Path)
		if err != nil {
			continue
		}
		targetStates[op.Path] = targetFileState{
			abs:     abs,
			existed: op.BeforeExisted,
			hash:    op.BeforeHash,
			mode:    op.BeforeMode,
		}
		pathOrder = append(pathOrder, op.Path)
	}

	diffs := make([]FileDiffEntry, 0, len(pathOrder))
	for _, rel := range pathOrder {
		want := targetStates[rel]
		liveBytes, rerr := os.ReadFile(want.abs)
		liveExists := rerr == nil
		liveHash := ""
		if liveExists {
			sum := sha256.Sum256(liveBytes)
			liveHash = hex.EncodeToString(sum[:])
		}
		switch {
		case !want.existed && liveExists:
			diffs = append(diffs, FileDiffEntry{Path: rel, Action: ActionDelete})
		case want.existed && !liveExists:
			if want.hash == "" {
				warnings = append(warnings, fmt.Sprintf("Cannot recreate %s: pre-image skipped (too large or non-regular).", rel))
				continue
			}
			diffs = append(diffs, FileDiffEntry{Path: rel, Action: ActionRecreate})
		case want.existed && liveExists && want.hash != "" && liveHash != want.hash:
			diffs = append(diffs, FileDiffEntry{Path: rel, Action: ActionRestore})
		}
	}
	return diffs, targetStates, warnings, nil
}

// fileBackupChanges are those a restore makes. Whatever this backend warns about is something it can't bring back.
func fileBackupChanges(files []FileDiffEntry, warnings []string) Changes {
	return Changes{Files: files, Partial: len(warnings) > 0, Warnings: warnings}
}

func (f *fileBackupBackend) Diff(_ context.Context, target FolderState) (Changes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	diffs, _, warnings, err := f.computeDiffLocked(target.OpIndex)
	return fileBackupChanges(diffs, warnings), err
}

func (f *fileBackupBackend) Restore(_ context.Context, _, target FolderState) (Changes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	diffs, targetStates, warnings, err := f.computeDiffLocked(target.OpIndex)
	if err != nil || len(diffs) == 0 {
		return fileBackupChanges(nil, warnings), err
	}

	// All files are saved before the first one changes, so that the rest can be undone wherever it stops.
	ops := make([]fileOpRecord, len(diffs))
	for i, d := range diffs {
		want := targetStates[d.Path]
		existed, hash, mode, partial, warning, err := f.readRegularFile(want.abs, d.Path)
		if err != nil {
			return Changes{}, err
		}
		ops[i] = fileOpRecord{
			Path:          d.Path,
			BeforeExisted: existed,
			BeforeHash:    hash,
			BeforeMode:    mode,
			AfterExisted:  want.existed,
			AfterHash:     want.hash,
			AfterMode:     want.mode,
			Partial:       partial,
			Warning:       warning,
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}
	f.ops = append(f.ops, ops...)
	if err := f.persistOpsLocked(); err != nil {
		return Changes{}, err
	}

	for _, d := range diffs {
		if err := f.restoreFile(d.Path, targetStates[d.Path]); err != nil {
			return Changes{}, err
		}
	}
	return fileBackupChanges(diffs, warnings), nil
}

func (f *fileBackupBackend) restoreFile(rel string, want targetFileState) error {
	if !want.existed {
		return removeFile(want.abs, f.cwd)
	}
	if fi, err := os.Lstat(want.abs); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe rollback target %q: symlink", rel)
	}
	data, err := os.ReadFile(f.blobPath(want.hash))
	if err != nil {
		return fmt.Errorf("missing snapshot blob for %s: %w", rel, err)
	}
	if err := os.MkdirAll(filepath.Dir(want.abs), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(want.mode)
	if mode == 0 {
		mode = 0o644
	}
	return os.WriteFile(want.abs, data, mode)
}
