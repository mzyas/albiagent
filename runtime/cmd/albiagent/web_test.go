package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func strPtrTest(s string) *string { return &s }

func TestResolveCLIModeAndParsePort(t *testing.T) {
	if m, err := ResolveCLIMode(rootCLIArgs{prompt: strPtrTest("hi")}, true); err != nil || m != ModePrompt {
		t.Fatalf("expected prompt mode, got %v err=%v", m, err)
	}
	if m, err := ResolveCLIMode(rootCLIArgs{web: true}, true); err != nil || m != ModeWeb {
		t.Fatalf("expected explicit web mode in TTY, got %v err=%v", m, err)
	}
	if m, err := ResolveCLIMode(rootCLIArgs{}, false); err != nil || m != ModeWeb {
		t.Fatalf("expected non-TTY default web mode, got %v err=%v", m, err)
	}
	if m, err := ResolveCLIMode(rootCLIArgs{}, true); err != nil || m != ModeTUI {
		t.Fatalf("expected TTY default tui mode, got %v err=%v", m, err)
	}

	conflicts := []struct {
		args  rootCLIArgs
		isTTY bool
		want  string
	}{
		{rootCLIArgs{tui: true, web: true}, true, "--tui and --web"},
		{rootCLIArgs{prompt: strPtrTest("x"), tui: true}, true, "--tui cannot be used"},
		{rootCLIArgs{prompt: strPtrTest("x"), web: true}, true, "--web cannot be used"},
		{rootCLIArgs{noPanel: true, web: true}, true, "--no-panel and --web"},
		{rootCLIArgs{noPanel: true}, true, "--no-panel only makes sense"},
		{rootCLIArgs{tui: true}, false, "requires an interactive terminal"},
		{rootCLIArgs{port: strPtrTest("8080")}, true, "--port cannot be used in TUI mode"},
	}
	for _, tc := range conflicts {
		if _, err := ResolveCLIMode(tc.args, tc.isTTY); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected error containing %q for %+v (tty=%v), got %v", tc.want, tc.args, tc.isTTY, err)
		}
	}

	if p, err := ParsePort(nil); err != nil || p != 0 {
		t.Fatalf("nil port expected 0, got %d err=%v", p, err)
	}
	if p, err := ParsePort(strPtrTest("4321")); err != nil || p != 4321 {
		t.Fatalf("expected 4321, got %d err=%v", p, err)
	}
	for _, bad := range []string{"", "-1", "70000", "abc"} {
		if _, err := ParsePort(strPtrTest(bad)); err == nil {
			t.Fatalf("expected error for bad port %q", bad)
		}
	}
}

func TestWebCommandEndToEnd(t *testing.T) {
	srvBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"web reply ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srvBackend.Close()

	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	workDir := filepath.Join(root, "work")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(workDir, 0o755)

	providersJSON := fmt.Sprintf(`{"providers":{"mock":{"name":"Mock","api":"openai-completions","baseURL":%q,"auth":"none","defaultModel":"m1"}}}`, srvBackend.URL+"/v1")
	_ = os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providersJSON), 0o600)

	args, err := parseRootArgs([]string{"--web", "--provider", "mock", "--cwd", workDir, "--config-dir", cfgDir})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan string, 1)
	var outBuf, errBuf bytes.Buffer
	var outMu sync.Mutex
	safeOut := &syncWriter{mu: &outMu, buf: &outBuf}
	safeErr := &syncWriter{mu: &outMu, buf: &errBuf}

	doneCh := make(chan int, 1)
	go func() {
		doneCh <- RunWebCommand(ctx, args, WebIO{
			Stdout:           safeOut,
			Stderr:           safeErr,
			WorkingDir:       workDir,
			ConfigDir:        cfgDir,
			PanelHTML:        []byte("<!doctype html><title>go web panel</title>"),
			DisableProtector: true,
			OnReady: func(panelURL string) {
				readyCh <- panelURL
			},
		})
	}()

	var panelURL string
	select {
	case panelURL = <-readyCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("web command failed to start within 5s (err=%s)", safeErr.String())
	}

	u, err := url.Parse(panelURL)
	if err != nil {
		t.Fatal(err)
	}
	tok := u.Query().Get("token")
	base := u.Scheme + "://" + u.Host

	// Fetch panel HTML
	resHTML, err := http.Get(panelURL)
	if err != nil {
		t.Fatal(err)
	}
	htmlBytes, _ := io.ReadAll(resHTML.Body)
	_ = resHTML.Body.Close()
	if resHTML.StatusCode != http.StatusOK || !strings.Contains(string(htmlBytes), "go web panel") {
		t.Fatalf("unexpected panel HTML: code=%d body=%s", resHTML.StatusCode, string(htmlBytes))
	}

	// Attach SSE and trigger send command
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events?token="+url.QueryEscape(tok), nil)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseRes.Body.Close()

	evCh := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(sseRes.Body)
		for sc.Scan() {
			line := sc.Text()
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				evCh <- after
			}
		}
	}()

	// Wait for snapshot event first
	deadline := time.After(4 * time.Second)
	for {
		select {
		case raw := <-evCh:
			if strings.Contains(raw, `"type":"snapshot"`) {
				goto snapOK
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE snapshot")
		}
	}
snapOK:

	cmdReq, _ := http.NewRequest(http.MethodPost, base+"/command?token="+url.QueryEscape(tok), strings.NewReader(`{"type":"send","text":"hello web"}`))
	cmdReq.Header.Set("Content-Type", "application/json")
	cmdRes, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = cmdRes.Body.Close()
	if cmdRes.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /command expected 202, got %d", cmdRes.StatusCode)
	}

	var gotAssistantEnd bool
	deadline2 := time.After(4 * time.Second)
	for !gotAssistantEnd {
		select {
		case raw := <-evCh:
			if strings.Contains(raw, `"type":"assistant_end"`) && strings.Contains(raw, "web reply ok") {
				gotAssistantEnd = true
			}
		case <-deadline2:
			t.Fatal("timed out waiting for assistant_end SSE event")
		}
	}

	// Shutdown cleanly & verify saved session on disk
	cancel()
	select {
	case exitCode := <-doneCh:
		if exitCode != 0 {
			t.Fatalf("expected exit 0 from RunWebCommand, got %d (err=%s)", exitCode, safeErr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunWebCommand did not exit promptly after context cancel")
	}

	banner := safeOut.String()
	if !strings.Contains(banner, "GUI panel: http://127.0.0.1:") || !strings.Contains(banner, "Albiagent kernel running") {
		t.Fatalf("unexpected CLI web banner: %s", banner)
	}

	ss := store.NewSessionStore(filepath.Join(cfgDir, "sessions"))
	list, err := ss.List(store.ListFilter{Folder: workDir})
	if err != nil || len(list) != 1 || list[0].MessageCount != 2 {
		t.Fatalf("expected persisted web session with 2 messages, got %+v err=%v", list, err)
	}
	var _ json.RawMessage
}

// --cwd may be written relative to where the command runs, as with --prompt.
func TestInteractiveModesAcceptARelativeCwd(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	cfgDir := filepath.Join(root, "config")
	// An unknown provider stops each command soon after its workspace check.
	args, err := parseRootArgs([]string{"--cwd", "work", "--provider", "nope", "--config-dir", cfgDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, run := range map[string]func(stderr io.Writer) int{
		"--web": func(stderr io.Writer) int {
			return RunWebCommand(ctx, args, WebIO{Stdout: io.Discard, Stderr: stderr, DisableProtector: true})
		},
		"--tui": func(stderr io.Writer) int {
			return RunTuiCommand(ctx, args, TuiIO{Stderr: stderr, DisableProtector: true})
		},
	} {
		var errBuf bytes.Buffer
		if code := run(&errBuf); code != 1 || !strings.Contains(errBuf.String(), `unknown provider "nope"`) {
			t.Errorf("%s --cwd work: exit %d, %q", name, code, errBuf.String())
		}
	}
}

type syncWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestWebStartsWithNoModelWhenVaultEmptyAndDetectsFirstConfigured(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1) Empty vault -> web starts with "no model configured" and does not default to anthropic/claude.
	emptyCfgDir := filepath.Join(root, "cfg-empty")
	args, err := parseRootArgs([]string{"--web", "--cwd", workDir, "--config-dir", emptyCfgDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var outMu sync.Mutex
	var outBuf, errBuf bytes.Buffer
	safeOut := &syncWriter{mu: &outMu, buf: &outBuf}
	safeErr := &syncWriter{mu: &outMu, buf: &errBuf}
	readyCh := make(chan string, 1)
	doneCh := make(chan int, 1)
	go func() {
		doneCh <- RunWebCommand(ctx, args, WebIO{
			Stdout:           safeOut,
			Stderr:           safeErr,
			DisableProtector: true,
			PanelHTML:        []byte("<html></html>"),
			OnReady:          func(u string) { readyCh <- u },
		})
	}()
	select {
	case <-readyCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatalf("empty vault web did not start: err=%s", safeErr.String())
	}
	cancel()
	if code := <-doneCh; code != 0 {
		t.Fatalf("expected exit 0, got %d (%s)", code, safeErr.String())
	}
	banner := safeOut.String()
	if !strings.Contains(banner, "Albiagent kernel running (no model configured)") {
		t.Fatalf("expected 'no model configured' banner, got:\n%s", banner)
	}
	if strings.Contains(banner, "anthropic") || strings.Contains(banner, "claude") {
		t.Fatalf("empty vault banner must not default to anthropic/claude, got:\n%s", banner)
	}

	// 2) Vault with only openai configured -> web selects openai and its saved model.
	oaiCfgDir := filepath.Join(root, "cfg-openai")
	prot := vault.NewMemoryKeyProtector(true)
	vstore, err := vault.Open(context.Background(), vault.VaultStoreOptions{
		Dir:       oaiCfgDir,
		Protector: prot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vstore.Initialize(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	oaiKey := "sk-openai-detect"
	oaiModel := "gpt-5-mini"
	oaiEffort := "low"
	if err := vstore.UpdateProvider(context.Background(), "openai", vault.ProviderPatch{
		APIKey:         &oaiKey,
		Model:          &oaiModel,
		ThinkingEffort: &oaiEffort,
	}); err != nil {
		t.Fatal(err)
	}

	args2, err := parseRootArgs([]string{"--web", "--cwd", workDir, "--config-dir", oaiCfgDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	var outMu2 sync.Mutex
	var outBuf2, errBuf2 bytes.Buffer
	safeOut2 := &syncWriter{mu: &outMu2, buf: &outBuf2}
	safeErr2 := &syncWriter{mu: &outMu2, buf: &errBuf2}
	readyCh2 := make(chan string, 1)
	doneCh2 := make(chan int, 1)
	go func() {
		doneCh2 <- RunWebCommand(ctx2, args2, WebIO{
			Stdout:    safeOut2,
			Stderr:    safeErr2,
			Protector: prot,
			PanelHTML: []byte("<html></html>"),
			OnReady:   func(u string) { readyCh2 <- u },
		})
	}()
	select {
	case <-readyCh2:
	case <-time.After(5 * time.Second):
		cancel2()
		t.Fatalf("openai vault web did not start: err=%s", safeErr2.String())
	}
	cancel2()
	if code := <-doneCh2; code != 0 {
		t.Fatalf("expected exit 0, got %d (%s)", code, safeErr2.String())
	}
	banner2 := safeOut2.String()
	if !strings.Contains(banner2, "Albiagent kernel running (openai · gpt-5-mini)") {
		t.Fatalf("expected openai · gpt-5-mini banner, got:\n%s", banner2)
	}
}
