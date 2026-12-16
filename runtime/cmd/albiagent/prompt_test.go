package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func TestPromptHeadlessContinueResumeAndTSInterop(t *testing.T) {
	var reqMu sync.Mutex
	var recordedRequests []map[string]any
	step := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)

		reqMu.Lock()
		step++
		curStep := step
		recordedRequests = append(recordedRequests, parsed)
		reqMu.Unlock()

		w.Header().Set("content-type", "text/event-stream")
		reply := fmt.Sprintf("reply-%d", curStep)
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\n", reply)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	workDir := filepath.Join(root, "work")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(workDir, 0o700)

	providersJSON := fmt.Sprintf(`{
  "providers": {
    "mock": {
      "name": "Mock OpenAI",
      "api": "openai-completions",
      "baseURL": %q,
      "auth": "none",
      "defaultModel": "gpt-mock"
    }
  }
}
`, srv.URL+"/v1")
	if err := os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providersJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. First headless --prompt run creates and persists a session
	var out1, err1 bytes.Buffer
	args1, err := parseRootArgs([]string{"--provider", "mock", "--cwd", workDir, "--config-dir", cfgDir, "--prompt", "hello first"})
	if err != nil {
		t.Fatal(err)
	}
	code1 := RunPromptCommand(context.Background(), args1, PromptIO{
		Stdout:           &out1,
		Stderr:           &err1,
		WorkingDir:       workDir,
		ConfigDir:        cfgDir,
		DisableProtector: true,
	})
	if code1 != 0 || out1.String() != "reply-1\n" {
		t.Fatalf("run 1 failed: code=%d out=%q err=%q", code1, out1.String(), err1.String())
	}

	// Verify 1 session was saved
	sessFiles, err := os.ReadDir(filepath.Join(cfgDir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	var sessionID string
	for _, f := range sessFiles {
		if before, ok := strings.CutSuffix(f.Name(), ".jsonl"); ok {
			sessionID = before
		}
	}
	if sessionID == "" {
		t.Fatalf("expected saved session .jsonl file")
	}

	// 2. --continue --prompt loads prior conversation and sends full history
	var out2, err2 bytes.Buffer
	args2, err := parseRootArgs([]string{"--continue", "--cwd", workDir, "--config-dir", cfgDir, "--prompt", "second turn"})
	if err != nil {
		t.Fatal(err)
	}
	code2 := RunPromptCommand(context.Background(), args2, PromptIO{
		Stdout:           &out2,
		Stderr:           &err2,
		WorkingDir:       workDir,
		ConfigDir:        cfgDir,
		DisableProtector: true,
	})
	if code2 != 0 || out2.String() != "reply-2\n" {
		t.Fatalf("run 2 failed: code=%d out=%q err=%q", code2, out2.String(), err2.String())
	}
	reqMu.Lock()
	msgs2 := recordedRequests[1]["messages"].([]any)
	reqMu.Unlock()
	// system + user1 + assistant1 + user2 = 4 messages
	if len(msgs2) != 4 {
		t.Fatalf("expected 4 messages on --continue, got %d (%+v)", len(msgs2), msgs2)
	}

	// 3. --resume <id> --no-save --prompt does not alter the saved session file
	jsonlPath := filepath.Join(cfgDir, "sessions", sessionID+".jsonl")
	beforeNoSave, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}

	var out3, err3 bytes.Buffer
	args3, err := parseRootArgs([]string{"--resume", sessionID, "--no-save", "--cwd", workDir, "--config-dir", cfgDir, "--prompt", "ephemeral turn"})
	if err != nil {
		t.Fatal(err)
	}
	code3 := RunPromptCommand(context.Background(), args3, PromptIO{
		Stdout:           &out3,
		Stderr:           &err3,
		WorkingDir:       workDir,
		ConfigDir:        cfgDir,
		DisableProtector: true,
	})
	if code3 != 0 || out3.String() != "reply-3\n" {
		t.Fatalf("run 3 failed: code=%d out=%q err=%q", code3, out3.String(), err3.String())
	}
	afterNoSave, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeNoSave, afterNoSave) {
		t.Fatalf("expected --no-save not to modify %s", jsonlPath)
	}
}

// lockedVaultWithLocalProvider sets up a config folder with a passphrase vault that holds a key for the
// built-in openai provider, and a provider on the same server that needs no key. Each has its own path.
func lockedVaultWithLocalProvider(t *testing.T, baseURL string) (cfgDir, pass string) {
	t.Helper()
	cfgDir, pass = t.TempDir(), "prompt-locked-pass"
	providers := fmt.Sprintf(`{"providers":{
  "openai": {"baseURL": %q, "defaultModel": "cloud-model"},
  "local": {"name": "Local", "api": "openai-completions", "baseURL": %q, "auth": "none", "defaultModel": "local-model"}
}}`, baseURL+"/cloud/v1", baseURL+"/local/v1")
	if err := os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providers), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: cfgDir, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := vstore.Initialize(ctx, &pass); err != nil {
		t.Fatal(err)
	}
	key := "sk-cloud"
	if err := vstore.UpdateProvider(ctx, "openai", vault.ProviderPatch{APIKey: &key}); err != nil {
		t.Fatal(err)
	}
	vstore.Lock()
	return cfgDir, pass
}

func TestPromptAsksForThePassphraseBeforeChoosingAProvider(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfgDir, pass := lockedVaultWithLocalProvider(t, srv.URL)

	run := func(interactive bool, flags ...string) (code, asked int, stderr string) {
		args, err := parseRootArgs(append([]string{"--no-workspace", "--config-dir", cfgDir, "--prompt", "hi"}, flags...))
		if err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		code = RunPromptCommand(context.Background(), args, PromptIO{
			Stdout: &out, Stderr: &errOut, WorkingDir: t.TempDir(), ConfigDir: cfgDir, DisableProtector: true,
			Interactive:  interactive,
			PromptHidden: func(string) (string, error) { asked++; return pass, nil },
		})
		return code, asked, errOut.String()
	}

	if code, asked, stderr := run(true); code != 0 || asked != 1 || !slices.Equal(paths, []string{"/cloud/v1/chat/completions"}) {
		t.Fatalf("locked vault: code=%d asked=%d paths=%v stderr=%s", code, asked, paths, stderr)
	}
	// Nobody can type the passphrase here. Running on another provider unasked would be worse than stopping.
	paths = nil
	if code, _, stderr := run(false); code != 1 || len(paths) != 0 || !strings.Contains(stderr, "--provider") {
		t.Fatalf("locked vault without a terminal: code=%d paths=%v stderr=%s", code, paths, stderr)
	}
	if code, asked, stderr := run(false, "--provider", "local"); code != 0 || asked != 0 || !slices.Equal(paths, []string{"/local/v1/chat/completions"}) {
		t.Fatalf("--provider local: code=%d asked=%d paths=%v stderr=%s", code, asked, paths, stderr)
	}
}

func TestInteractiveModesTakeAModelWhileTheVaultIsLocked(t *testing.T) {
	cfgDir, _ := lockedVaultWithLocalProvider(t, "http://127.0.0.1:1")
	vstore, err := vault.Open(context.Background(), vault.VaultStoreOptions{Dir: cfgDir, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)
	var notes []string
	prov, model, errMsg := resolveInteractiveProvider(rootCLIArgs{model: "m-asked"}, nil, reg, vstore, cfg, func(n string) { notes = append(notes, n) })
	if errMsg != "" || prov != "" || model != "m-asked" {
		t.Fatalf("got provider %q, model %q, error %q", prov, model, errMsg)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "m-asked") {
		t.Fatalf("expected one note about the waiting model, got %v", notes)
	}
}

func TestPromptFlagValidation(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := runMain([]string{"--continue", "--resume", "abc"}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for --continue + --resume, got %d", code)
	}
	errBuf.Reset()
	if code := runMain([]string{"--prompt", "hi", "--tui"}, &out, &errBuf); code != 2 {
		t.Fatalf("expected exit 2 for --prompt + --tui, got %d", code)
	}
}

// Arguments that would be ignored are refused, so a typo never passes silently.
func TestArgumentsThatWouldBeIgnoredAreRefused(t *testing.T) {
	cfgDir := t.TempDir()
	// A stray argument can be anything, a pasted key included, so it must not come back.
	const stray = "stray-argument-0123456789"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--config-dir", cfgDir, "--prompt", "hi", stray}, "unexpected argument"},
		{[]string{"--config-dir", cfgDir, "--prompt", "hi", "--", stray}, "unexpected argument"},
		// A headless run starts no panel.
		{[]string{"--config-dir", cfgDir, "--prompt", "hi", "--port", "8080"}, "--port cannot be used together with --prompt"},
		{[]string{"--config-dir", cfgDir, "--prompt", "hi", "--port=nonsense"}, "--port cannot be used together with --prompt"},
	} {
		var out, errBuf bytes.Buffer
		if code := runMain(c.args, &out, &errBuf); code != 2 || !strings.Contains(errBuf.String(), c.want) {
			t.Errorf("%q: exit %d, %q", c.args[2:], code, errBuf.String())
		}
		if strings.Contains(errBuf.String()+out.String(), stray) {
			t.Errorf("%q: the argument was echoed", c.args[2:])
		}
	}
	// A script that always passes it keeps working.
	if mode, err := ResolveCLIMode(rootCLIArgs{prompt: strPtrTest("hi"), noPanel: true}, false); err != nil || mode != ModePrompt {
		t.Errorf("--prompt --no-panel: mode %q, %v", mode, err)
	}
}

func TestPromptWithCodingToolsAndSkills(t *testing.T) {
	var mu sync.Mutex
	var reqCount int
	var firstReqSystem string
	var toolNames []string
	var lastToolResults []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)

		mu.Lock()
		reqCount++
		step := reqCount
		if step == 1 {
			if msgs, ok := parsed["messages"].([]any); ok {
				for _, mr := range msgs {
					if m, ok := mr.(map[string]any); ok && m["role"] == "system" {
						firstReqSystem, _ = m["content"].(string)
						break
					}
				}
			}
			if toolsRaw, ok := parsed["tools"].([]any); ok {
				for _, tr := range toolsRaw {
					if m, ok := tr.(map[string]any); ok {
						if fn, ok := m["function"].(map[string]any); ok {
							if n, _ := fn["name"].(string); n != "" {
								toolNames = append(toolNames, n)
							}
						}
					}
				}
			}
		} else if step == 4 {
			if msgs, ok := parsed["messages"].([]any); ok {
				for _, mr := range msgs {
					m, _ := mr.(map[string]any)
					if m["role"] == "tool" {
						lastToolResults = append(lastToolResults, fmt.Sprint(m["content"]))
					}
				}
			}
		}
		mu.Unlock()

		w.Header().Set("content-type", "text/event-stream")
		switch step {
		case 1:
			// Call grep and read_skill (both read-only, allowed without --yolo)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"type\":\"function\",\"function\":{\"name\":\"grep\",\"arguments\":\"{\\\"pattern\\\":\\\"SECRET_MARKER\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		case 2:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc2\",\"type\":\"function\",\"function\":{\"name\":\"read_skill\",\"arguments\":\"{\\\"name\\\":\\\"guide\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		case 3:
			// Attempt edit_file -> without --yolo this asks approval and is denied headlessly
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc3\",\"type\":\"function\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"note.txt\\\",\\\"old_string\\\":\\\"SECRET_MARKER\\\",\\\"new_string\\\":\\\"UPDATED\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	workDir := filepath.Join(root, "work")
	skillDir := filepath.Join(workDir, ".albiagent", "skills", "guide")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(filepath.Join(workDir, "note.txt"), []byte("line 1\nSECRET_MARKER\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\ndescription: Workspace guide\n---\nGUIDE_BODY_TEXT\n"), 0o644)

	providersJSON := fmt.Sprintf(`{"providers":{"mock":{"name":"Mock","api":"openai-completions","baseURL":%q,"auth":"none","defaultModel":"m1"}}}`, srv.URL+"/v1")
	_ = os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(providersJSON), 0o600)

	// 1. Without --yolo: grep + read_skill succeed, edit_file is denied cleanly
	var out1, err1 bytes.Buffer
	args1, err := parseRootArgs([]string{"--provider", "mock", "--cwd", workDir, "--config-dir", cfgDir, "--prompt", "check workspace"})
	if err != nil {
		t.Fatal(err)
	}
	code1 := RunPromptCommand(context.Background(), args1, PromptIO{
		Stdout:           &out1,
		Stderr:           &err1,
		WorkingDir:       workDir,
		ConfigDir:        cfgDir,
		SkillsDir:        filepath.Join(root, "empty-skills"),
		McpConfigFile:    filepath.Join(root, "missing-mcp.json"),
		DisableProtector: true,
	})
	if code1 != 0 || out1.String() != "done\n" {
		t.Fatalf("unexpected non-yolo run: code=%d out=%q err=%q", code1, out1.String(), err1.String())
	}
	noteBytes, _ := os.ReadFile(filepath.Join(workDir, "note.txt"))
	if strings.Contains(string(noteBytes), "UPDATED") {
		t.Fatalf("edit_file must be denied in headless non-yolo mode")
	}

	mu.Lock()
	sys := firstReqSystem
	names := append([]string(nil), toolNames...)
	results := append([]string(nil), lastToolResults...)
	mu.Unlock()

	if !strings.Contains(sys, "Workspace guide") || strings.Contains(sys, "GUIDE_BODY_TEXT") {
		t.Fatalf("unexpected L0 skills prompt in CLI session: %s", sys)
	}
	if !strings.Contains(strings.Join(names, ","), "read_file") ||
		!strings.Contains(strings.Join(names, ","), "grep") ||
		!strings.Contains(strings.Join(names, ","), "spawn_subagent") ||
		!strings.Contains(strings.Join(names, ","), "read_skill") {
		t.Fatalf("missing default packs in CLI tools: %v", names)
	}
	if len(results) != 3 || !strings.Contains(results[0], "note.txt:2: SECRET_MARKER") || !strings.Contains(results[1], "GUIDE_BODY_TEXT") {
		t.Fatalf("unexpected grep/read_skill tool results: %+v", results)
	}

	// 2. With --yolo: edit_file executes and updates disk
	srvYolo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		msgs, _ := parsed["messages"].([]any)
		w.Header().Set("content-type", "text/event-stream")
		if len(msgs) <= 2 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_e\",\"type\":\"function\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"note.txt\\\",\\\"old_string\\\":\\\"SECRET_MARKER\\\",\\\"new_string\\\":\\\"UPDATED\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		} else {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"edited\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srvYolo.Close()

	cfgYolo := filepath.Join(root, "config-yolo")
	_ = os.MkdirAll(cfgYolo, 0o700)
	_ = os.WriteFile(filepath.Join(cfgYolo, "providers.json"), []byte(fmt.Sprintf(`{"providers":{"mock":{"name":"Mock","api":"openai-completions","baseURL":%q,"auth":"none","defaultModel":"m1"}}}`, srvYolo.URL+"/v1")), 0o600)

	var out2, err2 bytes.Buffer
	args2, _ := parseRootArgs([]string{"--provider", "mock", "--cwd", workDir, "--config-dir", cfgYolo, "--yolo", "--prompt", "edit workspace"})
	code2 := RunPromptCommand(context.Background(), args2, PromptIO{
		Stdout:           &out2,
		Stderr:           &err2,
		WorkingDir:       workDir,
		ConfigDir:        cfgYolo,
		DisableProtector: true,
	})
	if code2 != 0 || out2.String() != "edited\n" {
		t.Fatalf("unexpected yolo run: code=%d out=%q err=%q", code2, out2.String(), err2.String())
	}
	noteBytes2, _ := os.ReadFile(filepath.Join(workDir, "note.txt"))
	if !strings.Contains(string(noteBytes2), "UPDATED") {
		t.Fatalf("expected UPDATED in note.txt after --yolo edit, got %q", string(noteBytes2))
	}
}
