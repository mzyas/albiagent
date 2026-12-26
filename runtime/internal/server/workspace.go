package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// WorkspaceErrorCode classifies user-facing read-only workspace errors.
type WorkspaceErrorCode string

const (
	WorkspaceErrInvalid  WorkspaceErrorCode = "invalid"
	WorkspaceErrNotFound WorkspaceErrorCode = "not_found"
)

// WorkspaceError is returned by read-only Workspace operations with safe non-leaking messages.
type WorkspaceError struct {
	Code    WorkspaceErrorCode
	Message string
}

func (e *WorkspaceError) Error() string {
	return e.Message
}

const (
	MaxChangedFiles = 1000
	MaxDiffChars    = 200_000
	MaxPreviewBytes = 200_000
	MaxListedFiles  = 20_000

	filesTTL     = 3 * time.Second
	gitTimeout   = 10 * time.Second
	gitMaxOutput = 4_000_000

	diffsAtOnce = 4 // git processes for the files that Diffs has to ask for one by one
)

var (
	gitSafetyArgs = []string{
		"--no-optional-locks",
		"--literal-pathspecs",
		"-c", "core.fsmonitor=false",
		"-c", "core.quotepath=false",
	}
	diffFlags = []string{
		"--no-ext-diff",
		"--no-textconv",
		"--no-color",
		"--find-renames",
		"--src-prefix=a/", // the user can have configured others
		"--dst-prefix=b/",
	}
	errGitMissing = errors.New("git binary not found")
)

type gitResult struct {
	stdout string
	code   int
}

func gitEnv() []string {
	base := tools.CommandEnv(nil)
	overrides := map[string]string{
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_PAGER":           "cat",
		"LC_ALL":              "C",
	}
	type item struct{ k, v string }
	norm := func(s string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(s)
		}
		return s
	}
	idx := make(map[string]int, len(base))
	items := make([]item, 0, len(base)+len(overrides))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		nk := norm(k)
		if pos, exists := idx[nk]; exists {
			items[pos] = item{k, v}
		} else {
			idx[nk] = len(items)
			items = append(items, item{k, v})
		}
	}
	for k, v := range overrides {
		nk := norm(k)
		if pos, exists := idx[nk]; exists {
			items[pos] = item{k, v}
		} else {
			idx[nk] = len(items)
			items = append(items, item{k, v})
		}
	}
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.k + "=" + it.v
	}
	return out
}

func runGit(ctx context.Context, cwd string, args []string, okCodes ...int) (gitResult, error) {
	if len(okCodes) == 0 {
		okCodes = []int{0}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	fullArgs := make([]string, 0, len(gitSafetyArgs)+len(args))
	fullArgs = append(fullArgs, gitSafetyArgs...)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(cmdCtx, "git", fullArgs...)
	cmd.Dir = cwd
	cmd.Env = gitEnv()
	cmd.Stderr = io.Discard
	hideCmdWindow(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return gitResult{}, errGitMissing
		}
		return gitResult{}, errors.New("git failed")
	}

	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return gitResult{}, errGitMissing
		}
		return gitResult{}, errors.New("git failed")
	}

	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	capped := false
	for {
		n, rerr := stdoutPipe.Read(chunk)
		if n > 0 {
			remain := gitMaxOutput - buf.Len()
			if n > remain {
				if remain > 0 {
					buf.Write(chunk[:remain])
				}
				capped = true
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				break
			}
			buf.Write(chunk[:n])
		}
		if rerr != nil {
			break
		}
	}

	waitErr := cmd.Wait()
	if capped {
		return gitResult{stdout: buf.String(), code: 0}, nil
	}
	if waitErr == nil {
		return gitResult{stdout: buf.String(), code: 0}, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) && slices.Contains(okCodes, exitErr.ExitCode()) {
		return gitResult{stdout: buf.String(), code: exitErr.ExitCode()}, nil
	}
	return gitResult{}, errors.New("git failed")
}

func repoPrefix(ctx context.Context, cwd string) (string, bool, error) {
	res, err := runGit(ctx, cwd, []string{"rev-parse", "--show-prefix"}, 0, 128)
	if err != nil {
		if errors.Is(err, errGitMissing) {
			return "", false, errGitMissing
		}
		return "", false, err
	}
	if res.code != 0 {
		return "", false, nil
	}
	return strings.TrimSpace(res.stdout), true, nil
}

func parseBranch(line string) (branch string, detached bool) {
	if strings.HasPrefix(line, "HEAD (no branch)") {
		return "", true
	}
	const unborn1 = "No commits yet on "
	const unborn2 = "Initial commit on "
	if after, ok := strings.CutPrefix(line, unborn1); ok {
		return after, false
	}
	if after, ok := strings.CutPrefix(line, unborn2); ok {
		return after, false
	}
	left, _, _ := strings.Cut(line, "...")
	name, _, _ := strings.Cut(left, " [")
	return name, false
}

func statusOf(x, y byte) ChangeStatus {
	if x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D') {
		return StatusConflicted
	}
	if x == '?' && y == '?' {
		return StatusUntracked
	}
	if x == 'A' || x == 'C' {
		return StatusAdded
	}
	if x == 'R' {
		return StatusRenamed
	}
	if x == 'D' || y == 'D' {
		return StatusDeleted
	}
	return StatusModified
}

// ParseStatus parses `git status --porcelain=v1 -z --branch` output into FolderChanges.
func ParseStatus(raw, prefix string) FolderChanges {
	parts := strings.Split(raw, "\x00")
	out := FolderChanges{
		Git:   true,
		Files: []ChangedFile{},
	}
	i := 0
	if len(parts) > 0 && strings.HasPrefix(parts[0], "## ") {
		branch, detached := parseBranch(strings.TrimPrefix(parts[0], "## "))
		out.Branch = branch
		det := detached
		out.Detached = &det
		i = 1
	}
	inside := func(p string) string {
		if prefix != "" && strings.HasPrefix(p, prefix) {
			return strings.TrimPrefix(p, prefix)
		}
		return p
	}
	for i < len(parts) {
		rec := parts[i]
		i++
		if len(rec) < 4 {
			continue
		}
		x := rec[0]
		y := rec[1]
		file := ChangedFile{
			Path:     inside(rec[3:]),
			Status:   statusOf(x, y),
			Staged:   x != ' ' && x != '?' && x != '!',
			Unstaged: y != ' ' && y != '!',
		}
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			var from string
			if i < len(parts) {
				from = parts[i]
				i++
			}
			if from != "" {
				file.From = inside(from)
			}
		}
		if file.Status == StatusUntracked {
			file.Staged = false
			file.Unstaged = true
		}
		if len(out.Files) >= MaxChangedFiles {
			out.Truncated = true
			continue
		}
		out.Files = append(out.Files, file)
	}
	sort.Slice(out.Files, func(a, b int) bool {
		return out.Files[a].Path < out.Files[b].Path
	})
	return out
}

func isSubsequence(text, query string) bool {
	j := 0
	q := []rune(query)
	if len(q) == 0 {
		return true
	}
	for _, r := range text {
		if r == q[j] {
			j++
			if j == len(q) {
				return true
			}
		}
	}
	return false
}

// RankPaths scores and sorts workspace paths matching query (case-insensitive), closest match first.
func RankPaths(paths []string, query string, limit int) []string {
	if limit <= 0 {
		return []string{}
	}
	q := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(query)), `\`, "/")
	if q == "" {
		sorted := append([]string(nil), paths...)
		sort.Slice(sorted, func(i, j int) bool {
			di := strings.Count(sorted[i], "/") + 1
			dj := strings.Count(sorted[j], "/") + 1
			if di != dj {
				return di < dj
			}
			return sorted[i] < sorted[j]
		})
		if len(sorted) > limit {
			sorted = sorted[:limit]
		}
		if sorted == nil {
			return []string{}
		}
		return sorted
	}

	type scoredPath struct {
		path  string
		score int
	}
	var scored []scoredPath
	for _, p := range paths {
		lower := strings.ToLower(p)
		name := lower
		if _, after, ok := strings.CutLast(lower, "/"); ok {
			name = after
		}
		var score int
		switch {
		case name == q:
			score = 0
		case strings.HasPrefix(name, q):
			score = 1
		case strings.Contains(name, q):
			score = 2
		case strings.Contains(lower, q):
			score = 3
		case isSubsequence(lower, q):
			score = 4
		default:
			continue
		}
		scored = append(scored, scoredPath{path: p, score: score})
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score < scored[j].score
		}
		if len(scored[i].path) != len(scored[j].path) {
			return len(scored[i].path) < len(scored[j].path)
		}
		return scored[i].path < scored[j].path
	})
	if len(scored) > limit {
		scored = scored[:limit]
	}
	out := make([]string, len(scored))
	for i, s := range scored {
		out[i] = s.path
	}
	return out
}

func walkWorkspaceFiles(root string) []string {
	var found []string
	queue := []string{""}
	skip := map[string]struct{}{".git": {}, "node_modules": {}}

	for len(queue) > 0 && len(found) < MaxListedFiles {
		dir := queue[0]
		queue = queue[1:]
		fullDir := root
		if dir != "" {
			fullDir = filepath.Join(root, filepath.FromSlash(dir))
		}
		entries, err := os.ReadDir(fullDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			full := filepath.Join(fullDir, ent.Name())
			linfo, err := os.Lstat(full)
			if err != nil {
				continue
			}
			rel := ent.Name()
			if dir != "" {
				rel = dir + "/" + ent.Name()
			}
			if linfo.Mode()&os.ModeType == os.ModeDir {
				if _, shouldSkip := skip[ent.Name()]; !shouldSkip {
					queue = append(queue, rel)
				}
			} else if linfo.Mode().IsRegular() && len(found) < MaxListedFiles {
				found = append(found, rel)
			}
		}
	}
	sort.Strings(found)
	if found == nil {
		return []string{}
	}
	return found
}

func truncateDiffText(text string, maxRunes int) (string, bool) {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text, false
	}
	cut := string(runes[:maxRunes])
	if nl := strings.LastIndexByte(cut, '\n'); nl >= 0 && len([]rune(cut[:nl])) > maxRunes/2 {
		return cut[:nl+1], true
	}
	return cut, true
}

// Workspace provides read-only git change, diff, file list and file preview views of the folders a session works in. Paths
// go in and come out as the tools have them: with several folders, each starts with the name of one.
type Workspace struct {
	roots   []types.WorkspaceRoot
	folders []*folderView // of each root
}

// Workspaces gives out Workspaces. Those with a folder in common share what was read of it. The zero value is ready.
type Workspaces struct {
	mu      sync.Mutex
	folders map[string]*folderView // by path
}

// Of is the Workspace of a session that works in roots, or nil without any.
func (w *Workspaces) Of(roots []types.WorkspaceRoot) *Workspace {
	if len(roots) == 0 {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.folders == nil {
		w.folders = make(map[string]*folderView)
	}
	ws := &Workspace{roots: slices.Clone(roots)}
	for _, r := range roots {
		if w.folders[r.Path] == nil {
			w.folders[r.Path] = &folderView{dir: r.Path}
		}
		ws.folders = append(ws.folders, w.folders[r.Path])
	}
	return ws
}

// find looks up the folder that p is in, and what p names there. That may still lead out of the folder.
func (w *Workspace) find(p string) (i int, rest string, err error) {
	if p == "" || strings.ContainsRune(p, 0) {
		return 0, "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "A path is required."}
	}
	root, rest, err := tools.FindWorkspaceRoot(w.roots, p)
	if err != nil {
		return 0, "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That path is outside the workspace."}
	}
	return slices.Index(w.roots, root), rest, nil
}

// shown is what the session calls the file rel of folder i.
func (w *Workspace) shown(i int, rel string) string {
	return tools.WorkspacePath{Root: w.roots[i], Rel: rel}.ShownIn(w.roots)
}

// askAll asks every folder of w at the same time. One that fails does not keep the answers of the others back, so err is
// set only if all of them do.
func askAll[T any](w *Workspace, ask func(*folderView) (T, error)) (answers []T, errs []error, err error) {
	answers, errs = make([]T, len(w.folders)), make([]error, len(w.folders))
	var wg sync.WaitGroup
	for i, f := range w.folders {
		wg.Go(func() { answers[i], errs[i] = ask(f) })
	}
	wg.Wait()
	if !slices.Contains(errs, nil) {
		err = errs[0]
	}
	return answers, errs, err
}

// Changes returns the git status of each folder.
func (w *Workspace) Changes(ctx context.Context) (Changes, error) {
	folders, errs, err := askAll(w, func(f *folderView) (FolderChanges, error) { return f.changes(ctx) })
	if err != nil {
		return Changes{}, err
	}
	for i := range folders {
		if errs[i] != nil {
			folders[i] = FolderChanges{Reason: "failed", Files: []ChangedFile{}}
		}
		folders[i].Name = w.roots[i].Name
		for j, file := range folders[i].Files {
			folders[i].Files[j].Path = w.shown(i, file.Path)
			if file.From != "" {
				folders[i].Files[j].From = w.shown(i, file.From)
			}
		}
	}
	return Changes{Folders: folders}, nil
}

// findChange is find for a file that changed, and for the path it had before if it moved. Both are in the same folder.
func (w *Workspace) findChange(file, from string) (i int, rest, fromRest string, err error) {
	if i, rest, err = w.find(file); err != nil || from == "" {
		return i, rest, "", err
	}
	j, fromRest, err := w.find(from)
	if err == nil && j != i {
		err = &WorkspaceError{Code: WorkspaceErrInvalid, Message: "Those files are in different folders."}
	}
	return i, rest, fromRest, err
}

// Diff returns the unified diff for file (optionally with old rename path from, which is in the same folder).
func (w *Workspace) Diff(ctx context.Context, file, from string) (FileDiff, error) {
	i, rest, fromRest, err := w.findChange(file, from)
	if err != nil {
		return FileDiff{}, err
	}
	diff, err := w.folders[i].diff(ctx, rest, fromRest)
	if err != nil {
		return FileDiff{}, err
	}
	diff.Path = w.shown(i, diff.Path)
	return diff, nil
}

// Diffs is Diff for many files, by path, without those that Diff has an error for. It starts git once for all the files of
// a folder, as far as that can be done.
func (w *Workspace) Diffs(ctx context.Context, files []ChangedFile) map[string]FileDiff {
	inFolder := make(map[*folderView][]ChangedFile, len(w.folders))
	for _, file := range files {
		if i, rest, fromRest, err := w.findChange(file.Path, file.From); err == nil {
			f := w.folders[i]
			inFolder[f] = append(inFolder[f], ChangedFile{Path: rest, From: fromRest})
		}
	}
	found, _, _ := askAll(w, func(f *folderView) ([]FileDiff, error) { return f.diffs(ctx, inFolder[f]) })
	out := make(map[string]FileDiff, len(files))
	for i, diffs := range found {
		for _, diff := range diffs {
			diff.Path = w.shown(i, diff.Path)
			out[diff.Path] = diff
		}
	}
	return out
}

// Files returns paths matching query in any folder, ranked by closeness, clamped to [1, 200].
func (w *Workspace) Files(ctx context.Context, query string, limit int) (FileList, error) {
	lists, _, err := askAll(w, func(f *folderView) ([]string, error) { return f.allFiles(ctx) })
	if err != nil {
		return FileList{}, err
	}
	all := lists[0]
	if len(lists) > 1 {
		all = nil // each list is shared with other requests
		for i, list := range lists {
			for _, rel := range list {
				all = append(all, w.shown(i, rel))
			}
		}
	}
	return FileList{
		Files: RankPaths(all, query, max(1, min(limit, 200))),
		Total: len(all),
	}, nil
}

// Preview safely reads up to MaxPreviewBytes of a regular file inside the workspace.
func (w *Workspace) Preview(_ context.Context, file string) (FilePreview, error) {
	i, rest, err := w.find(file)
	if err != nil {
		return FilePreview{}, err
	}
	preview, err := w.folders[i].preview(rest)
	if err != nil {
		return FilePreview{}, err
	}
	preview.Path = w.shown(i, preview.Path)
	return preview, nil
}

// folderView is what a Workspace reads in one of its folders. Its paths are relative to that folder.
type folderView struct {
	dir string

	mu          sync.Mutex
	cachedAt    time.Time
	cachedPaths []string
	inFlight    *inFlightListing
}

type inFlightListing struct {
	done  chan struct{}
	paths []string
	err   error
}

func (f *folderView) relative(p string) (string, error) {
	outside := &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That path is outside the workspace."}
	target, err := tools.ResolveInsideByName(f.dir, p)
	if err != nil {
		return "", outside
	}
	rootAbs, err := filepath.Abs(f.dir)
	if err != nil {
		return "", outside
	}
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil || rel == "" || rel == "." {
		return "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "A file path is required."}
	}
	// The directory holding it is checked through links too, because git reads right through a Windows
	// junction. The path itself may be a link: a diff shows the link, and preview checks where it leads.
	if _, err := tools.ResolveInside(f.dir, filepath.Dir(target)); err != nil {
		return "", outside
	}
	return filepath.ToSlash(rel), nil
}

// changes returns git status inside the folder (never running repository fsmonitor hooks).
func (f *folderView) changes(ctx context.Context) (FolderChanges, error) {
	prefix, inRepo, err := repoPrefix(ctx, f.dir)
	if errors.Is(err, errGitMissing) {
		return FolderChanges{Git: false, Reason: "no-git", Files: []ChangedFile{}}, nil
	}
	if err != nil {
		return FolderChanges{}, err
	}
	if !inRepo {
		return FolderChanges{Git: false, Reason: "no-repo", Files: []ChangedFile{}}, nil
	}
	res, err := runGit(ctx, f.dir, []string{"status", "--porcelain=v1", "-z", "--branch", "--untracked-files=all", "--", "."})
	if err != nil {
		return FolderChanges{}, err
	}
	return ParseStatus(res.stdout, prefix), nil
}

// diffBase is what a diff of the folder starts from: the last commit, or what is staged for the first one. prefix is the
// path of the folder in its repository.
func (f *folderView) diffBase(ctx context.Context) (base, prefix string, err error) {
	// It prints the prefix even if there is no commit yet, which is code 1.
	res, err := runGit(ctx, f.dir, []string{"rev-parse", "--show-prefix", "--verify", "-q", "HEAD"}, 0, 1, 128)
	if err != nil && !errors.Is(err, errGitMissing) {
		return "", "", err
	}
	if err != nil || res.code == 128 {
		return "", "", &WorkspaceError{Code: WorkspaceErrNotFound, Message: "This workspace is not a git repository."}
	}
	prefix, _, _ = strings.Cut(res.stdout, "\n")
	if res.code != 0 {
		return "--cached", strings.TrimSpace(prefix), nil
	}
	return "HEAD", strings.TrimSpace(prefix), nil
}

// diffPaths is what git has to compare for the diff of file: the path it had before, if it moved, and its own.
func (f *folderView) diffPaths(file, from string) ([]string, error) {
	path, err := f.relative(file)
	if err != nil || from == "" {
		return []string{path}, err
	}
	before, err := f.relative(from)
	return []string{before, path}, err
}

func (f *folderView) runDiff(ctx context.Context, base string, paths []string) (gitResult, error) {
	return runGit(ctx, f.dir, slices.Concat([]string{"diff"}, diffFlags, []string{base, "--"}, paths))
}

func newFileDiff(path, text string) FileDiff {
	diff, truncated := truncateDiffText(text, MaxDiffChars)
	return FileDiff{Path: path, Diff: diff, Truncated: truncated}
}

func (f *folderView) diff(ctx context.Context, file, from string) (FileDiff, error) {
	paths, err := f.diffPaths(file, from)
	if err != nil {
		return FileDiff{}, err
	}
	base, _, err := f.diffBase(ctx)
	if err != nil {
		return FileDiff{}, err
	}
	return f.diffOne(ctx, base, paths)
}

// diffOne is the diff of the file with those diffPaths.
func (f *folderView) diffOne(ctx context.Context, base string, paths []string) (FileDiff, error) {
	out, err := f.runDiff(ctx, base, paths)
	if err != nil {
		return FileDiff{}, err
	}
	path := paths[len(paths)-1]
	if strings.TrimSpace(out.stdout) == "" {
		untracked, uerr := runGit(ctx, f.dir, []string{"ls-files", "--others", "--exclude-standard", "-z", "--", path})
		if uerr == nil && untracked.stdout != "" {
			noIdxArgs := slices.Concat([]string{"diff"}, diffFlags, []string{"--no-index", "--", "/dev/null", path})
			if noIdxOut, nerr := runGit(ctx, f.dir, noIdxArgs, 0, 1); nerr == nil {
				out = noIdxOut
			}
		}
	}
	return newFileDiff(path, out.stdout), nil
}

// diffs is the diffs of files, in no order. One run of git is for all of them. A file that its output does not name as
// expected is asked for by itself: one that is not tracked, that has a quote in its name, or that git pairs with another.
func (f *folderView) diffs(ctx context.Context, files []ChangedFile) ([]FileDiff, error) {
	if len(files) == 0 {
		return nil, nil
	}
	base, prefix, err := f.diffBase(ctx)
	if err != nil {
		return nil, err
	}
	var all []string
	wanted := make(map[string][]string, len(files)) // the diffPaths of a file, by the line its diff starts with
	for _, file := range files {
		paths, err := f.diffPaths(file.Path, file.From)
		if err != nil {
			continue
		}
		all = append(all, paths...)
		wanted["diff --git a/"+prefix+paths[0]+" b/"+prefix+paths[len(paths)-1]] = paths
	}
	if len(all) == 0 {
		return nil, nil // git would take no path for all of them
	}
	texts := make(map[string]string, len(wanted))
	if res, err := f.runDiff(ctx, base, all); err == nil {
		for _, part := range splitDiff(res.stdout, len(res.stdout) >= gitMaxOutput) {
			header, _, _ := strings.Cut(part, "\n")
			texts[header] += part // a file that became a link has two
		}
	}

	var out []FileDiff
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, diffsAtOnce)
	add := func(diff FileDiff) {
		mu.Lock()
		defer mu.Unlock()
		out = append(out, diff)
	}
	for header, paths := range wanted {
		if text, ok := texts[header]; ok {
			add(newFileDiff(paths[len(paths)-1], text))
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if diff, err := f.diffOne(ctx, base, paths); err == nil {
				add(diff)
			}
		})
	}
	wg.Wait()
	return out, nil
}

// splitDiff takes the output of git diff apart, by file. If the output was cut off, the last part is left out. No line of
// a file can be taken for the start of a part: all of them have a sign in front.
func splitDiff(out string, cutOff bool) []string {
	var parts []string
	start, at := 0, 0
	for line := range strings.SplitAfterSeq(out, "\n") {
		if at > start && (strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "* Unmerged path ")) {
			parts = append(parts, out[start:at])
			start = at
		}
		at += len(line)
	}
	if !cutOff {
		parts = append(parts, out[start:])
	}
	return parts
}

func (f *folderView) allFiles(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	if f.cachedPaths != nil && time.Since(f.cachedAt) < filesTTL {
		cached := f.cachedPaths
		f.mu.Unlock()
		return cached, nil
	}
	if f.inFlight != nil {
		fl := f.inFlight
		f.mu.Unlock()
		<-fl.done
		return fl.paths, fl.err
	}
	fl := &inFlightListing{done: make(chan struct{})}
	f.inFlight = fl
	f.mu.Unlock()

	paths, err := f.readListing(ctx)

	f.mu.Lock()
	if err == nil {
		f.cachedPaths = paths
		f.cachedAt = time.Now()
	}
	f.inFlight = nil
	fl.paths = paths
	fl.err = err
	close(fl.done)
	f.mu.Unlock()

	return paths, err
}

func (f *folderView) readListing(ctx context.Context) ([]string, error) {
	var (
		wg      sync.WaitGroup
		listed  gitResult
		listErr error
		deleted gitResult
		delErr  error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		listed, listErr = runGit(ctx, f.dir, []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}, 0, 128)
	}()
	go func() {
		defer wg.Done()
		deleted, delErr = runGit(ctx, f.dir, []string{"ls-files", "-z", "--deleted"}, 0, 128)
	}()
	wg.Wait()

	if listErr == nil && listed.code == 0 {
		gone := make(map[string]struct{})
		if delErr == nil && deleted.code == 0 {
			for p := range strings.SplitSeq(deleted.stdout, "\x00") {
				if p != "" {
					gone[p] = struct{}{}
				}
			}
		}
		seen := make(map[string]struct{})
		var files []string
		for p := range strings.SplitSeq(listed.stdout, "\x00") {
			if p == "" {
				continue
			}
			if _, isGone := gone[p]; isGone {
				continue
			}
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			files = append(files, p)
		}
		sort.Strings(files)
		if len(files) > MaxListedFiles {
			files = files[:MaxListedFiles]
		}
		if files == nil {
			return []string{}, nil
		}
		return files, nil
	}
	if listErr != nil && !errors.Is(listErr, errGitMissing) {
		return nil, listErr
	}
	rootAbs, err := filepath.Abs(f.dir)
	if err != nil {
		rootAbs = filepath.Clean(f.dir)
	}
	return walkWorkspaceFiles(rootAbs), nil
}

func (f *folderView) preview(file string) (FilePreview, error) {
	rel, err := f.relative(file)
	if err != nil {
		return FilePreview{}, err
	}
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrInvalid, Message: "Git's own files are not shown."}
	}

	rootAbs, err := filepath.Abs(f.dir)
	if err != nil {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That path is outside the workspace."}
	}
	root, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrNotFound, Message: "No such file."}
	}
	joined := filepath.Join(root, filepath.FromSlash(rel))
	realTarget, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrNotFound, Message: "No such file."}
	}
	back, err := filepath.Rel(root, realTarget)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) || filepath.IsAbs(back) {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That path is outside the workspace."}
	}

	info, err := os.Lstat(realTarget)
	if err != nil {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrNotFound, Message: "No such file."}
	}
	if !info.Mode().IsRegular() {
		return FilePreview{}, &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That is not a file."}
	}

	src, err := os.Open(realTarget)
	if err != nil {
		return FilePreview{}, err
	}
	defer src.Close()

	toRead := min(info.Size(), int64(MaxPreviewBytes))
	buf := make([]byte, toRead)
	n, err := io.ReadFull(src, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return FilePreview{}, err
	}
	data := buf[:n]
	probe := data
	if len(probe) > 8000 {
		probe = probe[:8000]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return FilePreview{
			Path:      rel,
			Content:   "",
			Binary:    true,
			Size:      info.Size(),
			Truncated: false,
		}, nil
	}
	return FilePreview{
		Path:      rel,
		Content:   string(data),
		Binary:    false,
		Size:      info.Size(),
		Truncated: info.Size() > int64(len(data)),
	}, nil
}
