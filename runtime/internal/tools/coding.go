package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	MaxReadChars           = 200_000
	MaxEditBytes           = 2_000_000
	MaxGrepMatches         = 100
	MaxToolOutputChars     = 30_000
	DefaultCommandTimeout  = 60 * time.Second
	DefaultMaxCommandBytes = 1024 * 1024
	killGraceDelay         = 200 * time.Millisecond
	// readFileBytes is enough for more than MaxReadChars characters, however wide each one is.
	readFileBytes = MaxReadChars*utf8.UTFMax + 1
)

var secretEnvNames = map[string]struct{}{
	"ANTHROPIC_API_KEY":    {},
	"ANTHROPIC_AUTH_TOKEN": {},
	"GEMINI_API_KEY":       {},
	"GOOGLE_API_KEY":       {},
	"OPENAI_API_KEY":       {},
	"OPENAI_ADMIN_KEY":     {},
}

// CommandEnv returns a clean copy of env (defaulting to os.Environ()) with known LLM credentials removed.
func CommandEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, secret := secretEnvNames[strings.ToUpper(name)]; secret {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func clipToolText(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "\n…[truncated]"
}

// readFileHead returns at most limit bytes from the start of a regular file; name is what errors call it.
// Anything else is refused before it is opened: opening a FIFO waits for a writer.
func readFileHead(path, name string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file.", name)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

var errNoWorkspace = errors.New("This tool requires a workspace directory (cwd).")

// toolRoots is the folders a tool works in: those it was made for, else the session's.
func toolRoots(bound, session []types.WorkspaceRoot) []types.WorkspaceRoot {
	if len(bound) > 0 {
		return bound
	}
	return session
}

// toolPath resolves a path given to a tool. shown is what the result calls it: the path as it was given or, in a
// session with several folders, one that starts with the folder's name.
func toolPath(roots []types.WorkspaceRoot, given string) (abs, shown string, err error) {
	resolved, err := ResolveWorkspacePath(roots, given)
	if err != nil {
		return "", "", err
	}
	if len(roots) > 1 {
		given = resolved.String()
	}
	return resolved.Abs, given, nil
}

// CodingOptions configures CreateCodingTools and CreateCodingPack.
type CodingOptions struct {
	// Roots are the folders the tools work in. Tools made without any use those of the session that calls them.
	Roots           []types.WorkspaceRoot
	CommandTimeout  time.Duration
	MaxCommandBytes int
}

// CreateWorkspaceTools builds the 5 workspace filesystem tools, sandboxed by ResolveWorkspacePath. With several folders
// they are described differently: every path starts with the name of one.
func CreateWorkspaceTools(opts CodingOptions) []*core.Tool {
	pathNote := "Path relative to the workspace root"
	listNote := "Directory relative to the workspace root"
	searchNote := "File or directory to search, relative to the workspace root"
	if len(opts.Roots) > 1 {
		names := types.RootNames(opts.Roots)
		pathNote = fmt.Sprintf("Path that starts with the name of a workspace folder (%s), such as `%s/README.md`", names, opts.Roots[0].Name)
		listNote = fmt.Sprintf("Directory, starting with the name of a workspace folder (%s); `.` lists the folders", names)
		searchNote = fmt.Sprintf("File or directory to search, starting with the name of a workspace folder (%s); `.` searches all of them", names)
	}

	readFileTool := &core.Tool{
		Name:         "read_file",
		Description:  "Read a UTF-8 text file inside the workspace.",
		Risk:         core.RiskRead,
		Capabilities: []core.ToolCapability{core.CapFSRead},
		Concurrency:  core.ConcurrencyParallel,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": pathNote,
				},
			},
			"required":             []string{"path"},
			"additionalProperties": false,
		},
		Run: func(_ context.Context, input map[string]any, tctx core.ToolContext) (types.ToolOutput, error) {
			target, shown, err := toolPath(toolRoots(opts.Roots, tctx.Roots), core.InputString(input, "path"))
			if err != nil {
				return types.ToolOutput{}, err
			}
			raw, err := readFileHead(target, shown, readFileBytes)
			if err != nil {
				return types.ToolOutput{}, err
			}
			// What grep skips as binary.
			if bytes.IndexByte(raw[:min(len(raw), BinaryProbeBytes)], 0) >= 0 {
				return types.ToolOutput{}, fmt.Errorf("%s is not a text file (it contains NUL bytes).", shown)
			}
			return types.ToolOutput{Text: clipToolText(string(raw), MaxReadChars)}, nil
		},
	}

	listDirTool := &core.Tool{
		Name:         "list_dir",
		Description:  "List entries of a directory inside the workspace. Directories end with '/'.",
		Risk:         core.RiskRead,
		Capabilities: []core.ToolCapability{core.CapFSRead},
		Concurrency:  core.ConcurrencyParallel,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"default":     ".",
					"description": listNote,
				},
			},
			"additionalProperties": false,
		},
		Run: func(_ context.Context, input map[string]any, tctx core.ToolContext) (types.ToolOutput, error) {
			roots, given := toolRoots(opts.Roots, tctx.Roots), core.InputString(input, "path")
			if len(roots) > 1 && isWorkspaceTop(given) {
				lines := make([]string, len(roots))
				for i, r := range roots {
					lines[i] = r.Name + "/"
				}
				return types.ToolOutput{Text: strings.Join(lines, "\n")}, nil
			}
			target, _, err := toolPath(roots, given)
			if err != nil {
				return types.ToolOutput{}, err
			}
			entries, err := os.ReadDir(target)
			if err != nil {
				return types.ToolOutput{}, err
			}
			if len(entries) == 0 {
				return types.ToolOutput{Text: "(empty)"}, nil
			}
			lines := make([]string, len(entries))
			for i, e := range entries {
				name := e.Name()
				if e.IsDir() {
					name += "/"
				}
				lines[i] = name
			}
			return types.ToolOutput{Text: strings.Join(lines, "\n")}, nil
		},
	}

	grepTool := &core.Tool{
		Name:        "grep",
		Description: "Search file contents in the workspace with a regular expression (RE2 linear-time syntax, matched against one line at a time). Returns one `path:line: text` line per match, with paths you can pass to read_file. Skips .git and node_modules, binary files, files over 1 MB, and symbolic links.",
		Risk:        core.RiskRead,
		Capabilities: []core.ToolCapability{
			core.CapFSRead,
		},
		Concurrency: core.ConcurrencyParallel,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"pattern": map[string]any{
					"type":        "string",
					"minLength":   1,
					"description": "Regular expression, e.g. `function\\s+\\w+`",
				},
				"path": map[string]any{
					"type":        "string",
					"default":     ".",
					"description": searchNote,
				},
				"include": map[string]any{
					"type":        "string",
					"description": "Glob over paths below `path`, e.g. `*.ts` (any depth) or `src/**/*.tsx`; supports * ** ? {a,b}",
				},
				"ignore_case": map[string]any{
					"type":    "boolean",
					"default": false,
				},
			},
			"required":             []string{"pattern"},
			"additionalProperties": false,
		},
		Run: func(ctx context.Context, input map[string]any, tctx core.ToolContext) (types.ToolOutput, error) {
			roots, given := toolRoots(opts.Roots, tctx.Roots), core.InputString(input, "path")
			var targets []SearchTarget
			if len(roots) > 1 && isWorkspaceTop(given) {
				for _, r := range roots {
					targets = append(targets, SearchTarget{Path: r.Path, Below: r.Name})
				}
			} else {
				resolved, err := ResolveWorkspacePath(roots, given)
				if err != nil {
					return types.ToolOutput{}, err
				}
				name := resolved.Rel
				if len(roots) > 1 {
					name = resolved.String()
				}
				targets = []SearchTarget{{Path: resolved.Abs, Name: name}}
			}
			res, err := RunSearch(ctx, SearchOptions{
				Targets:    targets,
				Pattern:    core.InputString(input, "pattern"),
				IgnoreCase: core.InputBool(input, "ignore_case", false),
				Include:    core.InputString(input, "include"),
				MaxMatches: MaxGrepMatches,
			})
			if err != nil {
				return types.ToolOutput{}, err
			}
			return types.ToolOutput{Text: FormatSearchResult(res, MaxGrepMatches)}, nil
		},
	}

	writeFileTool := &core.Tool{
		Name:         "write_file",
		Description:  "Create or overwrite a UTF-8 text file inside the workspace.",
		Risk:         core.RiskWrite,
		Capabilities: []core.ToolCapability{core.CapFSWrite},
		Concurrency:  core.ConcurrencySequential,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": pathNote,
				},
				"contents": map[string]any{
					"type": "string",
				},
			},
			"required":             []string{"path", "contents"},
			"additionalProperties": false,
		},
		Run: func(_ context.Context, input map[string]any, tctx core.ToolContext) (types.ToolOutput, error) {
			contents := core.InputString(input, "contents")
			target, shown, err := toolPath(toolRoots(opts.Roots, tctx.Roots), core.InputString(input, "path"))
			if err != nil {
				return types.ToolOutput{}, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return types.ToolOutput{}, err
			}
			if err := os.WriteFile(target, []byte(contents), 0o644); err != nil {
				return types.ToolOutput{}, err
			}
			return types.ToolOutput{Text: fmt.Sprintf("wrote %d chars to %s", len([]rune(contents)), shown)}, nil
		},
	}

	editFileTool := &core.Tool{
		Name:         "edit_file",
		Description:  "Edit an existing UTF-8 text file in the workspace by replacing an exact string. old_string must match the file exactly (whitespace and indentation included) and be unique: include enough surrounding lines to make it so, or set replace_all to change every occurrence. Prefer this over write_file for changes to existing files, and read the file first.",
		Risk:         core.RiskWrite,
		Capabilities: []core.ToolCapability{core.CapFSWrite},
		Concurrency:  core.ConcurrencySequential,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": pathNote,
				},
				"old_string": map[string]any{
					"type":        "string",
					"description": "The exact text to replace",
				},
				"new_string": map[string]any{
					"type":        "string",
					"description": "The replacement text; may be empty to delete",
				},
				"replace_all": map[string]any{
					"type":        "boolean",
					"default":     false,
					"description": "Replace every occurrence instead of requiring a unique match",
				},
			},
			"required":             []string{"path", "old_string", "new_string"},
			"additionalProperties": false,
		},
		Run: func(_ context.Context, input map[string]any, tctx core.ToolContext) (types.ToolOutput, error) {
			target, shown, err := toolPath(toolRoots(opts.Roots, tctx.Roots), core.InputString(input, "path"))
			if err != nil {
				return types.ToolOutput{}, err
			}
			buf, err := readFileHead(target, shown, MaxEditBytes+1)
			if err != nil {
				return types.ToolOutput{}, err
			}
			if len(buf) > MaxEditBytes {
				return types.ToolOutput{}, fmt.Errorf("%s is too large to edit (limit %d bytes).", shown, MaxEditBytes)
			}
			if bytes.IndexByte(buf, 0) >= 0 || !utf8.Valid(buf) {
				return types.ToolOutput{}, fmt.Errorf("%s is not a UTF-8 text file, so it cannot be edited safely.", shown)
			}
			edit, err := ApplyEdit(
				string(buf),
				core.InputString(input, "old_string"),
				core.InputString(input, "new_string"),
				core.InputBool(input, "replace_all", false),
			)
			if err != nil {
				return types.ToolOutput{}, err
			}
			if err := os.WriteFile(target, []byte(edit.Text), 0o644); err != nil {
				return types.ToolOutput{}, err
			}
			if edit.Count == 1 {
				return types.ToolOutput{Text: fmt.Sprintf("Edited %s: replaced 1 occurrence at line %d.", shown, edit.Line)}, nil
			}
			return types.ToolOutput{Text: fmt.Sprintf("Edited %s: replaced %d occurrences (the first at line %d).", shown, edit.Count, edit.Line)}, nil
		},
	}

	return []*core.Tool{readFileTool, listDirTool, grepTool, writeFileTool, editFileTool}
}

// CreateExecTools builds the workspace shell execution tool (`run_command`).
func CreateExecTools(opts CodingOptions) []*core.Tool {
	cmdTimeout := opts.CommandTimeout
	if cmdTimeout <= 0 {
		cmdTimeout = DefaultCommandTimeout
	}
	maxCmdBytes := opts.MaxCommandBytes
	if maxCmdBytes <= 0 {
		maxCmdBytes = DefaultMaxCommandBytes
	}

	description := "Run a shell command in the workspace root (60s timeout). Returns stdout, stderr and the exit code."
	properties := map[string]any{
		"command": map[string]any{"type": "string"},
	}
	required := []string{"command"}
	if len(opts.Roots) > 1 {
		description = "Run a shell command in a workspace folder (60s timeout). Returns stdout, stderr and the exit code."
		properties["cwd"] = map[string]any{
			"type": "string",
			"description": fmt.Sprintf("Where to run it: the name of a workspace folder (%s) or a directory below one, such as `%s/src`",
				types.RootNames(opts.Roots), opts.Roots[0].Name),
		}
		required = append(required, "cwd")
	}

	runCommandTool := &core.Tool{
		Name:         "run_command",
		Description:  description,
		Risk:         core.RiskExec,
		Capabilities: []core.ToolCapability{core.CapExec},
		Concurrency:  core.ConcurrencySequential,
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             required,
			"additionalProperties": false,
		},
		Run: func(ctx context.Context, input map[string]any, tctx core.ToolContext) (types.ToolOutput, error) {
			roots := toolRoots(opts.Roots, tctx.Roots)
			dir := types.RootsCwd(roots)
			switch {
			case dir == "":
				return types.ToolOutput{}, errNoWorkspace
			case len(roots) > 1:
				var shown string
				var err error
				if dir, shown, err = toolPath(roots, core.InputString(input, "cwd")); err != nil {
					return types.ToolOutput{}, err
				}
				if info, err := os.Stat(dir); err != nil || !info.IsDir() {
					return types.ToolOutput{}, fmt.Errorf("%s is not a folder.", shown)
				}
			}
			return executeShellCommand(ctx, dir, core.InputString(input, "command"), cmdTimeout, maxCmdBytes, tctx.OnUpdate)
		},
	}

	return []*core.Tool{runCommandTool}
}

// CreateCodingTools builds the 6 workspace coding tools optionally bound to opts.Roots.
func CreateCodingTools(opts CodingOptions) []*core.Tool {
	out := CreateWorkspaceTools(opts)
	out = append(out, CreateExecTools(opts)...)
	return out
}

func executeShellCommand(
	ctx context.Context,
	root, command string,
	timeout time.Duration,
	maxBytes int,
	onUpdate func(types.ToolUpdate),
) (types.ToolOutput, error) {
	if ctx != nil && ctx.Err() != nil {
		return types.ToolOutput{}, ctx.Err()
	}

	cmd := newShellCommand(root, command, CommandEnv(nil))
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return types.ToolOutput{}, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return types.ToolOutput{}, err
	}

	proc, err := startManagedCmd(cmd)
	if err != nil {
		fallback := "exit ?\n\n[stderr]\n" + err.Error()
		return types.ToolOutput{Text: clipToolText(fallback, MaxToolOutputChars)}, nil
	}
	defer proc.Close()

	var (
		mu           sync.Mutex
		stdoutBuf    strings.Builder
		stderrBuf    strings.Builder
		outDec       utf8StreamDecoder
		errDec       utf8StreamDecoder
		totalBytes   int
		overflow     bool
		overflowOnce sync.Once
		overflowCh   = make(chan struct{})
		timedOut     bool
		aborted      bool
	)

	emitText := func(text string) {
		if text != "" && onUpdate != nil {
			t := text
			onUpdate(types.ToolUpdate{Text: &t})
		}
	}

	readPipe := func(r io.Reader, isErr bool, wg *sync.WaitGroup) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				mu.Lock()
				alreadyStopped := overflow || aborted || timedOut
				if !alreadyStopped {
					totalBytes += n
					if totalBytes > maxBytes {
						overflow = true
						mu.Unlock()
						proc.KillTree()
						overflowOnce.Do(func() { close(overflowCh) })
						// Drain any remaining pipe reads after kill
						continue
					}
					var text string
					if isErr {
						text = errDec.Write(chunk)
						stderrBuf.WriteString(text)
					} else {
						text = outDec.Write(chunk)
						stdoutBuf.WriteString(text)
					}
					mu.Unlock()
					emitText(text)
				} else {
					mu.Unlock()
				}
			}
			if rerr != nil {
				return
			}
		}
	}

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go readPipe(stdoutPipe, false, &pipeWG)
	go readPipe(stderrPipe, true, &pipeWG)

	waitDone := make(chan error, 1)
	go func() {
		pipeWG.Wait()
		waitDone <- cmd.Wait()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var waitErr error
	var baseDone <-chan struct{}
	if ctx != nil {
		baseDone = ctx.Done()
	}

	select {
	case waitErr = <-waitDone:
	case <-overflowCh:
		select {
		case waitErr = <-waitDone:
		case <-time.After(killGraceDelay):
			proc.Close()
		}
	case <-timer.C:
		mu.Lock()
		timedOut = true
		mu.Unlock()
		proc.KillTree()
		select {
		case waitErr = <-waitDone:
		case <-time.After(killGraceDelay):
			proc.Close()
		}
	case <-baseDone:
		mu.Lock()
		aborted = true
		mu.Unlock()
		proc.KillTree()
		select {
		case <-waitDone: //nolint:errcheck // the process was killed on purpose; how it exited is not the result
		case <-time.After(killGraceDelay):
			proc.Close()
		}
		return types.ToolOutput{}, ctx.Err()
	}

	mu.Lock()
	outTail := outDec.Flush()
	if outTail != "" {
		stdoutBuf.WriteString(outTail)
	}
	errTail := errDec.Flush()
	if errTail != "" {
		stderrBuf.WriteString(errTail)
	}
	isOverflow := overflow
	isTimedOut := timedOut
	stdoutText := stdoutBuf.String()
	stderrText := stderrBuf.String()
	mu.Unlock()

	emitText(outTail)
	emitText(errTail)

	if isOverflow {
		msg := fmt.Sprintf("[output exceeded %d byte limit]", maxBytes)
		if maxBytes == DefaultMaxCommandBytes {
			msg = "[output exceeded 1 MiB limit]"
		}
		if stderrText != "" {
			stderrText += "\n" + msg
		} else {
			stderrText = msg
		}
	}
	if isTimedOut {
		msg := fmt.Sprintf("[timed out after %.0fs]", timeout.Seconds())
		if timeout == DefaultCommandTimeout {
			msg = "[timed out after 60s]"
		}
		if stderrText != "" {
			stderrText += "\n" + msg
		} else {
			stderrText = msg
		}
	}

	exitCodeStr := "?"
	exitCodeOK := false
	if waitErr == nil {
		exitCodeStr = "0"
		exitCodeOK = true
	} else if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		code := cmd.ProcessState.ExitCode()
		exitCodeStr = fmt.Sprintf("%d", code)
		exitCodeOK = code == 0
	}

	if exitCodeOK && !isOverflow && !isTimedOut {
		extra := ""
		if stderrText != "" {
			extra = "\n[stderr]\n" + stderrText
		}
		return types.ToolOutput{Text: clipToolText("exit 0\n"+stdoutText+extra, MaxToolOutputChars)}, nil
	}

	errDetail := stderrText
	if errDetail == "" {
		if waitErr != nil {
			errDetail = waitErr.Error()
		} else {
			errDetail = "command failed"
		}
	}
	return types.ToolOutput{Text: clipToolText(fmt.Sprintf("exit %s\n%s\n[stderr]\n%s", exitCodeStr, stdoutText, errDetail), MaxToolOutputChars)}, nil
}

// CreateWorkspacePack packages CreateWorkspaceTools (5 sandboxed FS tools, no exec) as a mountable CapabilityPack bound
// to opts.Roots.
func CreateWorkspacePack(opts CodingOptions) *core.CapabilityPack {
	const use = "Use the workspace tools to read, organize, and save intermediate drafts or final outputs (such as Markdown, HTML, JSON, CSV, or text files) inside %s. Shell command execution is not enabled in this workspace."
	return &core.CapabilityPack{
		ID:          "workspace",
		Description: "Read, search, organize, and write files inside a workspace directory.",
		Tools:       CreateWorkspaceTools(opts),
		Prompt:      describeWorkspace("Workspace", opts.Roots, use),
		Resources:   map[string]any{"cwd": types.RootsCwd(opts.Roots)},
	}
}

// describeWorkspace is a pack's prompt: the folders, then what to do in them, with %s standing for them.
func describeWorkspace(label string, roots []types.WorkspaceRoot, use string) string {
	if len(roots) > 1 {
		return core.DescribeFolders(roots) + " " + fmt.Sprintf(use, "these folders")
	}
	return fmt.Sprintf("%s: %s (platform: %s). ", label, types.RootsCwd(roots), runtime.GOOS) + fmt.Sprintf(use, "this directory")
}

// CreateExecPack packages CreateExecTools (`run_command`) as a mountable CapabilityPack for coding mode.
func CreateExecPack(opts CodingOptions) *core.CapabilityPack {
	where, verify := types.RootsCwd(opts.Roots), "use run_command to verify builds and tests"
	if len(opts.Roots) > 1 {
		where = "the workspace folders (" + types.RootNames(opts.Roots) + ")"
		verify += " in the folder they belong to"
	}
	return &core.CapabilityPack{
		ID:          "exec",
		Description: "Run shell commands inside the coding workspace.",
		Tools:       CreateExecTools(opts),
		Prompt: fmt.Sprintf(
			"Coding mode is enabled in %s: prefer targeted edits with edit_file after reading files, %s, and keep the workspace clean of stray scratch files.",
			where, verify,
		),
	}
}

// CreateCodingPack packages CreateCodingTools as a mountable CapabilityPack bound to opts.Roots.
func CreateCodingPack(opts CodingOptions) *core.CapabilityPack {
	return &core.CapabilityPack{
		ID:          "coding",
		Description: "Inspect, search, edit files and run commands inside a workspace directory.",
		Tools:       CreateCodingTools(opts),
		Prompt:      describeWorkspace("Coding workspace", opts.Roots, "Use the workspace tools to inspect and change files inside %s."),
		Resources:   map[string]any{"cwd": types.RootsCwd(opts.Roots)},
	}
}

// BuiltinTools returns default unbound coding tools, which work in each call's ToolContext.Roots. Their descriptions are
// for a session with one folder.
func BuiltinTools() []*core.Tool {
	return CreateCodingTools(CodingOptions{})
}
