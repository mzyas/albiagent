package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

var cursorJump = regexp.MustCompile("\x1b\\[\\d+G")

func TestCompareTexts(t *testing.T) {
	before := "package a\n\nfunc f() {\n\tone\n\ttwo\n\tthree\n\tfour\n\tfive\n}\n"
	d := compareTexts("a.go", before, strings.Replace(before, "\tfive\n", "\tFIVE\n\tsix\n", 1))
	if d.Added != 2 || d.Removed != 1 || len(d.Hunks) != 1 || d.Note != "" {
		t.Fatalf("%+v", d)
	}
	h := d.Hunks[0]
	if h.Header != "@@ -5,5 +5,6 @@" || h.Scope != "func f() {" {
		t.Errorf("header %q, scope %q", h.Header, h.Scope)
	}
	if got := h.Lines[3:6]; !slices.Equal(got, []diffLine{{'-', 8, 0, "\tfive"}, {'+', 0, 8, "\tFIVE"}, {'+', 0, 9, "\tsix"}}) {
		t.Errorf("changed lines: %+v", got)
	}

	if d := compareTexts("new", "", "a\nb\n"); d.Added != 2 || d.Removed != 0 || d.Hunks[0].Header != "@@ -0,0 +1,2 @@" {
		t.Errorf("a new file: %+v", d)
	}
	if d := compareTexts("x", "a\r\nb\r\n", "a\nb"); !strings.Contains(d.Note, "line endings") || !strings.Contains(d.Note, "newline at the end") {
		t.Errorf("what the lines do not show is not said: %+v", d)
	}
	// Changes far from each other are hunks of their own.
	far := strings.Repeat("same\n", 20)
	if d := compareTexts("x", "a\n"+far+"b\n", "A\n"+far+"B\n"); len(d.Hunks) != 2 || d.Hunks[1].Lines[3].Old != 22 {
		t.Errorf("%+v", d)
	}
}

// Whatever the texts are, the lines put together again are the two texts.
func TestLineUpKeepsBothTexts(t *testing.T) {
	big := make([]string, 1500)
	other := make([]string, 1500)
	for i := range big {
		big[i], other[i] = fmt.Sprint("a", i%700), fmt.Sprint("a", (i*7)%900) // too many to be lined up
	}
	for _, c := range [][2][]string{
		{nil, nil}, {{"a"}, nil}, {nil, {"a"}}, {{"a", "b", "c", "d"}, {"b", "x", "d", "a"}}, {{"x", "x"}, {"x"}}, {big, other},
	} {
		var before, after []string
		for _, l := range lineUp(c[0], c[1]) {
			if l.Kind != '+' {
				before = append(before, l.Text)
				if l.Old != len(before) {
					t.Fatalf("old line %d has the number %d", len(before), l.Old)
				}
			}
			if l.Kind != '-' {
				after = append(after, l.Text)
				if l.New != len(after) {
					t.Fatalf("new line %d has the number %d", len(after), l.New)
				}
			}
		}
		if !slices.Equal(before, c[0]) || !slices.Equal(after, c[1]) {
			t.Fatalf("%v and %v became %v and %v", c[0], c[1], before, after)
		}
	}
}

func TestParseDiff(t *testing.T) {
	d := parseDiff("a.go", "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -3,3 +3,3 @@ func f() {\n same\n--- old\n+++ new\n\\ No newline at end of file\n", false)
	want := []diffLine{{' ', 3, 3, "same"}, {'-', 4, 0, "-- old"}, {'+', 0, 4, "++ new"}}
	if len(d.Hunks) != 1 || d.Hunks[0].Scope != "func f() {" || !slices.Equal(d.Hunks[0].Lines, want) || d.Added != 1 || d.Removed != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestWrapWords(t *testing.T) {
	for _, c := range []struct {
		line string
		want []string
	}{
		{"one two three", []string{"one two ", "three"}},
		{"onetwothree four", []string{"onetwoth", "ree four"}},
		{"一二三四五", []string{"一二三四", "五"}},
		{"exactly8 more", []string{"exactly8", "more"}},
	} {
		if got := WrapWords(c.line, 8); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.line, got, c.want)
		}
	}
}

func TestCanvasKeepsEveryRowAsWideAsTheScreen(t *testing.T) {
	c := newCanvas(10, 2, CreateStyle(true))
	c.put(0, 0, 10, "汉字汉字汉")
	c.put(1, 0, 2, "ab") // over the halves of two wide characters
	c.put(6, 1, 9, CreateStyle(true).Red("too long for it"))
	lines := c.lines()
	if got := StripSGR(lines[0]); got != " ab 汉字汉" {
		t.Errorf("row 0 = %q", got)
	}
	if got := StripSGR(lines[1]); got != "      too…" {
		t.Errorf("row 1 = %q", got)
	}
}

func TestMouseReports(t *testing.T) {
	var got []KeyEvent
	p := NewKeyParser(func(ev KeyEvent) { got = append(got, ev) })
	defer p.Dispose()
	p.Feed("\x1b[<0;5;7M\x1b[<0;5;7m\x1b[<64;1;1M\x1b[<65;2;3M\x1b[<2;2;3M")
	want := []KeyEvent{{Type: KeyEventMouse, Name: "click", X: 4, Y: 6}, {Type: KeyEventMouse, Name: "wheelup"}, {Type: KeyEventMouse, Name: "wheeldown", X: 1, Y: 2}}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}

// running is a TUI under test.
type running struct {
	*tuiHarness
	t    *testing.T
	app  *TuiApp
	done chan error
}

func (h *tuiHarness) run(t *testing.T, columns, rows int) *running {
	t.Helper()
	h.terminal.Resize(columns, rows)
	ready := make(chan struct{})
	r := &running{tuiHarness: h, t: t, done: make(chan error, 1)}
	r.app = NewTuiApp(TuiOptions{Manager: h.manager, Secrets: h.secrets, InitialSessionID: h.managed.ID, Terminal: h.terminal, OnReady: func(TuiController) { close(ready) }})
	go func() { r.done <- r.app.Run(context.Background()) }()
	select {
	case <-ready:
	case err := <-r.done:
		t.Fatal(err)
	}
	t.Cleanup(func() {
		r.app.Close()
		select {
		case <-r.done:
		case <-time.After(4 * time.Second):
			t.Error("the TUI did not stop")
		}
	})
	return r
}

func (r *running) screen() string { return screenOf(r.terminal.Output()) }

func (r *running) keys(keys string) { r.terminal.EmitData(keys) }

func (r *running) shows(parts ...string) {
	r.t.Helper()
	ok := false
	for deadline := time.Now().Add(4 * time.Second); !ok && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		screen := r.screen()
		ok = !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(screen, p) })
	}
	if !ok {
		r.t.Fatalf("the screen does not show all of %q:\n%s", parts, r.screen())
	}
}

func call(name string, input map[string]any) provider.ScriptStep {
	return provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{{Name: name, Input: input}}}
}

func edit(from, to string) provider.ScriptStep {
	return call("edit_file", map[string]any{"path": "README.md", "old_string": from, "new_string": to})
}

func TestReviewingAnEditCommentsAndDeniesIt(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{edit("# demo", "# Demo\n\nWords."), {Text: "I see."}, edit("# demo", "# DEMO"), {Text: "Done."}}, nil)
	r := h.run(t, 164, 41)
	r.keys("improve the readme\r")
	r.shows("needs you · edit README.md", "+3 −1 · risk write", "- # demo", "+ # Demo", "pending", "[v] View diff")
	r.keys("v")
	r.shows("Diff review › improve the readme", "Hunks in README.md", "Viewed 1 / 1", "[r] Reply")
	r.keys("jc")
	r.shows("comment on line 1 · sent with")
	r.keys("keep it lower case, a d s\r")
	r.shows("◆ keep it lower case, a d s", "1 comment")
	r.keys("u")
	r.shows("split · u to unify")
	r.keys("r")
	r.shows("I see.", "README.md:1 `# Demo`: keep it lower case, a d s")
	if data, _ := os.ReadFile(filepath.Join(h.cwd, "README.md")); string(data) != "# demo\n" {
		t.Fatalf("a denied edit was made: %q", data)
	}

	// Allowed from the review, it is made. The review closes with the request it was about.
	r.keys("again\r")
	r.shows("+ # DEMO")
	r.keys("va")
	r.shows("Done.", "Conversation")
	if data, _ := os.ReadFile(filepath.Join(h.cwd, "README.md")); string(data) != "# DEMO\n" {
		t.Fatalf("the allowed edit was not made: %q", data)
	}
}

func TestReplyingToARequestDeniesItWithTheReason(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{call("run_command", map[string]any{"command": "echo never"}), {Text: "Understood."}}, nil)
	r := h.run(t, 100, 30)
	r.keys("go\r")
	r.shows("needs you · exec", "echo never", "[r] Reply")
	r.keys("r")
	r.shows("Say what to do instead…")
	r.keys("use make a\r")
	r.shows("Understood.", "│ use make a", "failed")
}

// The keys that answer are for what is on the screen: a request that comes up behind another view is shown first.
func TestCtrlYShowsARequestThatIsOutOfSight(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{call("run_command", map[string]any{"command": "echo hidden"}), {Text: "Ran."}}, nil)
	r := h.run(t, 80, 30)
	r.keys("go\r")
	r.shows("echo hidden", "[a] Allow")
	r.keys("\x0b") // Ctrl+K: on a narrow screen the sessions take the place of the conversation
	r.shows("Sessions ^K", "Tab to answer")
	r.keys("\x19")
	r.shows("echo hidden", "[a] Allow")
	if n := h.managed.Session.PendingApprovals(); n != 1 {
		t.Fatalf("%d requests wait, want the one that was not in sight", n)
	}
	r.keys("\x19")
	r.shows("Ran.")
}

func TestSessionsPaneOpensFiltersAndDeletes(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{{Text: "First answer."}, {Text: "Second answer."}}, nil)
	for _, text := range []string{"alpha question", "beta question"} {
		ms, err := h.manager.Create(t.Context(), server.CreateSessionOptions{Folders: []string{h.cwd}, Provider: "scripted"})
		if err != nil {
			t.Fatal(err)
		}
		if err := ms.Session.Send(t.Context(), text); err != nil {
			t.Fatal(err)
		}
	}
	r := h.run(t, 164, 41)
	r.shows("Environment", "Resume Tab", "alpha question", "beta question", "asks before writes and commands")
	r.keys("half a thought")
	r.keys("\x1b[Z") // a message is being written: Shift+Tab leaves the box, and it stays there
	r.keys("\x0b")
	r.shows("/ filter…")
	r.keys("/alpha\r")
	r.shows("/ alpha")
	r.keys("\r")
	r.shows("albiagent › alpha question", "First answer.")
	if strings.Contains(r.screen(), "half a thought") {
		t.Fatalf("the draft of another session is in the box:\n%s", r.screen())
	}
	r.keys("\x0bx")
	r.shows("delete for good? y / n")
	r.keys("n\x0b")
	time.Sleep(30 * time.Millisecond)
	if n := len(h.manager.Sessions()); n != 3 {
		t.Fatalf("%d sessions after answering no", n)
	}
	r.keys("xy")
	waitUntil(t, "the session is deleted", func() bool { return len(h.manager.Sessions()) == 2 })
}

func TestWelcomeStartersAndModelPicker(t *testing.T) {
	other := provider.NewScriptedProvider([]provider.ScriptStep{{Text: "from other"}}, "other")
	h := setupTuiHarness(t, nil, map[string]types.Provider{"other": other})
	r := h.run(t, 120, 36)
	r.keys("2")
	r.shows("› Review the uncommitted changes")
	r.keys("\x15\x10")
	r.shows("Model", "filter, or a model's ID", "other")
	r.keys("other\r")
	r.shows("Switched to other")
	r.keys("?")
	r.shows("Slash commands", "more lines below")
	r.keys("\x1b")
	r.shows("Start")
}

func TestScrollingAndSearchingTheConversation(t *testing.T) {
	var long strings.Builder
	for i := range 120 {
		fmt.Fprintf(&long, "- item %d\n", i)
	}
	h := setupTuiHarness(t, []provider.ScriptStep{{Text: long.String()}}, nil)
	r := h.run(t, 100, 30)
	r.keys("list\r")
	r.shows("item 119", "earlier message")
	r.keys("\x1b[5~")
	r.shows("↓ newer")
	r.keys("\t/item 42\r")
	r.shows("item 42", "1 of 1")
	r.keys("G")
	r.shows("item 119")
}

// However small the screen is, every view fits in it.
func TestEveryViewFitsEveryScreen(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{{Text: "Hello **there**, 你好。"}, edit("# demo", "# Demo")}, nil)
	r := h.run(t, 90, 28)
	r.keys("hi\r")
	r.shows("Hello there")
	r.keys("more\r")
	r.shows("risk write")
	r.app.Close()
	if err := <-r.done; err != nil {
		t.Fatal(err)
	}
	r.done <- nil // for the cleanup
	a := r.app
	a.closed = false
	waitUntil(t, "the proposal", func() bool { return a.state.Pending[0].diff != nil })
	views := map[string]func(){
		"conversation": func() { a.focus = paneConversation },
		"composer":     func() { a.focus = paneComposer; a.composer.SetText(strings.Repeat("words and 汉字\n", 9)) },
		"workspace":    func() { a.focus = paneWorkspace; a.workspace.tab = (a.workspace.tab + 1) % 4 },
		"sessions":     func() { a.focus = paneSessions },
		"help":         func() { a.openHelp() },
		"models":       func() { a.openModels() },
		"request":      func() { a.openRequest(a.state.Pending[0]) },
		"review":       func() { a.openReview(fileKey{}) },
		"files":        func() { a.openReview(fileKey{}); a.review.onFiles = true },
		"split":        func() { a.openReview(fileKey{}); a.review.split = true; a.review.editing = NewComposer() },
		"welcome":      func() { a.state = NewChatState() },
	}
	names := []string{"conversation", "composer", "workspace", "sessions", "help", "models", "request", "review", "files", "split", "welcome"}
	for _, name := range names {
		for _, w := range []int{1, 2, 7, 20, 41, 60, 80, 110, 140, 200} {
			for _, height := range []int{1, 2, 3, 5, 8, 10, 13, 16, 24, 50} {
				a.overlay, a.review = nil, nil
				h.terminal.Resize(w, height)
				views[name]()
				a.flushRender()
				if len(a.renderer.prev) != height {
					t.Fatalf("%s on %d x %d: %d rows", name, w, height, len(a.renderer.prev))
				}
				for _, line := range a.renderer.prev {
					if VisibleWidth(cursorJump.ReplaceAllString(line, "")) != w {
						t.Fatalf("%s on %d x %d: %q", name, w, height, line)
					}
				}
				if c := a.renderer.cursor; c != nil && (c.Row >= height || c.Col >= w) {
					t.Fatalf("%s on %d x %d: the cursor is at %+v", name, w, height, *c)
				}
			}
		}
	}
}

func TestToolSummaryNamesWhatAGrepLooksFor(t *testing.T) {
	for input, want := range map[string]string{
		`{"pattern":"retry"}`:               "retry",
		`{"pattern":"a\nb","path":"docs"}`:  "a b in docs",
		`{"path":"docs"}`:                   "docs",
		`{"command":"make","path":"other"}`: "make",
	} {
		if got := ToolSummary(json.RawMessage(input)); got != want {
			t.Errorf("%s: %q, want %q", input, got, want)
		}
	}
}

// tailLines cleans only the end of a text; what it gives has to be the end of the whole text cleaned.
func TestTailLinesIsTheEndOfTheCleanText(t *testing.T) {
	many := strings.Repeat("line\n", 50)
	for _, raw := range []string{
		"", "one", "one\n", "a\nb\nc\nd\ne", many, many + "last", many + strings.Repeat("\n", 30), strings.Repeat("\n", 40) + "x",
		strings.ReplaceAll(many, "\n", "\r\n"), many + "10%\r20%\r30%\n" + many, "a\rb\n" + many, "\x1b]0;" + many + "\x07end", many + "\x1b[31mred\nmore",
	} {
		all := splitCleanLines(raw)
		for _, most := range []int{1, 4, 8, 60} {
			lines, hidden := tailLines(raw, most)
			cut := max(0, len(all)-most)
			if !slices.Equal(lines, all[cut:]) || hidden != cut {
				t.Errorf("%d of %q: %q and %d hidden, want %q and %d", most, raw, lines, hidden, all[cut:], cut)
			}
		}
	}
}

// Opening a session that waits for an answer goes to its request, as when the request arrives.
func TestOpeningASessionThatNeedsTheUserGoesToItsRequest(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{call("run_command", map[string]any{"command": "echo waits"}), {Text: "Ran."}}, nil)
	ms, err := h.manager.Create(t.Context(), server.CreateSessionOptions{Folders: []string{h.cwd}, Provider: "scripted"})
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() { sent <- ms.Session.Send(context.Background(), "first of all") }()
	r := h.run(t, 164, 41)
	r.keys("\x0b")
	r.shows("needs you · now")
	r.keys("/first\r\r")
	r.shows("albiagent › first of all", "[a] Allow")
	r.keys("a")
	r.shows("Ran.")
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}

// The files that git does not track are shown without asking it. That has to look the same.
func TestLoadDiffsShowsWhatGitWould(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "maintenance.auto=false"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("tracked.txt", "before\n")
	git("add", ".")
	git("commit", "-q", "-m", "first")
	write("tracked.txt", "after\n")
	write("new.txt", "one\ntwo\n")
	write("windows.txt", "one\r\ntwo\r\n")
	write("empty.txt", "")
	write("binary.dat", "a\x00b")
	write("long.txt", strings.Repeat("a line of a long file\n", 20_000))

	ws := new(server.Workspaces).Of(types.SingleRoot(dir))
	changes, err := ws.Changes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var files []changedFile
	for _, f := range changes.Folders[0].Files {
		files = append(files, changedFile{path: f.Path, from: f.From, status: f.Status})
	}
	if len(files) != 6 {
		t.Fatalf("%+v", files)
	}
	loadDiffs(t.Context(), ws, files)
	for _, f := range files {
		d, err := ws.Diff(t.Context(), f.path, f.from)
		if err != nil || f.diff == nil {
			t.Fatalf("%s: %v, %v", f.path, f.diff, err)
		}
		want := parseDiff(f.path, d.Diff, d.Truncated)
		if f.diff.Note != want.Note || len(f.diff.Hunks) != len(want.Hunks) {
			t.Errorf("%s: note %q and %d hunks, git has %q and %d", f.path, f.diff.Note, len(f.diff.Hunks), want.Note, len(want.Hunks))
			continue
		}
		if f.path == "long.txt" {
			continue // each is cut off somewhere else
		}
		for i := range want.Hunks {
			if !slices.Equal(f.diff.Hunks[i].Lines, want.Hunks[i].Lines) {
				t.Errorf("%s: %+v, git has %+v", f.path, f.diff.Hunks[i].Lines, want.Hunks[i].Lines)
			}
		}
	}
}

// What a command says once it is done belongs to the session it was given in, whichever is open by then.
func TestTheResultOfACommandStaysInItsSession(t *testing.T) {
	h := setupTuiHarness(t, []provider.ScriptStep{{Text: "First answer."}, {Text: "Second answer."}}, nil)
	var sessions []*server.ManagedSession
	for _, text := range []string{"alpha question", "beta question"} {
		ms, err := h.manager.Create(t.Context(), server.CreateSessionOptions{Folders: []string{h.cwd}, Provider: "scripted"})
		if err != nil {
			t.Fatal(err)
		}
		if err := ms.Session.Send(t.Context(), text); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, ms)
	}
	alpha, beta := sessions[0], sessions[1]
	r := h.run(t, 164, 41)
	r.shows("alpha question", "beta question")
	onLoop := func(do func()) {
		t.Helper()
		done := make(chan struct{})
		r.app.q.push(uiMsg{kind: msgDo, do: func() { do(); close(done) }})
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("the loop is stuck")
		}
	}

	onLoop(func() {
		r.app.attachSession(alpha, true)
		r.app.runSlashCommand(ParseCommand("/rollback"))
		r.app.attachSession(beta, true) // before the result can be there
	})
	r.shows("Second answer.", "New message in “alpha question”")
	if strings.Contains(r.screen(), "Rollback complete") {
		t.Fatalf("the message is in another session:\n%s", r.screen())
	}
	onLoop(func() { r.app.attachSession(alpha, true) })
	r.shows("Rollback complete")
	if n := strings.Count(r.screen(), "Rollback complete"); n != 1 {
		t.Fatalf("the message is there %d times:\n%s", n, r.screen())
	}
	r.app.tellError(alpha.ID, errors.New("this one is open"))
	r.shows("this one is open")

	// A deleted session leaves nothing behind, neither what waited for it nor what comes later.
	r.app.tellError(beta.ID, errors.New("too late"))
	r.shows("New message in “beta question”")
	if err := h.manager.Delete(t.Context(), beta.ID); err != nil {
		t.Fatal(err)
	}
	r.app.tellError(beta.ID, errors.New("much too late"))
	onLoop(func() {
		if len(r.app.held) != 0 {
			t.Errorf("still held: %+v", r.app.held)
		}
	})
}
