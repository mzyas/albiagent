package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

const (
	cliTestKey    = "sk-ant-cli-0123456789abcdefWXYZ"
	cliOpenAIKey  = "sk-openai-0123456789abcdef"
	cliPassphrase = "correct horse battery staple"
)

type fakeKeysHarness struct {
	out         strings.Builder
	err         strings.Builder
	asked       []string
	stdinReads  int
	prompts     []any
	stdin       string
	interactive bool
}

func (f *fakeKeysHarness) io() KeysIO {
	return KeysIO{
		Stdout:      func(t string) { f.out.WriteString(t) },
		Stderr:      func(t string) { f.err.WriteString(t) },
		Interactive: f.interactive,
		PromptHidden: func(q string) (string, error) {
			f.asked = append(f.asked, q)
			if len(f.prompts) == 0 {
				return "", errCancelled
			}
			next := f.prompts[0]
			f.prompts = f.prompts[1:]
			if err, ok := next.(error); ok {
				return "", err
			}
			return next.(string), nil
		},
		ReadStdin: func() (string, error) {
			f.stdinReads++
			return f.stdin, nil
		},
	}
}

func runKeys(dir string, prot vault.KeyProtector, disableProt bool, argv []string, h *fakeKeysHarness) int {
	return RunKeysCommand(
		argv,
		h.io(),
		func(ctx context.Context) (*vault.VaultStore, error) {
			return vault.Open(ctx, vault.VaultStoreOptions{
				Dir:              dir,
				Protector:        prot,
				DisableProtector: disableProt,
			})
		},
		func(d string) *vault.ProviderConfigStore {
			return vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: d})
		},
	)
}

func TestKeysSetKeepKeyClearAndStatus(t *testing.T) {
	dir := t.TempDir()
	prot := vault.NewMemoryKeyProtector(true)

	h := &fakeKeysHarness{stdin: cliTestKey + "\n"}
	if code := runKeys(dir, prot, false, []string{"set", "anthropic", "--model", "claude-x"}, h); code != 0 {
		t.Fatalf("expected exit 0, got %d stderr=%s", code, h.err.String())
	}
	if !strings.Contains(h.out.String(), "key sk-••••WXYZ · model claude-x") {
		t.Fatalf("unexpected stdout: %s", h.out.String())
	}
	if strings.Contains(h.out.String(), cliTestKey) || strings.Contains(h.err.String(), cliTestKey) {
		t.Fatalf("plaintext key leaked to CLI output")
	}

	// Status shows masked hint
	st := &fakeKeysHarness{}
	if code := runKeys(dir, prot, false, []string{}, st); code != 0 {
		t.Fatalf("status failed: %d %s", code, st.err.String())
	}
	if !strings.Contains(st.out.String(), "Vault: unlocked, master key held by memory") {
		t.Fatalf("unexpected status: %s", st.out.String())
	}

	// --keep-key with --thinking-effort persists and displays thinking effort
	eff := &fakeKeysHarness{}
	if code := runKeys(dir, prot, false, []string{"set", "anthropic", "--keep-key", "--thinking-effort", "medium"}, eff); code != 0 {
		t.Fatalf("expected --keep-key --thinking-effort exit 0, got %d stderr=%s", code, eff.err.String())
	}
	if !strings.Contains(eff.out.String(), "thinking medium") {
		t.Fatalf("expected thinking medium in output, got: %s", eff.out.String())
	}
	effDef := &fakeKeysHarness{}
	if code := runKeys(dir, prot, false, []string{"set", "anthropic", "--keep-key", "--thinking-effort", "default"}, effDef); code != 0 {
		t.Fatalf("expected --keep-key --thinking-effort default exit 0, got %d stderr=%s", code, effDef.err.String())
	}
	if !strings.Contains(effDef.out.String(), "thinking default") {
		t.Fatalf("expected thinking default in output, got: %s", effDef.out.String())
	}

	// --keep-key with --base-url "" clears baseURL
	if code := runKeys(dir, prot, false, []string{"set", "anthropic", "--keep-key", "--base-url", "https://example.test/v1"}, &fakeKeysHarness{}); code != 0 {
		t.Fatalf("expected --keep-key set base-url exit 0")
	}
	if code := runKeys(dir, prot, false, []string{"set", "anthropic", "--keep-key", "--base-url", ""}, &fakeKeysHarness{}); code != 0 {
		t.Fatalf("expected --keep-key clear base-url exit 0")
	}
	vs, _ := vault.Open(context.Background(), vault.VaultStoreOptions{Dir: dir, Protector: prot})
	sec, _ := vs.Read()
	if sec.Providers["anthropic"].BaseURL != "" || sec.Providers["anthropic"].APIKey != cliTestKey {
		t.Fatalf("unexpected provider entry after clear baseURL: %+v", sec.Providers["anthropic"])
	}

	// clear key
	clr := &fakeKeysHarness{}
	if code := runKeys(dir, prot, false, []string{"clear", "anthropic"}, clr); code != 0 {
		t.Fatalf("clear failed: %d %s", code, clr.err.String())
	}
	if !strings.Contains(clr.out.String(), "Removed the anthropic key.") {
		t.Fatalf("unexpected clear output: %s", clr.out.String())
	}
}

func TestKeysPassphraseFlowAndLeakGuard(t *testing.T) {
	dir := t.TempDir()

	// Extra positional arg must exit 2 without echoing the extra arg
	extra := &fakeKeysHarness{}
	if code := runKeys(dir, nil, true, []string{"set", "openai", "sk-leaked-arg"}, extra); code != 2 {
		t.Fatalf("expected exit 2, got %d", code)
	}
	if strings.Contains(extra.err.String(), "sk-leaked-arg") {
		t.Fatalf("extra arg leaked in stderr: %s", extra.err.String())
	}

	// Piped init fails in passphrase mode
	piped := &fakeKeysHarness{stdin: cliOpenAIKey}
	if code := runKeys(dir, nil, true, []string{"set", "openai"}, piped); code != 1 {
		t.Fatalf("expected exit 1 for non-interactive passphrase init, got %d", code)
	}

	// Interactive init + unlock + set
	tty := &fakeKeysHarness{
		interactive: true,
		prompts:     []any{cliPassphrase, cliPassphrase, cliOpenAIKey},
	}
	if code := runKeys(dir, nil, true, []string{"set", "openai"}, tty); code != 0 {
		t.Fatalf("expected interactive init exit 0, got %d stderr=%s", code, tty.err.String())
	}

	// Cancel returns 130
	cancelled := &fakeKeysHarness{
		interactive: true,
		prompts:     []any{errCancelled},
	}
	if code := runKeys(dir, nil, true, []string{"status"}, cancelled); code != 130 {
		t.Fatalf("expected exit 130 on cancel, got %d", code)
	}

	// Unknown provider includes config.error when providers.json is broken
	_ = os.WriteFile(filepath.Join(dir, vault.ProvidersFile), []byte("{bad"), 0o600)
	badCfg := &fakeKeysHarness{}
	if code := runKeys(dir, nil, true, []string{"set", "missing"}, badCfg); code != 2 {
		t.Fatalf("expected exit 2, got %d", code)
	}
	if !strings.Contains(badCfg.err.String(), "providers.json is not valid JSON") {
		t.Fatalf("expected config error attached, got: %s", badCfg.err.String())
	}
}

func TestSessionsCommandListFilterDelete(t *testing.T) {
	root := t.TempDir()
	work1 := filepath.Join(root, "w1")
	work2 := filepath.Join(root, "w2")
	_ = os.MkdirAll(work1, 0o700)
	_ = os.MkdirAll(work2, 0o700)
	ss := store.NewSessionStore(filepath.Join(root, "sessions"))

	r1 := ss.Record("anthropic", "m", types.SingleRoot(work1), store.RecordingOptions{})
	r1.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{ID: "a", At: 1763807445000, Message: types.Message{ID: "a", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "first workspace task"}}}},
	})
	r1.Stop()

	r2 := ss.Record("openai", "m", types.SingleRoot(work2), store.RecordingOptions{})
	r2.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{ID: "b", At: 1763807455000, Message: types.Message{ID: "b", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "second workspace task"}}}},
	})
	r2.Stop()

	var out, errBuf bytes.Buffer
	io := SessionsIO{
		Stdout: func(t string) { out.WriteString(t) },
		Stderr: func(t string) { errBuf.WriteString(t) },
	}

	if code := RunSessionsCommand([]string{"list"}, io, ss, work1); code != 0 {
		t.Fatalf("list failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), r1.ID) || strings.Contains(out.String(), r2.ID) {
		t.Fatalf("unexpected filtered output: %s", out.String())
	}

	out.Reset()
	if code := RunSessionsCommand([]string{"--all"}, io, ss, work1); code != 0 {
		t.Fatalf("list --all failed: %d", code)
	}
	if !strings.Contains(out.String(), r1.ID) || !strings.Contains(out.String(), r2.ID) {
		t.Fatalf("expected both sessions in --all output: %s", out.String())
	}

	out.Reset()
	if code := RunSessionsCommand([]string{"delete", r1.ID}, io, ss, work1); code != 0 {
		t.Fatalf("delete failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Deleted session "+r1.ID) {
		t.Fatalf("unexpected delete output: %s", out.String())
	}
}

// A session with several folders is listed for each of them, with all of them next to it.
func TestSessionsCommandListsSeveralFolders(t *testing.T) {
	root := t.TempDir()
	api, web := filepath.Join(root, "api"), filepath.Join(root, "web")
	env := &resumeEnv{cfgDir: t.TempDir()}
	id := env.saveIn(types.NameRoots([]string{api, web}), types.WorkspaceModeCoding)

	list := func(argv ...string) string {
		var out strings.Builder
		write := func(s string) { out.WriteString(s) }
		if code := RunSessionsCommand(argv, SessionsIO{Stdout: write, Stderr: write}, env.store(), root); code != 0 {
			t.Errorf("%v: exit %d", argv, code)
		}
		return out.String()
	}
	for _, argv := range [][]string{{"--cwd", api}, {"--cwd", web}, {"--all"}} {
		if got := list(argv...); !strings.Contains(got, id) || !strings.Contains(got, api+", "+web+"  hi") {
			t.Errorf("%v: %q, want %s with both folders", argv, got, id)
		}
	}
	if got := list(); strings.Contains(got, id) {
		t.Errorf("listed for the folder above them: %q", got)
	}
}

func TestMainHelpAndVersion(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := runMain([]string{"--help"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "albiagent keys") {
		t.Fatalf("unexpected --help: code=%d out=%s", code, out.String())
	}
	out.Reset()
	if code := runMain([]string{"--version"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), version) {
		t.Fatalf("unexpected --version: code=%d out=%s", code, out.String())
	}
}

func TestCLIWorkspaceModeFlags(t *testing.T) {
	t.Run("valid modes", func(t *testing.T) {
		cases := []struct {
			argv     []string
			wantMode types.WorkspaceMode
		}{
			{[]string{}, ""},
			{[]string{"--no-workspace"}, types.WorkspaceModeNone},
			{[]string{"--workspace-mode=general"}, types.WorkspaceModeGeneral},
			{[]string{"--workspace-mode", "coding"}, types.WorkspaceModeCoding},
			{[]string{"--no-workspace", "--workspace-mode=none"}, types.WorkspaceModeNone},
		}
		for _, tc := range cases {
			parsed, err := parseRootArgs(tc.argv)
			if err != nil {
				t.Fatalf("parseRootArgs(%v) failed: %v", tc.argv, err)
			}
			got, err := resolveCLIWorkspaceMode(parsed)
			if err != nil {
				t.Fatalf("resolveCLIWorkspaceMode(%v) failed: %v", tc.argv, err)
			}
			if got != tc.wantMode {
				t.Fatalf("argv=%v mode=%q, want %q", tc.argv, got, tc.wantMode)
			}
		}
	})

	t.Run("invalid and conflicting flags", func(t *testing.T) {
		badArgs := [][]string{
			{"--workspace-mode=bogus"},
			{"--no-workspace", "--workspace-mode=coding"},
			{"--no-workspace", "--workspace-mode", "general"},
			{"--no-workspace", "--cwd", t.TempDir()},
			{"--workspace-mode=none", "--cwd", t.TempDir()},
		}
		for _, argv := range badArgs {
			parsed, err := parseRootArgs(argv)
			if err != nil {
				continue
			}
			if _, err := resolveCLIWorkspaceMode(parsed); err == nil {
				t.Fatalf("expected error for argv=%v", argv)
			}
		}

		if _, err := parseRootArgs([]string{"--workspace-mode"}); err == nil {
			t.Fatal("expected error for missing --workspace-mode value")
		}
	})
}

func TestCLINoAutoCompactFlag(t *testing.T) {
	on, err := parseRootArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if autoCompactFor(on) == nil {
		t.Fatal("automatic compaction should be on by default")
	}
	off, err := parseRootArgs([]string{"--no-auto-compact"})
	if err != nil {
		t.Fatal(err)
	}
	if !off.noAutoCompact || autoCompactFor(off) != nil {
		t.Fatal("--no-auto-compact did not turn automatic compaction off")
	}
	var out, errBuf bytes.Buffer
	if code := runMain([]string{"--help"}, &out, &errBuf); code != 0 || !strings.Contains(out.String(), "--no-auto-compact") {
		t.Fatalf("--help does not mention the flag: code=%d", code)
	}
}
