package main

import (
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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/tui"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// resumeEnv is a config folder with a mock provider and saved sessions, to be continued by each way to start.
type resumeEnv struct {
	cfgDir string
	system atomic.Value // string: the system prompt of the last request
}

func newResumeEnv(t *testing.T) *resumeEnv {
	t.Helper()
	env := &resumeEnv{cfgDir: t.TempDir()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) > 0 {
			env.system.Store(fmt.Sprint(req.Messages[0].Content))
		}
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	providers := fmt.Sprintf(`{"providers":{"mock":{"name":"Mock","api":"openai-completions","baseURL":%q,"auth":"none","defaultModel":"m1"}}}`, srv.URL+"/v1")
	if err := os.WriteFile(filepath.Join(env.cfgDir, "providers.json"), []byte(providers), 0o600); err != nil {
		t.Fatal(err)
	}
	return env
}

func (e *resumeEnv) store() *store.SessionStore {
	return store.NewSessionStore(filepath.Join(e.cfgDir, "sessions"))
}

func (e *resumeEnv) save(cwd string, mode types.WorkspaceMode) (id string) {
	return e.saveIn(types.SingleRoot(cwd), mode)
}

func (e *resumeEnv) saveIn(roots []types.WorkspaceRoot, mode types.WorkspaceMode) (id string) {
	rec := e.store().Record("mock", "m1", roots, store.RecordingOptions{WorkspaceMode: mode})
	rec.RecordEvent(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{
		ID: "u1", At: 1,
		Message: types.Message{ID: "u1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
	}})
	rec.Stop()
	return rec.ID
}

// starters run the command in each mode from workingDir and return what tells the folder the session works in (empty
// when it did not start), the exit code and what was printed to stderr.
var starters = map[string]func(t *testing.T, e *resumeEnv, workingDir string, argv ...string) (where string, code int, stderr string){
	"--prompt": func(t *testing.T, e *resumeEnv, workingDir string, argv ...string) (string, int, string) {
		t.Helper()
		e.system.Store("")
		var stderr bytes.Buffer
		code := RunPromptCommand(context.Background(), resumeArgs(t, append(argv, "--prompt", "go on")), PromptIO{
			Stdout: io.Discard, Stderr: &stderr, WorkingDir: workingDir, ConfigDir: e.cfgDir, DisableProtector: true,
		})
		return e.system.Load().(string), code, stderr.String()
	},
	"--web": func(t *testing.T, e *resumeEnv, workingDir string, argv ...string) (string, int, string) {
		t.Helper()
		ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		var where string
		var stderr bytes.Buffer
		code := RunWebCommand(ctx, resumeArgs(t, argv), WebIO{
			Stdout: io.Discard, Stderr: &stderr, WorkingDir: workingDir, ConfigDir: e.cfgDir, DisableProtector: true,
			PanelHTML: []byte("<!doctype html>"),
			OnReady: func(panelURL string) {
				defer stop()
				where = liveSessionFolder(panelURL)
			},
		})
		return where, code, stderr.String()
	},
	"--tui": func(t *testing.T, e *resumeEnv, workingDir string, argv ...string) (string, int, string) {
		t.Helper()
		term := tui.NewMemoryTerminalIO(tui.MemoryTerminalOptions{Columns: 400, Rows: 40})
		ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		var stderr bytes.Buffer
		code := RunTuiCommand(ctx, resumeArgs(t, argv), TuiIO{
			Stderr: &stderr, WorkingDir: workingDir, ConfigDir: e.cfgDir, Terminal: term, DisableProtector: true,
			OnReady: func(tui.TuiController) { term.EmitData("/exit\r") },
		})
		// The header names the mode and the folder; notices about the folder do not have the mode before it.
		_, after, _ := strings.Cut(term.Output(), "(coding · ")
		where, _, _ := strings.Cut(after, ")")
		return where, code, stderr.String()
	},
}

func resumeArgs(t *testing.T, argv []string) rootCLIArgs {
	t.Helper()
	args, err := parseRootArgs(argv)
	if err != nil {
		t.Fatal(err)
	}
	return args
}

// liveSessionFolder asks the panel's server which folders its one running session works in, and where a new one would.
func liveSessionFolder(panelURL string) string {
	u, err := url.Parse(panelURL)
	if err != nil {
		return err.Error()
	}
	res, err := http.Get(u.Scheme + "://" + u.Host + "/sessions?token=" + url.QueryEscape(u.Query().Get("token")))
	if err != nil {
		return err.Error()
	}
	defer res.Body.Close()
	var list server.SessionsResponse
	if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
		return err.Error()
	}
	for _, s := range list.Sessions {
		if s.Live {
			if s.Cwd != list.Cwd {
				return fmt.Sprintf("session in %s, new ones in %s", s.Cwd, list.Cwd)
			}
			return strings.Join(types.RootPaths(s.Roots), ", ")
		}
	}
	return "no live session"
}

// However it is started, a saved session with several folders goes on in all of them, and in nothing else.
func TestResumeKeepsAllFoldersOfASession(t *testing.T) {
	for name, start := range starters {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			api, web := filepath.Join(root, "api-folder"), filepath.Join(root, "web-folder")
			for _, dir := range []string{api, web} {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			env := newResumeEnv(t)
			roots := types.NameRoots([]string{api, web})
			id := env.saveIn(roots, types.WorkspaceModeCoding)

			where, code, stderr := start(t, env, root, "--resume", id)
			if code != 0 || !strings.Contains(where, "api-folder") || !strings.Contains(where, "web-folder") {
				t.Errorf("exit %d, works in %q, stderr %q; want both folders", code, where, stderr)
			}
			if loaded, err := env.store().Load(id); err != nil || !slices.Equal(loaded.Meta.Roots, roots) {
				t.Errorf("saved with %+v, %v; want %+v", loaded.Meta.Roots, err, roots)
			}
			refuses := func(want string, argv ...string) {
				t.Helper()
				if where, code, stderr := start(t, env, api, argv...); code != 1 || where != "" || !strings.Contains(stderr, want) {
					t.Errorf("%v: exit %d, works in %q, stderr %q; want it refused with %q", argv, code, where, stderr, want)
				}
			}
			refuses("Start a new session", "--resume", id, "--cwd", api)

			// It is not the latest session of its first folder, so there is none to continue.
			if where, code, stderr := start(t, env, api, "--continue"); code != 0 || !strings.Contains(where, "api-folder") || strings.Contains(where, "web-folder") {
				t.Errorf("--continue: exit %d, works in %q, stderr %q; want a new session in the one folder", code, where, stderr)
			}

			if err := os.Rename(web, web+"-away"); err != nil {
				t.Fatal(err)
			}
			refuses("web-folder ("+web+") no longer exists", "--resume", id)
			refuses("web-folder ("+web+") no longer exists", "--resume", id, "--cwd", web+"-away")
		})
	}
}

// However it is started, a saved session goes on in its own folder and not in the one the command runs in.
func TestResumeWorksInTheSessionsFolder(t *testing.T) {
	for name, start := range starters {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			api, web := filepath.Join(root, "api-folder"), filepath.Join(root, "web-folder")
			for _, dir := range []string{api, web} {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			env := newResumeEnv(t)
			saved := func(id string) store.SessionMeta {
				t.Helper()
				loaded, err := env.store().Load(id)
				if err != nil {
					t.Fatal(err)
				}
				return loaded.Meta
			}
			worksIn := func(what, workingDir, want, not string, argv ...string) {
				t.Helper()
				where, code, stderr := start(t, env, workingDir, argv...)
				if code != 0 || !strings.Contains(where, want) || strings.Contains(where, not) {
					t.Errorf("%s: exit %d, works in %q, want %s; stderr %q", what, code, where, want, stderr)
				}
			}
			refuses := func(what, workingDir, want string, argv ...string) {
				t.Helper()
				where, code, stderr := start(t, env, workingDir, argv...)
				if code != 1 || where != "" || !strings.Contains(stderr, want) {
					t.Errorf("%s: exit %d, works in %q, stderr %q; want it refused with %q", what, code, where, stderr, want)
				}
			}

			id := env.save(api, types.WorkspaceModeCoding)
			worksIn("from another folder", web, api, web, "--resume", id)
			worksIn("from a drive root", filepath.VolumeName(root)+string(filepath.Separator), api, web, "--resume", id)
			worksIn("with --continue", api, api, web, "--continue")
			refuses("into another folder", api, "Start a new session", "--resume", id, "--cwd", web)
			if got := saved(id); got.Cwd != api {
				t.Errorf("the session is saved in %q now, want %q", got.Cwd, api)
			}

			// A folder that moved: said once, and remembered.
			moved := filepath.Join(root, "moved-folder")
			if err := os.Rename(api, moved); err != nil {
				t.Fatal(err)
			}
			refuses("after its folder is gone", web, "--cwd", "--resume", id)
			worksIn("pointed at the new place", web, moved, web, "--resume", id, "--cwd", moved)
			worksIn("the next time", web, moved, web, "--resume", id)

			bare := env.save("", types.WorkspaceModeNone)
			worksIn("a session without a workspace, given one", root, web, moved, "--resume", bare, "--cwd", web)
			if got := saved(bare); got.Cwd != web || got.WorkspaceMode != types.WorkspaceModeCoding {
				t.Errorf("the session is saved in %q (%s), want %q (coding)", got.Cwd, got.WorkspaceMode, web)
			}

			// --no-save leaves the saved session as it is, so its folder too.
			bare = env.save("", types.WorkspaceModeNone)
			worksIn("not saved", root, web, moved, "--resume", bare, "--cwd", web, "--no-save")
			if got := saved(bare); got.Cwd != "" {
				t.Errorf("--no-save saved the folder %q", got.Cwd)
			}
		})
	}
}
