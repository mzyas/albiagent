package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

type tuiHarness struct {
	root     string
	cwd      string
	vstore   *vault.VaultStore
	manager  *server.SessionManager
	secrets  *vault.SecretManager
	managed  *server.ManagedSession
	terminal *MemoryTerminalIO
}

func setupTuiHarness(t *testing.T, steps []provider.ScriptStep, extra map[string]types.Provider) *tuiHarness {
	t.Helper()
	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	cwd := filepath.Join(root, "work")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cwd, "README.md"), []byte("# demo\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("Follow conventions.\n"), 0o644)

	vstore, err := vault.Open(context.Background(), vault.VaultStoreOptions{
		Dir:       cfgDir,
		Protector: vault.NewMemoryKeyProtector(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	reg := provider.NewRegistry()
	mainProv := provider.NewScriptedProvider(steps, "scripted")
	reg.Register("scripted", func() types.Provider { return mainProv })
	factories := map[string]provider.ProviderFactory{
		"scripted": func(provider.ResolvedProviderConfig) types.Provider { return mainProv },
	}
	for id, prov := range extra {
		p := prov
		reg.Register(id, func() types.Provider { return p })
		factories[id] = func(provider.ResolvedProviderConfig) types.Provider { return p }
	}

	manager := server.NewSessionManager(server.ManagerOptions{
		Registry:         reg,
		Tools:            tools.BuiltinTools(),
		Provider:         "scripted",
		DefaultFolders:   []string{cwd},
		DisableSubagents: true,
	})
	managed, err := manager.Create(context.Background(), server.CreateSessionOptions{
		Folders:  []string{cwd},
		Provider: "scripted",
	})
	if err != nil {
		t.Fatal(err)
	}

	secrets := vault.NewSecretManager(vault.SecretManagerOptions{
		Vault:  vstore,
		Config: cfg,
		Hook:   server.NewSecretSyncHook(manager, reg, factories),
	})
	untrack := server.TrackSecrets(manager, secrets)
	t.Cleanup(func() {
		untrack()
		_ = manager.Dispose(context.Background())
		secrets.Dispose()
		vstore.Lock()
	})

	term := NewMemoryTerminalIO(MemoryTerminalOptions{Columns: 90, Rows: 28})
	return &tuiHarness{
		root:     root,
		cwd:      cwd,
		vstore:   vstore,
		manager:  manager,
		secrets:  secrets,
		managed:  managed,
		terminal: term,
	}
}

func waitUntil(t *testing.T, label string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", label)
}

func TestRunTuiStreamingApprovalFocusGuardCommandsAndCleanup(t *testing.T) {
	otherProv := provider.NewScriptedProvider([]provider.ScriptStep{{Text: "from other"}}, "other")
	h := setupTuiHarness(t, []provider.ScriptStep{
		{Text: "Hello from **TUI**"},
		{ToolCalls: []provider.ScriptedToolCall{{Name: "write_file", Input: map[string]any{"path": "denied.txt", "contents": "no"}}}},
		{ToolCalls: []provider.ScriptedToolCall{{Name: "write_file", Input: map[string]any{"path": "note.txt", "contents": "hi"}}}},
		{Text: "File written."},
	}, map[string]types.Provider{"other": otherProv})

	var mu sync.Mutex
	var controller TuiController
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunTui(context.Background(), TuiOptions{
			Manager:          h.manager,
			Secrets:          h.secrets,
			InitialSessionID: h.managed.ID,
			InitialNotices:   []string{"boot notice"},
			Terminal:         h.terminal,
			OnReady: func(c TuiController) {
				mu.Lock()
				controller = c
				mu.Unlock()
			},
		})
	}()

	waitUntil(t, "controller ready", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return controller != nil
	})
	if !h.terminal.RawMode() {
		t.Fatal("expected rawMode=true on start")
	}
	if out := h.terminal.Output(); !strings.Contains(out, PASTE_ON) || !strings.Contains(out, "boot notice") {
		t.Fatalf("missing paste-on or boot notice: %q", out)
	}

	// 1. Basic message send
	h.terminal.EmitData("hello world\r")
	waitUntil(t, "first reply committed", func() bool {
		return strings.Contains(h.terminal.Output(), "Hello from TUI")
	})

	// 2. The keys answer a request while the message box is empty; what is typed into the box does not
	screen := func() string { return screenOf(h.terminal.Output()) }
	h.terminal.EmitData("create file\r")
	waitUntil(t, "first request", func() bool {
		return strings.Contains(screen(), "needs you · write denied.txt") && strings.Contains(screen(), "[a] Allow")
	})
	h.terminal.EmitData("d")
	waitUntil(t, "second request", func() bool { return strings.Contains(screen(), "needs you · write note.txt") })
	h.terminal.EmitData("\x1b[Zxbc") // Shift+Tab: back to the message box
	waitUntil(t, "the letters are for the message", func() bool {
		return strings.Contains(screen(), "› xbc") && strings.Contains(screen(), "[^Y] Allow")
	})
	h.terminal.EmitData("asd\x1b[13;2u")
	waitUntil(t, "the message", func() bool { return strings.Contains(screen(), "› xbcasd") })
	if h.managed.Session.PendingApprovals() != 1 {
		t.Fatal("letters typed into the message box must not answer the request")
	}

	// Ctrl+Y approves regardless of composer contents
	h.terminal.EmitData("\x19")
	waitUntil(t, "tool completed and reply finished", func() bool {
		return strings.Contains(h.terminal.Output(), "File written.")
	})
	data, err := os.ReadFile(filepath.Join(h.cwd, "note.txt"))
	if err != nil || string(data) != "hi" {
		t.Fatalf("expected note.txt == 'hi', got %q err=%v", string(data), err)
	}
	h.terminal.EmitData("\x7f\x15") // the second line, then the first with Ctrl+U

	// 3. @file completion via Tab
	h.terminal.EmitData("check @READ")
	waitUntil(t, "@file completion popup", func() bool {
		return strings.Contains(h.terminal.Output(), "README.md")
	})
	h.terminal.EmitData("\t")
	waitUntil(t, "@file completion applied", func() bool {
		return strings.Contains(h.terminal.Output(), "@README.md ")
	})
	h.terminal.EmitData("\x15")

	// 4. Local slash commands
	h.terminal.EmitData("/context\r")
	waitUntil(t, "/context output", func() bool {
		return strings.Contains(h.terminal.Output(), "AGENTS.md")
	})

	h.terminal.EmitData("/model other\r")
	waitUntil(t, "/model switched", func() bool {
		return strings.Contains(h.terminal.Output(), "Switched to other")
	})
	if h.managed.Session.ProviderID() != "other" {
		t.Fatalf("expected provider=other, got %s", h.managed.Session.ProviderID())
	}

	h.terminal.EmitData("/clear\r")
	waitUntil(t, "/clear reset", func() bool {
		return strings.Contains(h.terminal.Output(), "Conversation updated.")
	})

	h.terminal.EmitData("/new\r")
	waitUntil(t, "/new created second session", func() bool {
		return len(h.manager.Sessions()) == 2
	})

	// 5. Exit restores raw mode & terminal flags
	h.terminal.EmitData("/exit\r")
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("RunTui failed: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("RunTui did not exit after /exit")
	}

	if h.terminal.RawMode() {
		t.Fatal("expected rawMode=false on exit")
	}
	if out := h.terminal.Output(); !strings.Contains(out, PASTE_OFF) || !strings.Contains(out, SHOW_CURSOR) {
		t.Fatalf("missing terminal cleanup escapes on exit: %q", out)
	}
}

type funcProvider struct {
	id           string
	defaultModel string
	run          func(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error)
}

func (f *funcProvider) ID() string           { return f.id }
func (f *funcProvider) DefaultModel() string { return f.defaultModel }
func (f *funcProvider) RunTurn(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
	return f.run(ctx, req, onEvent)
}

func TestRunTuiSteerFollowUpCompletionEscAbortRetryAndDoubleCtrlC(t *testing.T) {
	var mu sync.Mutex
	stepCount := 0
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	fourthEntered := make(chan struct{})

	slowProv := &funcProvider{
		id:           "scripted",
		defaultModel: "m1",
		run: func(ctx context.Context, _ types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
			mu.Lock()
			stepCount++
			step := stepCount
			mu.Unlock()

			switch step {
			case 1:
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "working..."})
				close(firstEntered)
				select {
				case <-releaseFirst:
				case <-ctx.Done():
				}
				return types.TurnResult{
					Message:    types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: "working... done"}}},
					StopReason: types.StopReasonEndTurn,
					Usage:      types.Usage{InputTokens: 1, OutputTokens: 1},
				}, nil
			case 2:
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "steered reply"})
				return types.TurnResult{
					Message:    types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: "steered reply"}}},
					StopReason: types.StopReasonEndTurn,
					Usage:      types.Usage{InputTokens: 1, OutputTokens: 1},
				}, nil
			case 3:
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "followup reply"})
				return types.TurnResult{
					Message:    types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: "followup reply"}}},
					StopReason: types.StopReasonEndTurn,
					Usage:      types.Usage{InputTokens: 1, OutputTokens: 1},
				}, nil
			case 4:
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "abortable..."})
				close(fourthEntered)
				<-ctx.Done()
				return types.TurnResult{}, ctx.Err()
			case 5:
				return types.TurnResult{}, context.DeadlineExceeded
			default:
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "retried ok"})
				return types.TurnResult{
					Message:    types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: "retried ok"}}},
					StopReason: types.StopReasonEndTurn,
					Usage:      types.Usage{InputTokens: 1, OutputTokens: 1},
				}, nil
			}
		},
	}

	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	cwd := filepath.Join(root, "work")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "README.md"), []byte("# demo\n"), 0o644)

	vstore, err := vault.Open(context.Background(), vault.VaultStoreOptions{
		Dir:       cfgDir,
		Protector: vault.NewMemoryKeyProtector(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	reg := provider.NewRegistry().Register("scripted", func() types.Provider { return slowProv })
	manager := server.NewSessionManager(server.ManagerOptions{
		Registry:         reg,
		Tools:            tools.BuiltinTools(),
		Provider:         "scripted",
		DefaultFolders:   []string{cwd},
		DisableSubagents: true,
	})
	managed, err := manager.Create(context.Background(), server.CreateSessionOptions{Folders: []string{cwd}, Provider: "scripted"})
	if err != nil {
		t.Fatal(err)
	}
	secrets := vault.NewSecretManager(vault.SecretManagerOptions{Vault: vstore, Config: cfg})
	defer func() {
		_ = manager.Dispose(context.Background())
		secrets.Dispose()
		vstore.Lock()
	}()

	term := NewMemoryTerminalIO(MemoryTerminalOptions{Columns: 90, Rows: 24})
	var readyMu sync.Mutex
	var ctrl TuiController
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunTui(context.Background(), TuiOptions{
			Manager:          manager,
			Secrets:          secrets,
			InitialSessionID: managed.ID,
			Terminal:         term,
			OnReady: func(c TuiController) {
				readyMu.Lock()
				ctrl = c
				readyMu.Unlock()
			},
		})
	}()

	waitUntil(t, "ready", func() bool {
		readyMu.Lock()
		defer readyMu.Unlock()
		return ctrl != nil
	})

	// Start slow turn, test Esc closes @file completion without aborting, and /new is blocked while running
	term.EmitData("start\r")
	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}

	term.EmitData("@READ")
	waitUntil(t, "@file completion shown while running", func() bool {
		return strings.Contains(term.Output(), "README.md")
	})
	term.EmitData("\x1b")
	waitUntil(t, "completion dismissed", func() bool {
		return !strings.Contains(term.LastWrite(), "README.md")
	})
	if managed.Session.Status() != "running" {
		t.Fatal("Esc closing completion must not abort running turn")
	}
	term.EmitData("\x15")

	term.EmitData("/new\r")
	waitUntil(t, "/new blocked while running", func() bool {
		return strings.Contains(term.Output(), "Wait for the running turn to finish")
	})
	if len(manager.Sessions()) != 1 {
		t.Fatal("/new must not create session while running")
	}

	// Queue multi-line steer (Shift+Enter + Enter) and follow-up (Alt+Enter), then release
	term.EmitData("steer1\x1b[13;2usteer2\r")
	term.EmitData("follow me\x1b\r")
	waitUntil(t, "queues displayed", func() bool {
		out := term.Output()
		return strings.Contains(out, "steer: steer1 steer2") && strings.Contains(out, "follow-up: follow me")
	})

	close(releaseFirst)
	waitUntil(t, "queues drained", func() bool {
		return strings.Contains(term.Output(), "followup reply") && managed.Session.Status() == "idle"
	})

	// Esc aborts a running turn when no completion menu is open
	term.EmitData("to abort\r")
	select {
	case <-fourthEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("fourth turn did not start")
	}
	term.EmitData("\x1b")
	waitUntil(t, "Esc aborted turn", func() bool {
		return managed.Session.Status() == "idle" && managed.Session.CanRetry()
	})

	// /retry hits error in step 5, then succeeds on step 6
	term.EmitData("/retry\r")
	waitUntil(t, "failed turn ready to retry", func() bool {
		return strings.Contains(term.Output(), "context deadline exceeded") && managed.Session.CanRetry()
	})
	term.EmitData("/retry\r")
	waitUntil(t, "retry succeeded", func() bool {
		return strings.Contains(term.Output(), "retried ok")
	})

	// Double Ctrl+C exits cleanly
	term.EmitData("\x03")
	waitUntil(t, "first Ctrl+C armed exit", func() bool {
		return strings.Contains(term.Output(), "Press Ctrl+C again to exit.")
	})
	term.EmitData("\x03")
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("RunTui failed: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("RunTui did not exit after double Ctrl+C")
	}

	if term.RawMode() {
		t.Fatal("expected rawMode=false")
	}
	if !strings.Contains(term.Output(), PASTE_OFF) {
		t.Fatal("missing PASTE_OFF on exit")
	}
}

// A session with several folders completes files of all of them, and /new starts another session in all of them.
func TestSeveralFoldersInTheTerminal(t *testing.T) {
	h := setupTuiHarness(t, nil, nil)
	h.terminal.Resize(1200, 40) // the paths are not to be wrapped
	docs := filepath.Join(h.root, "docs")
	if err := os.Mkdir(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "guide.md"), []byte("# guide\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	both, err := h.manager.Create(context.Background(), server.CreateSessionOptions{Folders: []string{h.cwd, docs}, WorkspaceMode: types.WorkspaceModeGeneral})
	if err != nil {
		t.Fatal(err)
	}
	done, ready := make(chan error, 1), make(chan struct{})
	go func() {
		done <- RunTui(context.Background(), TuiOptions{
			Manager: h.manager, Secrets: h.secrets, InitialSessionID: both.ID, Terminal: h.terminal,
			OnReady: func(TuiController) { close(ready) },
		})
	}()
	select {
	case <-ready:
	case <-time.After(4 * time.Second):
		t.Fatal("the terminal did not start")
	}

	h.terminal.EmitData("@guide")
	waitUntil(t, "a file of the second folder", func() bool { return strings.Contains(h.terminal.Output(), "docs/guide.md") })
	folders := "general · " + h.cwd + ", " + docs
	shows := func(command, want string) {
		t.Helper()
		h.terminal.ClearWrites()
		h.terminal.EmitData("\x15" + command + "\r")
		// The welcome page has a column of its own, so the paths are wrapped there.
		joined := func(text string) string { return strings.Join(strings.Fields(text), "") }
		waitUntil(t, command+": "+want, func() bool { return strings.Contains(joined(screenOf(h.terminal.Output())), joined(want)) })
	}
	for width, want := range map[int]string{120: "work +1 · general", 1200: folders} {
		h.terminal.Resize(width, 40)
		waitUntil(t, "in the footer: "+want, func() bool {
			rows := strings.Split(screenOf(h.terminal.Output()), "\n")
			return strings.HasSuffix(rows[len(rows)-1], want)
		})
	}
	h.terminal.Resize(1200, 40)
	shows("/workspace", "Workspace: "+folders)
	shows("/context", "Workspace: "+folders)
	h.terminal.EmitData("/new\r")
	waitUntil(t, "/new", func() bool { return len(h.manager.Sessions()) == 3 })
	created := h.manager.Sessions()[2].Session
	if !slices.Equal(created.Roots(), both.Session.Roots()) || created.WorkspaceMode() != types.WorkspaceModeGeneral {
		t.Errorf("/new works in %+v (%s), want %+v", created.Roots(), created.WorkspaceMode(), both.Session.Roots())
	}
	shows("/workspace coding", "Upgraded workspace to coding mode: "+h.cwd+", "+docs)
	more := filepath.Join(t.TempDir(), "more notes")
	if err := os.Mkdir(more, 0o755); err != nil {
		t.Fatal(err)
	}
	shows("/workspace add", "Specify the folder to add")
	shows(`/workspace add "`+more+`"`, "Added to the workspace: "+more+" (coding). Paths now start with work, docs, more notes.")
	if got := h.manager.Sessions()[2].Session.Roots(); len(got) != 3 || got[2].Path != more {
		t.Errorf("/workspace add: %+v", got)
	}
	h.terminal.EmitData("/exit\r")
	if err := <-done; err != nil {
		t.Error(err)
	}
}
