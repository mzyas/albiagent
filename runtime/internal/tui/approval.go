package tui

import (
	"fmt"
	"iter"
	"slices"
	"strings"
)

// layout returns the request body, kept on the request because it can hold a whole file and the card is
// redrawn on every frame.
func (r *ApprovalRequest) layout() *RequestBody {
	if r.body == nil {
		body := ApprovalBody(r.Name, r.Input)
		r.body = &body
	}
	return r.body
}

// approvalPreviewRows is the most rows of a request its card shows.
const approvalPreviewRows = 10

// minCardRows is how many rows it takes to show what a request is about along with the keys that answer it.
const minCardRows = 4

// answerMode says which keys answer a request where it is shown.
type answerMode int

const (
	answerByLetter answerMode = iota // a, s, d
	answerByCtrl                     // the letters go into the message box
)

func (s Style) button(key, label string, ground rgb, keyColor func(string) string) string {
	if !s.enabled {
		return "[" + key + "] " + label
	}
	return s.on(ground, " "+s.Bold(keyColor(key))+" "+label+" ")
}

// answerButtons is the row of keys that answer req, in as many rows as they need.
func answerButtons(req *ApprovalRequest, mode answerMode, view string, width int, style Style) []row {
	build := func(session string) []string {
		if mode == answerByCtrl {
			return []string{
				style.button("^Y", "Allow", colWorkingSoft, style.Blue),
				style.button("^N", "Deny", colSunken, style.Red),
				style.Dim("Tab for more"),
			}
		}
		out := []string{style.button("a", "Allow", colWorkingSoft, style.Blue)}
		if req.ScopeKey != "" {
			out = append(out, style.button("s", session, colSunken, style.Blue))
		}
		out = append(out, style.button("d", "Deny", colSunken, style.Red))
		if view != "" {
			out = append(out, style.button("v", view, colSunken, style.Blue))
		}
		return append(out, style.button("r", "Reply", colSunken, style.Blue))
	}
	buttons := build("Allow for session")
	if VisibleWidth(strings.Join(buttons, " ")) > width {
		buttons = build("Session")
	}
	var out []row
	line := ""
	for _, b := range buttons {
		if line != "" && VisibleWidth(line)+1+VisibleWidth(b) > width {
			out = append(out, row{text: line})
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += b
	}
	return append(out, row{text: line})
}

// requestTitle is what a request wants to do, and to what.
func requestTitle(req *ApprovalRequest, style Style) string {
	title := style.Blue(toolVerb(req.Name))
	if changesFile(req.Name) {
		title += " " + req.layout().Label
	}
	return title
}

// needsYou is the line over the keys that answer req.
func (f frameInfo) needsYou(req *ApprovalRequest) string {
	return f.waitMark() + " " + f.style.Bold(f.style.AttentionText("needs you")) + f.style.Dim(" · ") + requestTitle(req, f.style)
}

func requestNote(req *ApprovalRequest, style Style) string {
	note := style.AttentionText("risk " + SanitizeInlineText(string(req.Risk)))
	if req.diff != nil {
		note = req.diff.counts(style) + style.Dim(" · ") + note
	}
	return note
}

func bodyLine(line string, body *RequestBody, style Style) string {
	switch {
	case !body.Preformatted:
		return line
	case strings.HasPrefix(line, "- "):
		return style.Red(line)
	}
	return style.Green(line)
}

// requestLines is everything req would run or write, one line each: the changed lines if it has a diff, else its input.
func requestLines(req *ApprovalRequest, style Style) iter.Seq[string] {
	return func(yield func(string) bool) {
		if req.diff == nil || len(req.diff.Hunks) == 0 {
			body := req.layout()
			for _, line := range body.Lines {
				if !yield(bodyLine(line, body, style)) {
					return
				}
			}
			return
		}
		for _, h := range req.diff.Hunks {
			if !yield(style.Dim(h.title())) {
				return
			}
			for _, l := range h.Lines {
				if l.Kind == ' ' {
					continue
				}
				color := style.Green
				if l.Kind == '-' {
					color = style.Red
				}
				if !yield(color(string(l.Kind) + " " + SanitizeInlineText(l.Text))) {
					return
				}
			}
		}
		if req.diff.Note != "" {
			yield(style.AttentionText("· " + req.diff.Note))
		}
	}
}

// countRequestLines is how many lines requestLines has, without making them.
func countRequestLines(req *ApprovalRequest) int {
	d := req.diff
	if d == nil || len(d.Hunks) == 0 {
		return len(req.layout().Lines)
	}
	n := len(d.Hunks) + d.Added + d.Removed
	if d.Note != "" {
		n++
	}
	return n
}

// approvalCard is the inside of the card shown while req waits for an answer, in at most maxRows rows as long as its
// title and the keys fit in them. complete is false when part of the request is not in it; the card then says so.
func approvalCard(req *ApprovalRequest, pendingCount int, mode answerMode, width int, f frameInfo, maxRows int) (rows []row, complete bool) {
	style := f.style
	width = max(1, width)
	view := "View all"
	if req.diff != nil {
		view = "View diff"
	}
	buttons := answerButtons(req, mode, view, width, style)

	title := f.needsYou(req)
	note := requestNote(req, style)
	if pendingCount > 1 {
		note = style.Dim(fmt.Sprintf("+%d more · ", pendingCount-1)) + note
	}

	var detail []row
	// What the title row has to cut off is said in full below it.
	if VisibleWidth(title)+1+VisibleWidth(note) > width {
		detail = textRows(WrapStyledLine(requestTitle(req, style), width), row{})
	}
	if req.Reason != "" {
		for line := range strings.SplitSeq(SanitizeTerminalText(req.Reason), "\n") {
			detail = append(detail, textRows(WrapWords(style.AttentionText(line), width), row{})...)
		}
	}
	if !changesFile(req.Name) {
		detail = append(detail, textRows(WrapStyledLine(style.Dim(req.layout().Label), width), row{})...)
	}

	room := max(0, maxRows-1-len(buttons))
	ground := style.bg(colSurface)
	limit := min(room, len(detail)+approvalPreviewRows)
	complete = len(detail) <= limit
	shown := 0
	for line := range requestLines(req, style) {
		if len(detail) >= limit {
			complete = false
			break
		}
		// Only as much of a line as could be shown is wrapped: the rest would cost time on every frame.
		head := line
		if most := (limit + 1) * width * 4; len(head) > most {
			head = strings.ToValidUTF8(head[:most], "")
		}
		parts := WrapStyledLine(head, max(4, width-2))
		if len(detail)+len(parts) > limit {
			parts, complete = parts[:limit-len(detail)], false
		} else {
			shown++
		}
		detail = append(detail, textRows(parts, row{bg: ground, pad: 1})...)
		if !complete {
			break
		}
	}
	if !complete && limit > 0 {
		more := "… more of it below"
		if left := countRequestLines(req) - shown; left > 0 {
			more = "… " + plural(left, "more line", "more lines")
		}
		key := "v"
		if mode == answerByCtrl {
			key = "Tab, then v"
		}
		detail = append(detail[:limit-1:limit-1], row{text: style.AttentionText(more + " · " + key + " shows the whole request")})
	}
	return slices.Concat([]row{{text: title, right: note}}, detail, buttons), complete
}

// requestRows is the whole request, nothing in it shortened.
func requestRows(req *ApprovalRequest, width int, style Style) []row {
	var out []row
	add := func(line string) {
		out = append(out, textRows(WrapStyledLine(line, max(4, width)), row{})...)
	}
	add(requestTitle(req, style) + style.Dim(" · ") + requestNote(req, style))
	if req.Reason != "" {
		for line := range strings.SplitSeq(SanitizeTerminalText(req.Reason), "\n") {
			add(style.AttentionText(line))
		}
	}
	body := req.layout()
	add(style.Dim(body.Label + ":"))
	for _, line := range body.Lines {
		add(bodyLine(line, body, style))
	}
	return out
}
