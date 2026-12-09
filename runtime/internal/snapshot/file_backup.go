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

func newFileBackupBackend(absCwd, sessionDir string, maxFileBytes int64) *fileBackupBackend {
	return &fileBackupBackend{
		cwd:          absCwd,
		baseDir:      filepath.Join(sessionDir, "file"),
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

func (f *fileBackupBackend) CaptureBeforeTurn(context.Context) (string, int, bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureLoadedLocked()
	return "", len(f.ops), false, nil, nil
}

func (f *fileBackupBackend) CaptureAfterTurn(_ context.Context, sinceOp int) (string, int, bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureLoadedLocked()
	partial := false
	var warnings []string
	start := min(max(sinceOp, 0), len(f.ops))
	for _, op := range f.ops[start:] {
		if op.Partial {
			partial = true
		}
		if op.Warning != "" {
			warnings = append(warnings, op.Warning)
		}
	}
	return "", len(f.ops), partial, warnings, nil
}

func (f *fileBackupBackend) normalizeRel(rel string) (absPath, cleanRel string, err error) {
	abs, err := tools.ResolveInside(f.cwd, rel)
	if err != nil {
		return "", "", err
	}
	relClean, err := filepath.Rel(f.cwd, abs)
	if err != nil {
		return "", "", err
	}
	slashed := filepath.ToSlash(relClean)
	if slashed == ".git" || strings.HasPrefix(slashed, ".git/") {
		return "", "", errors.New("refusing to snapshot .git directory")
	}
	return abs, slashed, nil
}

func (f *fileBackupBackend) readRegularFile(absPath, rel string) (existed bool, hash string, mode uint32, partial bool, warning string, err error) {
	info, stErr := os.Lstat(absPath)
	if stErr != nil {
		if errors.Is(stErr, os.ErrNotExist) {
			return false, "", 0, false, "", nil
		}
		return false, "", 0, false, "", stErr
	}
	if !info.Mode().IsRegular() {
		return false, "", 0, true, fmt.Sprintf("Skipped non-regular path: %s", rel), nil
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

func (f *fileBackupBackend) RecordWriteBefore(relPath string) error {
	abs, rel, err := f.normalizeRel(relPath)
	if err != nil {
		return nil
	}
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

func (f *fileBackupBackend) RecordWriteAfter(relPath string) error {
	abs, rel, err := f.normalizeRel(relPath)
	if err != nil {
		return nil
	}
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
	existed bool
	hash    string
	mode    uint32
}

func (f *fileBackupBackend) computeDiffLocked(targetOpIndex int) ([]FileDiffEntry, map[string]targetFileState, []string) {
	f.ensureLoadedLocked()
	start := min(max(targetOpIndex, 0), len(f.ops))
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
		if _, seen := targetStates[op.Path]; !seen {
			targetStates[op.Path] = targetFileState{
				existed: op.BeforeExisted,
				hash:    op.BeforeHash,
				mode:    op.BeforeMode,
			}
			pathOrder = append(pathOrder, op.Path)
		}
	}

	diffs := make([]FileDiffEntry, 0, len(pathOrder))
	for _, rel := range pathOrder {
		want := targetStates[rel]
		abs, err := tools.ResolveInsideByName(f.cwd, rel)
		if err != nil {
			continue
		}
		liveBytes, rerr := os.ReadFile(abs)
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
	return diffs, targetStates, warnings
}

func (f *fileBackupBackend) Diff(_ context.Context, snap SnapshotMeta) ([]FileDiffEntry, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	diffs, _, warnings := f.computeDiffLocked(snap.OpIndex)
	return diffs, append(warnings, snap.Warnings...), nil
}

func (f *fileBackupBackend) Restore(_ context.Context, snap SnapshotMeta) (string, int, []FileDiffEntry, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureLoadedLocked()

	undoOpIdx := len(f.ops)
	diffs, targetStates, warnings := f.computeDiffLocked(snap.OpIndex)
	if len(diffs) == 0 {
		return "", undoOpIdx, []FileDiffEntry{}, warnings, nil
	}

	var applied []FileDiffEntry
	for _, d := range diffs {
		want := targetStates[d.Path]
		abs, err := tools.ResolveInsideByName(f.cwd, d.Path)
		if err != nil {
			return "", undoOpIdx, applied, warnings, fmt.Errorf("unsafe rollback path %q: %w", d.Path, err)
		}
		beforeExisted, beforeHash, beforeMode, _, _, _ := f.readRegularFile(abs, d.Path)

		switch d.Action {
		case ActionDelete:
			if resolved, rerr := tools.ResolveInside(f.cwd, d.Path); rerr == nil {
				abs = resolved
			}
			if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", undoOpIdx, applied, warnings, err
			}
			pruneEmptyParents(filepath.Dir(abs), f.cwd)
		case ActionRestore, ActionRecreate:
			if fi, lerr := os.Lstat(abs); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
				return "", undoOpIdx, applied, warnings, fmt.Errorf("unsafe rollback target %q: symlink", d.Path)
			}
			data, rerr := os.ReadFile(f.blobPath(want.hash))
			if rerr != nil {
				return "", undoOpIdx, applied, warnings, fmt.Errorf("missing snapshot blob for %s: %w", d.Path, rerr)
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return "", undoOpIdx, applied, warnings, err
			}
			mode := os.FileMode(want.mode)
			if mode == 0 {
				mode = 0o644
			}
			if err := os.WriteFile(abs, data, mode); err != nil {
				return "", undoOpIdx, applied, warnings, err
			}
		}

		f.ops = append(f.ops, fileOpRecord{
			Path:          d.Path,
			BeforeExisted: beforeExisted,
			BeforeHash:    beforeHash,
			BeforeMode:    beforeMode,
			AfterExisted:  want.existed,
			AfterHash:     want.hash,
			AfterMode:     want.mode,
		})
		applied = append(applied, d)
	}
	if err := f.persistOpsLocked(); err != nil {
		return "", undoOpIdx, applied, warnings, err
	}
	return "", undoOpIdx, applied, warnings, nil
}
