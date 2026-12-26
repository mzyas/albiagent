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

// makeFolders makes folders with these names in a new one, and returns their paths.
func makeFolders(t *testing.T, names ...string) (root string, paths []string) {
	t.Helper()
	root = t.TempDir()
	for _, name := range names {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return root, paths
}

// refuses checks that the command does not start, and says want.
func (e *resumeEnv) refuses(t *testing.T, start starter, workingDir, want string, argv ...string) {
	t.Helper()
	if where, code, stderr := start(t, e, workingDir, argv...); code != 1 || where != "" || !strings.Contains(stderr, want) {
		t.Errorf("%v: exit %d, works in %q, stderr %q; want it refused with %q", argv, code, where, stderr, want)
	}
}

// starter runs the command from workingDir and returns what tells the folder and the mode the session works in (empty when
// it did not start; only a coding session's has "coding" in it), the exit code and what was printed to stderr.
type starter func(t *testing.T, e *resumeEnv, workingDir string, argv ...string) (where string, code int, stderr string)

// starters has one for each mode.
var starters = map[string]starter{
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
		// The footer ends with the mode and the folders.
		where := ""
		for line := range strings.SplitSeq(term.Output(), "\x1b[") {
			if _, _, footer := strings.Cut(line, "? help"); footer {
				parts := strings.Split(strings.TrimSpace(line), "  ")
				where = parts[len(parts)-1]
			}
		}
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
			folders := types.RootPaths(s.Roots)
			if !slices.Equal(folders, list.DefaultFolders) {
				// Without their names, which the tests look for.
				return fmt.Sprintf("the session has %d folder(s), and a new one would have %d or others", len(folders), len(list.DefaultFolders))
			}
			return fmt.Sprintf("%s · %s", s.WorkspaceMode, strings.Join(folders, ", "))
		}
	}
	return "no live session"
}

// However it is started, each --cwd adds a folder, and --continue looks for a session in exactly those.
func TestSeveralFoldersOnTheCommandLine(t *testing.T) {
	for name, start := range starters {
		t.Run(name, func(t *testing.T) {
			root, dirs := makeFolders(t, "api-folder", "web-folder", "gone-folder")
			both, gone := dirs[:2], dirs[2]
			t.Chdir(root)
			env := newResumeEnv(t)
			coding := func(where string) bool { return strings.Contains(strings.ToLower(where), "coding") }
			// worksInBoth starts one and checks that it is a coding session in both folders, api first.
			worksInBoth := func(argv ...string) {
				t.Helper()
				where, code, stderr := start(t, env, root, argv...)
				a, w := strings.Index(where, "api-folder"), strings.Index(where, "web-folder")
				if code != 0 || a < 0 || w < a || !coding(where) {
					t.Errorf("%v: exit %d, works in %q, stderr %q; want coding in api-folder and web-folder", argv, code, where, stderr)
				}
			}
			refuses := func(want string, argv ...string) {
				t.Helper()
				env.refuses(t, start, root, want, argv...)
			}

			// Not saved: --continue is not to find it. An empty --cwd is as good as none.
			worksInBoth("--cwd", "api-folder", "--cwd=", "--cwd=web-folder", "--no-save")
			if where, code, stderr := start(t, env, root, "--cwd", "api-folder", "--workspace-mode", "general", "--no-save"); code != 0 || !strings.Contains(where, "api-folder") || coding(where) {
				t.Errorf("--workspace-mode general: exit %d, works in %q, stderr %q; want no coding session", code, where, stderr)
			}
			refuses("overlap", "--cwd", ".", "--cwd", "api-folder")
			refuses("nowhere", "--cwd", "api-folder", "--cwd", "nowhere")

			roots := types.NameRoots(both)
			id := env.saveIn(roots, types.WorkspaceModeGeneral)
			// That the saved one goes on, and not a new one, shows in its file: this upgrades it.
			worksInBoth("--continue", "--cwd", "web-folder", "--cwd", "api-folder", "--workspace-mode", "coding")
			if loaded, err := env.store().Load(id); err != nil || !slices.Equal(loaded.Meta.Roots, roots) || loaded.Meta.WorkspaceMode != types.WorkspaceModeCoding {
				t.Errorf("--continue left the session in %+v (%s), %v; want it upgraded in %+v", loaded.Meta.Roots, loaded.Meta.WorkspaceMode, err, roots)
			}
			worksInBoth("--resume", id, "--cwd", "web-folder", "--cwd", "api-folder")
			refuses("Start a new session", "--resume", id, "--cwd", "web-folder", "--cwd", "api-folder", "--cwd", "gone-folder")

			bare := env.save("", types.WorkspaceModeNone)
			worksInBoth("--resume", bare, "--cwd", "api-folder", "--cwd", "web-folder")
			if loaded, err := env.store().Load(bare); err != nil || !slices.Equal(loaded.Meta.Roots, roots) {
				t.Errorf("saved with %+v, %v; want %+v", loaded.Meta.Roots, err, roots)
			}

			lost := env.save(gone, types.WorkspaceModeCoding)
			if err := os.Remove(gone); err != nil {
				t.Fatal(err)
			}
			refuses("it can't go on in several", "--resume", lost, "--cwd", "api-folder", "--cwd", "web-folder")
		})
	}
}

// However it is started, a saved session with several folders goes on in all of them, and in nothing else.
func TestResumeKeepsAllFoldersOfASession(t *testing.T) {
	for name, start := range starters {
		t.Run(name, func(t *testing.T) {
			root, dirs := makeFolders(t, "api-folder", "web-folder")
			api, web := dirs[0], dirs[1]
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
			env.refuses(t, start, api, "Start a new session", "--resume", id, "--cwd", api)

			// It is not the latest session of its first folder, so there is none to continue.
			if where, code, stderr := start(t, env, api, "--continue"); code != 0 || !strings.Contains(where, "api-folder") || strings.Contains(where, "web-folder") {
				t.Errorf("--continue: exit %d, works in %q, stderr %q; want a new session in the one folder", code, where, stderr)
			}

			if err := os.Rename(web, web+"-away"); err != nil {
				t.Fatal(err)
			}
			env.refuses(t, start, api, "web-folder ("+web+") no longer exists", "--resume", id)
			env.refuses(t, start, api, "web-folder ("+web+") no longer exists", "--resume", id, "--cwd", web+"-away")
		})
	}
}

// However it is started, a saved session goes on in its own folder and not in the one the command runs in.
func TestResumeWorksInTheSessionsFolder(t *testing.T) {
	for name, start := range starters {
		t.Run(name, func(t *testing.T) {
			root, dirs := makeFolders(t, "api-folder", "web-folder")
			api, web := dirs[0], dirs[1]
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

			id := env.save(api, types.WorkspaceModeCoding)
			worksIn("from another folder", web, api, web, "--resume", id)
			worksIn("from a drive root", filepath.VolumeName(root)+string(filepath.Separator), api, web, "--resume", id)
			worksIn("with --continue", api, api, web, "--continue")
			env.refuses(t, start, api, "Start a new session", "--resume", id, "--cwd", web)
			if got := saved(id); got.Cwd != api {
				t.Errorf("the session is saved in %q now, want %q", got.Cwd, api)
			}

			// A folder that moved: said once, and remembered.
			moved := filepath.Join(root, "moved-folder")
			if err := os.Rename(api, moved); err != nil {
				t.Fatal(err)
			}
			env.refuses(t, start, web, "--cwd", "--resume", id)
			worksIn("pointed at the new place", web, moved, web, "--resume", id, "--cwd", moved)
			worksIn("the next time", web, moved, web, "--resume", id)

			bare := env.save("", types.WorkspaceModeNone)
			worksIn("a session without a workspace, given one", root, web, moved, "--resume", bare, "--cwd", web)
			if got := saved(bare); got.Cwd != web || got.WorkspaceMode != types.WorkspaceModeCoding {
				t.Errorf("the session is saved in %q (%s), want %q (coding)", got.Cwd, got.WorkspaceMode, web)
			}

			// Asked for a mode only, it works where the command runs.
			bare = env.save("", types.WorkspaceModeNone)
			worksIn("a session without a workspace, given a mode", web, web, moved, "--resume", bare, "--workspace-mode", "coding")

			// --no-save leaves the saved session as it is, so its folder too.
			bare = env.save("", types.WorkspaceModeNone)
			worksIn("not saved", root, web, moved, "--resume", bare, "--cwd", web, "--no-save")
			if got := saved(bare); got.Cwd != "" {
				t.Errorf("--no-save saved the folder %q", got.Cwd)
			}
		})
	}
}
