package tui

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/core"
)

// settledRows keeps the rows of an item that is done, for one look of it.
type settledRows struct {
	look settledLook
	rows []row
}

// settledLook is all that can still change the rows of such an item: more calls can join it, and when a message was sent
// can become known later.
type settledLook struct {
	width int
	style Style
	calls int
	at    time.Time
}

// block is a run of rows in the conversation. The lines of an answer that is streaming stay plain strings: there can be
// thousands, and only those on the screen are ever looked at.
type block struct {
	rows  []row
	lines []string
	item  *ChatItem // nil for the blank rows and labels between items
}

func (b block) len() int { return len(b.rows) + len(b.lines) }

func (b block) at(i int) row {
	if i < len(b.rows) {
		return b.rows[i]
	}
	return row{text: b.lines[i-len(b.rows)]}
}

func (item *ChatItem) isSettled() bool {
	switch item.Kind {
	case ItemAssistant:
		return !item.Live
	case ItemTools:
		for _, call := range item.Calls {
			if call.Result == nil {
				return false
			}
		}
	}
	return true
}

// frameInfo is what the look of a running item depends on besides the item.
type frameInfo struct {
	style   Style
	now     time.Time
	bright  bool            // the half of the pulse in which a mark is lit
	waiting map[string]bool // the calls that need the user's answer
}

// runMark is the mark of something that is going on.
func (f frameInfo) runMark() string {
	if f.bright {
		return f.style.Blue("●")
	}
	return f.style.fg(colWorkingDim, "●")
}

// waitMark is the mark of something that waits for the user.
func (f frameInfo) waitMark() string {
	if f.bright {
		return f.style.Attention("◉")
	}
	return f.style.fg(colAttentionDim, "◉")
}

// conversationBlocks lays out the whole conversation in width columns.
func conversationBlocks(items []*ChatItem, width int, f frameInfo) []block {
	var out []block
	var prev *ChatItem
	named := false // the answer to the last message has its label already
	for _, item := range items {
		b := itemBlock(item, width, f)
		if b.len() == 0 {
			continue
		}
		if prev != nil && !(prev.Kind == item.Kind && (item.Kind == ItemTools || item.Kind == ItemNotice)) {
			out = append(out, block{rows: []row{{}}})
		}
		switch item.Kind {
		case ItemUser:
			named = false
		case ItemAssistant:
			if !named {
				out = append(out, block{rows: []row{{text: f.style.Dim("albiagent")}}})
			}
			named = true
		}
		out = append(out, b)
		prev = item
	}
	return out
}

func itemBlock(item *ChatItem, width int, f frameInfo) block {
	if item.Kind == ItemAssistant && item.Live {
		var b block
		b.item = item
		if thought := strings.TrimSpace(item.Reasoning); thought != "" {
			b.rows = append(b.rows, row{text: f.style.Dim("· thinking…")})
			lines, _ := tailLines(item.Reasoning, 4)
			for _, l := range lines {
				for _, part := range WrapWords(f.style.Dim(f.style.Italic(l)), max(4, width-2)) {
					b.rows = append(b.rows, row{text: "  " + part})
				}
			}
		} else if item.Text == "" {
			b.rows = []row{{text: f.runMark() + " " + f.style.Dim("thinking…")}}
		}
		if item.Text != "" {
			// Its finished lines are kept on the item: rendering a long answer again on every frame stalls the terminal.
			if item.stream == nil || item.stream.width != width || item.stream.style != f.style {
				item.stream = &streamingMarkdown{width: width, style: f.style}
			}
			b.lines = item.stream.render(item.Text)
		}
		return b
	}
	if !item.isSettled() {
		return block{rows: itemRows(item, width, f), item: item}
	}
	if look := (settledLook{width, f.style, len(item.Calls), item.At}); item.settled == nil || item.settled.look != look {
		item.settled = &settledRows{look, itemRows(item, width, f)}
	}
	return block{rows: item.settled.rows, item: item}
}

func itemRows(item *ChatItem, width int, f frameInfo) []row {
	style := f.style
	switch item.Kind {
	case ItemUser:
		ground, who := style.bg(colUserBubble), "› you"
		if item.MsgKind == "insert" {
			ground, who = style.bg(colInsertBubble), "↳ you · inserted"
		}
		at := ""
		if !item.At.IsZero() {
			at = style.Dim(item.At.Format("15:04"))
		}
		out := []row{{text: style.Dim(who), right: at, bg: ground, pad: 1}}
		for line := range strings.SplitSeq(SanitizeTerminalText(item.Text), "\n") {
			out = append(out, textRows(WrapWords(line, max(4, width-2)), row{bg: ground, pad: 1})...)
		}
		return out
	case ItemAssistant:
		var out []row
		if thought := strings.TrimSpace(item.Reasoning); thought != "" {
			out = append(out, row{text: style.Dim(fmt.Sprintf("· thought (%d chars)", utf8.RuneCountInString(thought)))})
		}
		if strings.TrimSpace(item.Text) != "" {
			out = append(out, textRows(RenderMarkdown(item.Text, width, style), row{})...)
		}
		return out
	case ItemTools:
		var out []row
		for _, call := range item.Calls {
			out = append(out, toolRows(call, width, f)...)
		}
		return out
	case ItemNotice:
		return messageRows("· ", item.Text, width, style.Dim)
	case ItemError:
		return messageRows("× ", item.Text, width, style.Red)
	}
	return nil
}

// messageRows is a notice or an error behind its mark. Its lines are wrapped as they are: some are laid out in columns.
func messageRows(mark, text string, width int, color func(string) string) []row {
	var out []row
	for line := range strings.SplitSeq(SanitizeTerminalText(text), "\n") {
		for _, part := range WrapWords(color(line), max(4, width-2)) {
			out = append(out, row{text: color(mark) + part})
			mark = "  "
		}
	}
	return out
}

// toolVerb is the short name a tool goes by.
func toolVerb(name string) string {
	switch name {
	case "read_file":
		return "read"
	case "list_dir":
		return "list"
	case "write_file":
		return "write"
	case "edit_file":
		return "edit"
	case "run_command":
		return "exec"
	}
	return SanitizeInlineText(name)
}

// changesFile says whether the tool writes one file, so that a call of it can be shown as a diff.
func changesFile(tool string) bool { return tool == "write_file" || tool == "edit_file" }

// acts says whether the call can change something.
func (c *ToolCall) acts() bool { return c.Risk != core.RiskRead }

func (c *ToolCall) summary() string {
	if c.target == nil {
		s := ToolSummary(c.Input)
		c.target = &s
	}
	return *c.target
}

const (
	toolVerbWidth  = 6
	toolIndent     = 2 + toolVerbWidth
	liveToolLines  = 6
	doneToolLines  = 8
	errorToolLines = 6
)

// toolRows is a call's row (mark, verb, target, and what came of it) and the end of its output where that says something.
func toolRows(call *ToolCall, width int, f frameInfo) []row {
	style := f.style
	verb := toolVerb(call.Name)
	if pad := toolVerbWidth - VisibleWidth(verb); pad > 0 {
		verb += strings.Repeat(" ", pad)
	} else {
		verb += " "
	}
	if call.acts() {
		verb = style.Blue(verb)
	}

	var mark, note, output string
	limit := 0
	color := style.Dim
	switch {
	case call.Result == nil && f.waiting[call.ID]:
		mark, note = f.waitMark(), style.AttentionText("waiting")
	case call.Result == nil:
		mark = f.runMark()
		parts := []string{"running"}
		if live := call.Live; live != nil {
			if live.Status != "" {
				parts[0] = SanitizeInlineText(live.Status)
			}
			if live.Progress != nil {
				parts = append(parts, fmt.Sprintf("%d%%", int(math.Round(*live.Progress*100))))
			}
			output, limit = live.Text, liveToolLines
		}
		if !call.startedAt.IsZero() {
			parts = append(parts, formatElapsed(f.now.Sub(call.startedAt)))
		}
		note = style.Dim(strings.Join(parts, " · "))
	case call.Result.IsError:
		mark, note = style.Red("×"), style.Red("failed")
		output, limit, color = call.Result.Content, errorToolLines, style.Red
	default:
		mark, note = style.Green("✓"), resultNote(call, style)
		if call.acts() && !changesFile(call.Name) {
			output, limit = call.Result.Content, doneToolLines
			if call.Name == "run_command" {
				output = strings.TrimPrefix(output, "exit 0\n")
			}
		}
	}

	out := []row{{text: mark + " " + verb + call.summary(), right: note}}
	indent := strings.Repeat(" ", min(toolIndent, max(0, width-20)))
	lines, hidden := tailLines(output, limit)
	if hidden > 0 {
		out = append(out, row{text: indent + style.Dim(fmt.Sprintf("… %d earlier lines", hidden))})
	}
	for _, l := range lines {
		for _, part := range WrapStyledLine(color(l), max(8, width-len(indent)-2)) {
			out = append(out, row{text: indent + color("│ ") + part})
		}
	}
	return out
}

var (
	matchesRe  = regexp.MustCompile(`(?:^|\n)(\d+) matches in \d+ files`)
	exitCodeRe = regexp.MustCompile(`^exit (\S+)`)
)

// resultNote says in a word or two what a finished call found or did.
func resultNote(call *ToolCall, style Style) string {
	content := call.Result.Content
	switch call.Name {
	case "read_file":
		return style.Dim(plural(len(textLines(content)), "line", "lines"))
	case "list_dir":
		if content == "(empty)" {
			return style.Dim("empty")
		}
		return style.Dim(plural(len(textLines(content)), "entry", "entries"))
	case "grep":
		if m := matchesRe.FindStringSubmatch(content); m != nil {
			n, _ := strconv.Atoi(m[1])
			return style.Dim(plural(n, "match", "matches"))
		}
		return style.Dim("no matches")
	case "write_file", "edit_file":
		if change, ok := parseFileChange(call.Name, call.Input); ok {
			return change.counts(style)
		}
	case "run_command":
		if m := exitCodeRe.FindStringSubmatch(content); m != nil && m[1] != "0" {
			return style.Red("exit " + SanitizeInlineText(m[1]))
		}
	}
	return ""
}

// formatElapsed is a duration in the largest two units that say something: 4s, 2m 5s, 1h 3m.
func formatElapsed(d time.Duration) string {
	s := int(max(0, d).Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
}

// formatAgo is how long ago something was: now, 26m, 3h, 2d, then the date.
func formatAgo(at, now time.Time) string {
	switch d := now.Sub(at); {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return at.Format("2 Jan")
}
