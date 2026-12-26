package tui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// open is the escape sequence that starts text in this color.
func (c rgb) open() string { return "\x1b[" + c.sgr(false, true) + "m" }

// textOf is what the rows say, one line each.
func textOf(rows []row) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = strings.TrimRight(StripSGR(r.text+" "+r.right), " ")
	}
	return strings.Join(out, "\n")
}

func TestSanitizeTerminalText(t *testing.T) {
	malicious := "hello\x1b]52;c;c2VjcmV0\x07 \x1b[2J\x1b[Hworld\x1bPfoo\x1b\\\u009b31m\x00\x08\r\n中文\tok"
	clean := SanitizeTerminalText(malicious)
	if clean != "hello world\n中文  ok" {
		t.Fatalf("unexpected sanitized output: %q", clean)
	}
}

func TestGraphemeWidthAndVisibleWidth(t *testing.T) {
	if got := GraphemeWidth("a"); got != 1 {
		t.Fatalf("expected width 1 for 'a', got %d", got)
	}
	if got := GraphemeWidth("中"); got != 2 {
		t.Fatalf("expected width 2 for '中', got %d", got)
	}
	if got := GraphemeWidth("e\u0301"); got != 1 {
		t.Fatalf("expected width 1 for combining accent, got %d", got)
	}
	if got := GraphemeWidth("🚀"); got != 2 {
		t.Fatalf("expected width 2 for rocket emoji, got %d", got)
	}
	if got := GraphemeWidth("👨\u200d👩\u200d👧"); got != 2 {
		t.Fatalf("expected width 2 for ZWJ family emoji, got %d", got)
	}
	if got := VisibleWidth("\x1b[34m你好ab\x1b[39m"); got != 6 {
		t.Fatalf("expected visible width 6, got %d", got)
	}
	if got := VisibleWidth(TruncateWidth("\x1b[34m你好世界123\x1b[39m", 7)); got != 7 {
		t.Fatalf("expected truncated width 7, got %d", got)
	}
}

func TestWrapStyledLine(t *testing.T) {
	style := CreateStyle(true)
	styled := style.Blue("你好世界hello") + " end"
	wrapped := WrapStyledLine(styled, 6)
	if len(wrapped) < 3 {
		t.Fatalf("expected >=3 wrapped lines, got %d (%v)", len(wrapped), wrapped)
	}
	for _, line := range wrapped {
		if w := VisibleWidth(line); w > 6 {
			t.Fatalf("line width exceeded 6: %d (%q)", w, line)
		}
	}
	if got := StripSGR(strings.Join(wrapped, "")); got != "你好世界hello end" {
		t.Fatalf("wrapped text corrupted: %q", got)
	}
	if !strings.Contains(wrapped[0], colWorking.open()) || !strings.HasSuffix(wrapped[0], "\x1b[0m") {
		t.Fatalf("first line did not open/reset SGR cleanly: %q", wrapped[0])
	}
	if !strings.HasPrefix(wrapped[1], colWorking.open()) {
		t.Fatalf("continuation line did not reopen SGR: %q", wrapped[1])
	}
}

func TestFormatHelpTextAlignsSummaries(t *testing.T) {
	lines := strings.Split(FormatHelpText(), "\n")
	column := -1
	for _, c := range Commands {
		usage := c.Usage
		if usage == "" {
			usage = "/" + c.Name
		}
		i := slices.IndexFunc(lines, func(l string) bool { return strings.HasSuffix(l, " "+c.Summary) })
		if i < 1 {
			t.Fatalf("no line carries the summary of /%s", c.Name)
		}
		if !strings.HasPrefix(lines[i], "  "+usage+" ") && lines[i-1] != "  "+usage {
			t.Errorf("summary of /%s is not next to its usage: %q", c.Name, lines[i])
		}
		at := strings.Index(lines[i], c.Summary)
		if column < 0 {
			column = at
		}
		if at != column {
			t.Errorf("summary of /%s starts at column %d, want %d", c.Name, at, column)
		}
	}
	for _, l := range lines {
		if w := VisibleWidth(l); w > 90 {
			t.Errorf("line is %d columns wide: %q", w, l)
		}
	}
}

func TestScreenRendererWritesOnlyTheRowsThatChanged(t *testing.T) {
	term := NewMemoryTerminalIO(MemoryTerminalOptions{Columns: 40, Rows: 3})
	renderer := NewScreenRenderer(term)
	draw := func(col int, lines ...string) string {
		term.ClearWrites()
		renderer.Render(RenderFrame{Lines: lines, Cursor: &CursorPos{Row: 2, Col: col}})
		return term.Output()
	}
	first := draw(4, "line 0", "line 1", "> hi")
	if !strings.HasPrefix(first, BSU) || !strings.HasSuffix(first, ESU) || screenOf(first) != "line 0\nline 1\n> hi" {
		t.Fatalf("first frame: %q", first)
	}
	if out := draw(4, "line 0", "line 1 updated", "> hi"); strings.Contains(out, "line 0") || !strings.Contains(out, "line 1 updated") || strings.Contains(out, "> hi") {
		t.Fatalf("one changed row: %q", out)
	}
	if out := draw(4, "line 0", "line 1 updated", "> hi"); out != "" {
		t.Fatalf("nothing changed, but %q was written", out)
	}
	if out := draw(3, "line 0", "line 1 updated", "> hi"); strings.Contains(out, "line") || !strings.Contains(out, "\x1b[3;4H") {
		t.Fatalf("only the cursor moved: %q", out)
	}
	term.Resize(20, 2)
	if out := draw(0, "a", "b"); !strings.Contains(out, "\x1b[2J") || screenOf(out) != "a\nb" {
		t.Fatalf("after a resize: %q", out)
	}
}

func TestScreenRendererClearsAfterResizeDuringFrame(t *testing.T) {
	term := NewMemoryTerminalIO(MemoryTerminalOptions{Columns: 40, Rows: 2})
	renderer := NewScreenRenderer(term)
	renderer.Render(RenderFrame{Lines: []string{"header", "old wide footer..................end"}, Columns: 40})

	// The terminal narrows before a frame laid out at the previous width finishes rendering.
	term.Resize(20, 2)
	renderer.Render(RenderFrame{Lines: []string{"header", "still 40 cols wide...............end"}, Columns: 40})

	// The follow-up frame laid out for the new width must still clear the wider lines.
	renderer.Render(RenderFrame{Lines: []string{"header", "narrow footer"}, Columns: 20})
	if got := screenOf(term.Output()); got != "header\nnarrow footer" {
		t.Fatalf("stale columns remained after resize during render:\n%q", got)
	}
}

func TestSanitizeInlineAndHeightShrink(t *testing.T) {
	style := CreateStyle(false)
	if got := SanitizeInlineText("a\r\nb\x1b[31m\nc"); got != "a b c" {
		t.Fatalf("unexpected inline sanitize: %q", got)
	}

	qLines := FormatQueuesStrip(core.QueuesSnapshot{
		Steer: []types.QueuedInput{{ID: "1", Kind: types.QueueSteer, Text: "line1\nline2", At: 1}},
	}, style)
	if len(qLines) != 1 || strings.Contains(qLines[0], "\n") {
		t.Fatalf("unexpected queue strip lines: %v", qLines)
	}

	if strings.Contains(ToolSummary(json.RawMessage(`{"command":"echo safe\rrm -rf /"}`)), "\n") {
		t.Fatal("command tool summary leaked newline")
	}
	if strings.Contains(ToolSummary(json.RawMessage(`{"path":"foo\nbar"}`)), "\n") {
		t.Fatal("path tool summary leaked newline")
	}

}

func TestRenderMarkdownGlobsMathFencesItalics(t *testing.T) {
	style := CreateStyle(true)
	globLines := RenderMarkdown("Check packages/*/dist/*.js and 2*3*4 and *real italic*.", 80, style)
	plain := StripSGR(strings.Join(globLines, "\n"))
	if !strings.Contains(plain, "packages/*/dist/*.js") || !strings.Contains(plain, "2*3*4") {
		t.Fatalf("globs/math corrupted: %q", plain)
	}
	if !strings.Contains(globLines[0], "\x1b[3mreal italic\x1b[23m") {
		t.Fatalf("italic styling missing: %q", globLines[0])
	}

	fenced := RenderMarkdown("````markdown\n```ts\nconst x = 1;\n```\n````", 80, style)
	plainFence := StripSGR(strings.Join(fenced, "\n"))
	for _, want := range []string{"│ ```ts", "│ const x = 1;", "│ ```"} {
		if !strings.Contains(plainFence, want) {
			t.Fatalf("expected %q in fenced markdown %q", want, plainFence)
		}
	}
}

// However little room there is, the card says what is asked and which keys answer, and when it leaves something out.
func TestApprovalCardNeverHidesThatSomethingIsMissing(t *testing.T) {
	command := func(text string) *ApprovalRequest {
		input, _ := json.Marshal(map[string]any{"command": text})
		return &ApprovalRequest{ID: "a", Name: "run_command", Input: input, Risk: core.RiskExec, ScopeKey: "tool:run_command"}
	}
	edit, _ := json.Marshal(map[string]any{"path": "src/" + strings.Repeat("deep/", 12) + "foo.ts", "old_string": "one\ntwo", "new_string": "a\nb\nc\nd-end"})
	for name, req := range map[string]*ApprovalRequest{
		"short":  command("one\ntwo\nlast-end"),
		"long":   command(strings.Repeat("echo step\n", 40) + "last-end"),
		"wide":   command("echo " + strings.Repeat("x", 3000) + " last-end"),
		"edit":   {ID: "e", Name: "edit_file", Input: edit, Risk: core.RiskWrite},
		"reason": {ID: "r", Name: "run_command", Input: json.RawMessage(`{"command":"last-end"}`), Risk: core.RiskExec, Reason: strings.Repeat("because of this ", 30)},
	} {
		for _, mode := range []answerMode{answerByLetter, answerByCtrl} {
			for _, width := range []int{30, 44, 76, 120} {
				for most := 6; most < 40; most++ {
					rows, complete := approvalCard(req, 1, mode, width, frameInfo{}, most)
					text := textOf(rows)
					if !strings.Contains(text, "needs you") || !strings.Contains(text, "Allow") || !strings.Contains(text, "Deny") {
						t.Fatalf("%s, %d x %d: no title or keys:\n%s", name, width, most, text)
					}
					if len(rows) > most {
						t.Fatalf("%s, %d x %d: %d rows", name, width, most, len(rows))
					}
					if complete != strings.Contains(strings.ReplaceAll(text, "\n", ""), "end") || complete == strings.Contains(text, "shows the whole") {
						t.Fatalf("%s, %d x %d: complete is %v:\n%s", name, width, most, complete, text)
					}
					for _, r := range rows {
						if w := VisibleWidth(r.text) + 2*r.pad; r.bg == "" && r.right == "" && w > width && !strings.Contains(r.text, "shows the whole") {
							t.Fatalf("%s: a row of %d columns in %d: %q", name, w, width, r.text)
						}
					}
				}
			}
		}
	}
}

// With several folders a command says which one it is for, and whoever answers has to see it.
func TestApprovalOfACommandNamesItsFolder(t *testing.T) {
	for input, want := range map[string]string{
		`{"command":"make","cwd":"api/src"}`:        "Command in api/src",
		`{"command":"make","cwd":"a\u001b[2J\npi"}`: "Command in " + SanitizeInlineText("a\x1b[2J\npi"),
		`{"command":"make"}`:                        "Command",
	} {
		body := ApprovalBody("run_command", json.RawMessage(input))
		if body.Label != want || strings.ContainsAny(body.Label, "\x1b\n") || len(body.Lines) != 1 || body.Lines[0] != "make" {
			t.Errorf("%s: %+v, want the label %q", input, body, want)
		}
	}
}
