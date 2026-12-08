package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	gitCmdTimeout = 30 * time.Second
	emptyTreeHash = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

type gitRepoInfo struct {
	gitDir           string
	commonObjectsDir string
	topLevel         string
	prefix           string // "" or "sub/dir/" (slash-terminated)
}

type gitShadowBackend struct {
	cwd          string
	repo         gitRepoInfo
	snapDir      string
	maxFileBytes int64
	mu           sync.Mutex
}

func newGitShadowBackend(ctx context.Context, absCwd, sessionDir string, maxFileBytes int64) (*gitShadowBackend, bool) {
	repo, ok := detectGitRepo(ctx, absCwd)
	if !ok {
		return nil, false
	}
	return &gitShadowBackend{
		cwd:          absCwd,
		repo:         repo,
		snapDir:      filepath.Join(sessionDir, "git"),
		maxFileBytes: maxFileBytes,
	}, true
}

func (g *gitShadowBackend) Kind() types.SnapshotBackendKind {
	return types.SnapshotBackendGit
}

func detectGitRepo(ctx context.Context, cwd string) (gitRepoInfo, bool) {
	if _, err := exec.LookPath("git"); err != nil {
		return gitRepoInfo{}, false
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, "git", "-C", cwd, "rev-parse", "--git-dir", "--git-common-dir", "--show-toplevel", "--show-prefix")
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return gitRepoInfo{}, false
	}
	rawLines := strings.Split(strings.ReplaceAll(strings.TrimSuffix(string(out), "\n"), "\r\n", "\n"), "\n")
	if len(rawLines) < 3 {
		return gitRepoInfo{}, false
	}

	resolveRepoPath := func(p string) string {
		native := filepath.FromSlash(strings.TrimSpace(p))
		if !filepath.IsAbs(native) {
			native = filepath.Join(cwd, native)
		}
		abs, err := filepath.Abs(native)
		if err != nil {
			return filepath.Clean(native)
		}
		return abs
	}

	gitDir := resolveRepoPath(rawLines[0])
	commonDir := resolveRepoPath(rawLines[1])
	topLevel := resolveRepoPath(rawLines[2])
	prefix := ""
	if len(rawLines) >= 4 {
		p := filepath.ToSlash(strings.TrimSpace(rawLines[3]))
		p = strings.TrimPrefix(p, "./")
		if p != "" && p != "." {
			if !strings.HasSuffix(p, "/") {
				p += "/"
			}
			prefix = p
		}
	}

	return gitRepoInfo{
		gitDir:           gitDir,
		commonObjectsDir: filepath.Join(commonDir, "objects"),
		topLevel:         topLevel,
		prefix:           prefix,
	}, true
}

func (g *gitShadowBackend) shadowObjectsDir() string {
	return filepath.Join(g.snapDir, "objects")
}

func (g *gitShadowBackend) shadowIndexFile() string {
	return filepath.Join(g.snapDir, "index")
}

func (g *gitShadowBackend) ensureDirs() error {
	if err := fsutil.EnsurePrivateDir(filepath.Join(g.shadowObjectsDir(), "info")); err != nil {
		return err
	}
	return fsutil.EnsurePrivateDir(filepath.Join(g.shadowObjectsDir(), "pack"))
}

func (g *gitShadowBackend) gitEnv() []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+6)
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			continue
		}
		out = append(out, entry)
	}
	out = append(out,
		"GIT_DIR="+g.repo.gitDir,
		"GIT_WORK_TREE="+g.repo.topLevel,
		"GIT_OBJECT_DIRECTORY="+g.shadowObjectsDir(),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+g.repo.commonObjectsDir,
		"GIT_INDEX_FILE="+g.shadowIndexFile(),
		"GIT_CONFIG_NOSYSTEM=1",
	)
	return out
}

func (g *gitShadowBackend) runShadowGit(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, gitCmdTimeout)
	defer cancel()
	fullArgs := append([]string{"-C", g.repo.topLevel}, args...)
	cmd := exec.CommandContext(cctx, "git", fullArgs...)
	hideCmdWindow(cmd)
	cmd.Env = g.gitEnv()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.Bytes(), nil
}

func (g *gitShadowBackend) scopeArg() string {
	if g.repo.prefix == "" {
		return "."
	}
	return strings.TrimSuffix(g.repo.prefix, "/")
}

func (g *gitShadowBackend) toCwdRel(repoRel string) (string, bool) {
	slashed := filepath.ToSlash(strings.TrimPrefix(repoRel, "./"))
	if slashed == ".git" || strings.HasPrefix(slashed, ".git/") {
		return "", false
	}
	if g.repo.prefix != "" {
		if !strings.HasPrefix(slashed, g.repo.prefix) {
			return "", false
		}
		slashed = strings.TrimPrefix(slashed, g.repo.prefix)
	}
	if slashed == "" || slashed == "." {
		return "", false
	}
	if slashed == ".git" || strings.HasPrefix(slashed, ".git/") {
		return "", false
	}
	return slashed, true
}

func (g *gitShadowBackend) captureTreeLocked(ctx context.Context) (treeHash string, warnings []string, err error) {
	if err := g.ensureDirs(); err != nil {
		return "", nil, err
	}
	_ = os.Remove(g.shadowIndexFile())

	scope := g.scopeArg()
	lsOut, lsErr := g.runShadowGit(ctx, nil, "-c", "core.quotepath=false", "ls-files", "--others", "--exclude-standard", "-z", "--", scope)
	var excludes []string
	if lsErr == nil && len(lsOut) > 0 {
		for raw := range bytes.SplitSeq(lsOut, []byte{0}) {
			if len(raw) == 0 {
				continue
			}
			repoRel := string(raw)
			cwdRel, ok := g.toCwdRel(repoRel)
			if !ok {
				continue
			}
			absPath := filepath.Join(g.repo.topLevel, filepath.FromSlash(repoRel))
			info, stErr := os.Lstat(absPath)
			if stErr != nil || !info.Mode().IsRegular() {
				continue
			}
			if info.Size() > g.maxFileBytes {
				excludes = append(excludes, ":(exclude)"+repoRel)
				warnings = append(warnings, fmt.Sprintf("Skipped large untracked file (>%d MB): %s", g.maxFileBytes/(1024*1024), cwdRel))
			}
		}
	}

	addArgs := []string{"-c", "core.autocrlf=false", "-c", "core.quotepath=false", "add", "-A", "--", scope}
	addArgs = append(addArgs, excludes...)
	if _, err := g.runShadowGit(ctx, nil, addArgs...); err != nil {
		return "", warnings, err
	}

	treeOut, err := g.runShadowGit(ctx, nil, "write-tree")
	if err != nil {
		return "", warnings, err
	}
	treeHash = strings.TrimSpace(string(treeOut))
	if treeHash == "" {
		treeHash = emptyTreeHash
	}
	return treeHash, warnings, nil
}

func (g *gitShadowBackend) CaptureBeforeTurn(ctx context.Context) (string, int, bool, []string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	tree, warnings, err := g.captureTreeLocked(ctx)
	return tree, 0, false, warnings, err
}

func (g *gitShadowBackend) CaptureAfterTurn(ctx context.Context, _ int) (string, int, bool, []string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	tree, warnings, err := g.captureTreeLocked(ctx)
	return tree, 0, false, warnings, err
}

func (g *gitShadowBackend) diffTreesLocked(ctx context.Context, curTree, targetTree string) ([]FileDiffEntry, error) {
	if curTree == "" || targetTree == "" || curTree == targetTree {
		return []FileDiffEntry{}, nil
	}
	out, err := g.runShadowGit(ctx, nil, "-c", "core.quotepath=false", "diff-tree", "-r", "--raw", "--no-commit-id", "-z", curTree, targetTree, "--", g.scopeArg())
	if err != nil {
		return nil, err
	}
	tokens := bytes.Split(out, []byte{0})
	diffs := make([]FileDiffEntry, 0, len(tokens)/2)
	for i := 0; i+1 < len(tokens); i += 2 {
		meta := string(tokens[i])
		if meta == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 5 {
			continue
		}
		// Skip gitlink submodules (mode 160000).
		if fields[0] == ":160000" || fields[1] == "160000" {
			continue
		}
		status := fields[4]
		repoRel := string(tokens[i+1])
		cwdRel, ok := g.toCwdRel(repoRel)
		if !ok {
			continue
		}
		var action FileChangeAction
		switch {
		case strings.HasPrefix(status, "A"):
			action = ActionRecreate
		case strings.HasPrefix(status, "D"):
			action = ActionDelete
		default:
			action = ActionRestore
		}
		diffs = append(diffs, FileDiffEntry{Path: cwdRel, Action: action})
	}
	return diffs, nil
}

func (g *gitShadowBackend) Diff(ctx context.Context, snap SnapshotMeta) ([]FileDiffEntry, []string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	curTree, warnings, err := g.captureTreeLocked(ctx)
	if err != nil {
		return nil, warnings, err
	}
	diffs, err := g.diffTreesLocked(ctx, curTree, snap.TreeHash)
	if err != nil {
		return nil, warnings, err
	}
	return diffs, append(warnings, snap.Warnings...), nil
}

func (g *gitShadowBackend) Restore(ctx context.Context, snap SnapshotMeta) (string, int, []FileDiffEntry, []string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	curTree, warnings, err := g.captureTreeLocked(ctx)
	if err != nil {
		return "", 0, nil, warnings, err
	}
	diffs, err := g.diffTreesLocked(ctx, curTree, snap.TreeHash)
	if err != nil {
		return "", 0, nil, warnings, err
	}
	if len(diffs) == 0 {
		return curTree, 0, []FileDiffEntry{}, warnings, nil
	}

	var checkoutPaths []string
	var deletePaths []string
	for _, d := range diffs {
		switch d.Action {
		case ActionDelete:
			if _, err := tools.ResolveInsideByName(g.cwd, d.Path); err != nil {
				return "", 0, nil, warnings, fmt.Errorf("unsafe rollback delete path %q: %w", d.Path, err)
			}
			deletePaths = append(deletePaths, d.Path)
		case ActionRestore, ActionRecreate:
			if _, err := tools.ResolveInsideByName(g.cwd, d.Path); err != nil {
				return "", 0, nil, warnings, fmt.Errorf("unsafe rollback restore path %q: %w", d.Path, err)
			}
			checkoutPaths = append(checkoutPaths, g.repo.prefix+d.Path)
		}
	}

	for _, rel := range deletePaths {
		abs, err := tools.ResolveInside(g.cwd, rel)
		if err != nil {
			// Fall back to lexical check when trailing file is a broken symlink.
			abs, err = tools.ResolveInsideByName(g.cwd, rel)
			if err != nil {
				return "", 0, nil, warnings, err
			}
		}
		if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", 0, nil, warnings, err
		}
		pruneEmptyParents(filepath.Dir(abs), g.cwd)
	}

	if len(checkoutPaths) > 0 {
		_ = os.Remove(g.shadowIndexFile())
		if _, err := g.runShadowGit(ctx, nil, "read-tree", snap.TreeHash); err != nil {
			return "", 0, nil, warnings, err
		}
		var stdin bytes.Buffer
		for _, p := range checkoutPaths {
			stdin.WriteString(p)
			stdin.WriteByte(0)
		}
		if _, err := g.runShadowGit(ctx, stdin.Bytes(), "-c", "core.autocrlf=false", "checkout-index", "-f", "-z", "--stdin"); err != nil {
			return "", 0, nil, warnings, err
		}
	}

	return curTree, 0, diffs, warnings, nil
}

func pruneEmptyParents(dir, stopAt string) {
	cleanStop := filepath.Clean(stopAt)
	cur := filepath.Clean(dir)
	for cur != cleanStop && cur != filepath.Dir(cur) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(cur); err != nil {
			return
		}
		cur = filepath.Dir(cur)
	}
}
