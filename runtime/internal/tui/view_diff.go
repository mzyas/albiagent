package tui

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/core"
)

// diffReview is the full-screen view of what changed. It starts at the change that waits for an answer, if one does.
type diffReview struct {
	file     fileKey
	request  string // the ID of the request it was opened for, "" for none
	line     int    // the line the cursor is on, in fileDiff.all
	top      int    // the first row in sight
	split    bool
	onFiles  bool // the keys move in the list of files
	bracket  string
	viewed   map[fileKey]bool
	comments []diffComment
	editing  *Composer // the comment being written, about the line the cursor is on
	laid     laidDiff
}

// fileKey names a file under review: the same one can be on disk and in a request.
type fileKey struct{ request, path string }

type diffComment struct {
	file fileKey
	line diffLine
	text string
}

func (f changedFile) key() fileKey { return fileKey{f.request, f.path} }

// openReview shows the diff of the file with that key, or else of the first one.
func (a *TuiApp) openReview(key fileKey) {
	files := a.changedFiles()
	if len(files) == 0 {
		a.setHint("There are no changes to review.")
		return
	}
	i := max(0, slices.IndexFunc(files, func(f changedFile) bool { return f.key() == key }))
	a.review = &diffReview{file: files[i].key(), viewed: map[fileKey]bool{}}
	if files[0].request != "" {
		a.review.request = a.pendingID
	}
}

// closeReview leaves the review. Comments nobody was sent go into the message box.
func (a *TuiApp) closeReview() {
	text := a.review.commentText()
	a.review = nil
	if text != "" {
		a.addDraft(text)
	}
}

func (a *TuiApp) addDraft(text string) {
	if draft := a.composer.Text(); strings.TrimSpace(draft) != "" {
		text = strings.TrimRight(draft, "\n") + "\n" + text
	}
	a.composer.SetText(text, len(text))
	a.setFocus(paneComposer)
}

func (l diffLine) number() int {
	if l.Kind == '-' {
		return l.Old
	}
	return l.New
}

func (r *diffReview) commentText() string {
	if len(r.comments) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Comments on the diff:")
	for _, c := range r.comments {
		side := ""
		if c.line.Kind == '-' {
			side = " (removed line)"
		}
		fmt.Fprintf(&b, "\n- %s:%d%s `%s`: %s", c.file.path, c.line.number(), side, strings.TrimSpace(c.line.Text), c.text)
	}
	return b.String()
}

// current returns the file on the screen and where it is in files; the file is nil when there are none left.
func (r *diffReview) current(files []changedFile) (*changedFile, int) {
	if len(files) == 0 {
		return nil, 0
	}
	i := max(0, slices.IndexFunc(files, func(f changedFile) bool { return f.key() == r.file }))
	return &files[i], i
}

func (r *diffReview) show(f changedFile) {
	if r.file != f.key() {
		r.file, r.line, r.top = f.key(), 0, 0
	}
}

// commentWidth is the room for a comment in a diff of that width.
func commentWidth(width int) int { return max(10, width-14) }

func (r *diffReview) commentRows(style Style, width int) func(int, diffLine) []row {
	return func(i int, l diffLine) []row {
		var out []row
		ground := style.bg(colAttentionSoft)
		for _, c := range r.comments {
			if c.file != r.file || c.line != l {
				continue
			}
			for j, part := range WrapWords(SanitizeInlineText(c.text), commentWidth(width)) {
				mark := "  "
				if j == 0 {
					mark = style.Attention("◆") + " "
				}
				out = append(out, row{text: strings.Repeat(" ", 10) + mark + part, bg: ground, pad: 1})
			}
		}
		if r.editing != nil && i == r.line {
			out = append(out, row{text: strings.Repeat(" ", 10) + style.AttentionText(fmt.Sprintf("comment on line %d", l.number())) + style.Dim(" · sent with Deny or Reply"), right: style.Dim("esc cancel · ⏎ save"), bg: ground, pad: 1})
			laid := r.editing.Layout(commentWidth(width), "", "", 0, 6, style.Dim("What should be different?"))
			for j, line := range laid.Lines {
				one := row{text: strings.Repeat(" ", 10) + line, bg: ground, pad: 1}
				if j == laid.Cursor.Row {
					one.caret = 10 + laid.Cursor.Col + 1
				}
				out = append(out, one)
			}
		}
		return out
	}
}

// rows lays out d, whose lines are lines, with the comments on it.
func (r *diffReview) rows(d *fileDiff, lines []diffLine, width int, style Style) []diffRow {
	how := diffUnified
	if r.split {
		how = diffSplit
	}
	rows := r.laid.of(d, width, how, style)
	if len(r.comments) == 0 && r.editing == nil {
		return rows
	}
	return withNotes(rows, lines, r.commentRows(style, width))
}

// reviewedRequest is the request this review can answer: the one it was opened for, while that is the one that waits.
func (a *TuiApp) reviewedRequest() *ApprovalRequest {
	if a.review == nil {
		return nil
	}
	return a.waitingRequest(a.review.request)
}

func (a *TuiApp) drawReview(c *canvas) {
	s, r := a.style, a.review
	files := a.changedFiles()
	file, at := r.current(files)
	if file == nil {
		c.put(2, 1, c.w-4, s.Dim("The changes are gone · q to go back"))
		return
	}
	r.file = file.key()
	mode := s.Dim("unified · ") + s.Blue("u") + s.Dim(" to split")
	if r.split {
		mode = s.Dim("split · ") + s.Blue("u") + s.Dim(" to unify")
	}
	c.row(0, 0, c.w, row{text: s.Bold("Diff review") + s.Dim(" › ") + a.title() + "  " + s.Dim(a.changesLabel()), right: mode, bg: s.bg(colSurface), pad: 1})

	body := rect{0, 1, c.w, max(0, c.h-2)}
	if req := a.reviewedRequest(); req != nil {
		a.drawAnswerBar(c, &body, req)
	}
	list := rect{}
	if c.w >= mediumColumns {
		list = rect{body.x, body.y, 36, body.h}
		body.x, body.w = 37, body.w-37
	} else if r.onFiles {
		list, body = body, rect{}
	}
	if list.w > 0 {
		a.drawReviewFiles(c, list, files, at)
	}

	d := file.diff
	place := ""
	if body.w > 0 {
		in := a.reviewFrame(c, body, SanitizeInlineText(file.path), !r.onFiles)
		if d == nil {
			c.put(in.x, in.y, in.w, s.Dim(a.noDiffText()))
		} else {
			lines, starts := d.all()
			r.line = max(0, min(r.line, len(lines)-1))
			rows := r.rows(d, lines, in.w, s)
			first := max(0, slices.IndexFunc(rows, func(dr diffRow) bool { return dr.has(r.line) }))
			last := first
			for last+1 < len(rows) && (rows[last+1].has(r.line) || (r.editing != nil && rows[last+1].halves == nil && last+1-first < in.h)) {
				last++
			}
			if first == 1 {
				first = 0 // with the header of its hunk
			}
			r.top = keepVisible(r.top, first, last+1, in.h, len(rows))
			cursor := r.line
			if r.onFiles {
				cursor = -1
			}
			for i := range in.h {
				if r.top+i < len(rows) {
					c.diffRow(in.x, in.y+i, in.w, rows[r.top+i], cursor, s)
				}
			}
			if r.top+in.h >= len(rows) {
				r.viewed[r.file] = true
			}
			if len(lines) > 0 {
				hunk := 1
				for i, start := range starts {
					if r.line >= start {
						hunk = i + 1
					}
				}
				place = fmt.Sprintf("hunk %d of %d · line %d", hunk, len(starts), lines[r.line].number())
			}
		}
	}
	keys := []keyHint{{"j k", "line"}, {"]c [c", "hunk"}, {"Tab", "files"}, {"c", "comment"}, {"u", "split"}, {"r", "reply"}, {"q", "back"}}
	if r.onFiles {
		keys = []keyHint{{"j k", "file"}, {"⏎", "read"}, {"Tab", "diff"}, {"q", "back"}}
	}
	if r.editing != nil {
		keys = []keyHint{{"⏎", "save"}, {"^J", "new line"}, {"esc", "cancel"}}
	}
	a.drawFooter(c, rect{0, c.h - 1, c.w, 1}, keys, place)
}

func (a *TuiApp) reviewFrame(c *canvas, r rect, title string, focused bool) rect {
	if r.h < 6 || c.w < 60 {
		return r
	}
	edge := colBorder
	if focused {
		edge = colWorking
		title = a.style.Blue(title)
	}
	c.box(r, a.style, edge, a.style.Bold(title))
	return r.inset(1, 1)
}

// drawAnswerBar puts the keys that answer req at the bottom of body and takes their rows off it.
func (a *TuiApp) drawAnswerBar(c *canvas, body *rect, req *ApprovalRequest) {
	s := a.style
	inside := body.w - 4
	title, note := a.frameInfo().needsYou(req), requestNote(req, s)
	rows := []row{{text: title, right: note}}
	if VisibleWidth(title)+1+VisibleWidth(note) > inside {
		rows = textRows(WrapStyledLine(title+" "+note, inside), row{})
	}
	rows = append(rows, answerButtons(req, answerByLetter, "", inside, s)...)
	h := min(body.h, len(rows)+2)
	bar := rect{body.x, body.y + body.h - h, body.w, h}
	body.h -= h
	c.fill(bar, s.bg(colAttentionSoft))
	c.box(bar, s, colAttentionEdge, "")
	c.rows(bar.inset(2, 1), rows, 0)
}

func (a *TuiApp) drawReviewFiles(c *canvas, r rect, files []changedFile, at int) {
	s := a.style
	in := a.reviewFrame(c, r, "Files", a.review.onFiles)
	if in.x == r.x+1 {
		in = r.inset(2, 1)
	}
	var rows []row
	chosen := 0
	group := "\x00"
	for i, f := range files {
		dir, name := path.Split(SanitizeInlineText(f.path))
		if f.request != "" {
			dir, name = "waiting for you", SanitizeInlineText(f.path)
		}
		if dir != group {
			group = dir
			if dir == "" {
				dir = "./"
			}
			rows = append(rows, row{text: s.Dim("▾ " + dir)})
		}
		one := row{text: "  " + statusLetter(f.status, s) + " " + name}
		if f.diff != nil {
			one.right = f.diff.counts(s)
		}
		if a.review.viewed[f.key()] {
			one.right = strings.TrimSpace(one.right + " " + s.Green("✓"))
		}
		if i == at {
			chosen = len(rows)
			one.bg = s.bg(colSunken)
			if a.review.onFiles {
				one.bg = s.bg(colActive)
			}
		}
		rows = append(rows, one)
	}

	var hunks []row
	if d := files[at].diff; d != nil && in.h >= 16 {
		lines, starts := d.all()
		hunks = append(hunks, row{}, row{text: s.Dim("Hunks in " + path.Base(SanitizeInlineText(files[at].path)))})
		for i, h := range d.Hunks {
			end := starts[i] + len(h.Lines)
			comments := 0
			for _, cm := range a.review.comments {
				if cm.file == files[at].key() && slices.Contains(lines[starts[i]:end], cm.line) {
					comments++
				}
			}
			text := strings.TrimSpace(SanitizeInlineText(h.Scope))
			if text == "" {
				text = strings.Trim(h.Header, "@ ")
			}
			one := row{text: "  " + text}
			if comments > 0 {
				one.right = s.AttentionText(plural(comments, "comment", "comments"))
			}
			if a.review.line >= starts[i] && a.review.line < end {
				one.text = s.Blue("›") + " " + text
			}
			hunks = append(hunks, one)
		}
		if most := in.h / 2; len(hunks) > most {
			hunks = append(hunks[:most-1:most-1], row{text: s.Dim(fmt.Sprintf("  … %d more", len(hunks)-most+1))})
		}
	}
	viewed := 0
	for _, f := range files {
		if a.review.viewed[f.key()] {
			viewed++
		}
	}
	foot := []row{{}, {text: s.Dim(fmt.Sprintf("Viewed %d / %d", viewed, len(files)))}, {text: s.bar(max(0, in.w), viewed, len(files))}}
	if in.h < 10 {
		foot = nil
	}
	listed := max(0, in.h-len(hunks)-len(foot))
	if listed == 0 {
		return
	}
	c.rows(rect{in.x, in.y, in.w, listed}, rows, keepVisible(0, chosen, chosen+1, listed, len(rows)))
	used := min(listed, len(rows))
	c.rows(rect{in.x, in.y + used, in.w, len(hunks)}, hunks, 0)
	c.rows(rect{in.x, in.y + in.h - len(foot), in.w, len(foot)}, foot, 0)
}

func (a *TuiApp) reviewKey(ev KeyEvent) {
	r := a.review
	if r.editing != nil {
		a.commentKey(ev)
		return
	}
	files := a.changedFiles()
	file, at := r.current(files)
	if file == nil || ev.Name == "escape" || ev.is("q") {
		a.closeReview()
		return
	}
	bracket := r.bracket
	r.bracket = ""
	page := max(1, a.terminal.Rows()-8)
	by := ev.scroll(page)
	switch {
	case by != 0:
	case ev.is(" "):
		by = page
	case ev.Name == "tab":
		r.onFiles = !r.onFiles
	case ev.Name == "enter":
		r.onFiles = false
	case ev.is("u"):
		r.split = !r.split
	case ev.is("]"), ev.is("["):
		r.bracket = ev.Text
	case ev.is("c") && bracket != "":
		r.jumpHunk(file.diff, bracket == "]")
	case ev.is("c"):
		if file.diff != nil && len(file.diff.Hunks) > 0 {
			r.onFiles = false
			r.editing = NewComposer()
		}
	case ev.is("r"):
		a.replyFromReview()
	default:
		if req := a.reviewedRequest(); req != nil {
			a.answerKey(ev, req)
		}
	}
	if by == 0 {
		return
	}
	if r.onFiles {
		r.show(files[max(0, min(at+by, len(files)-1))])
		return
	}
	if file.diff != nil {
		lines, _ := file.diff.all()
		r.line = max(0, min(r.line+by, len(lines)-1))
	}
}

func (r *diffReview) jumpHunk(d *fileDiff, forward bool) {
	if d == nil {
		return
	}
	_, starts := d.all()
	if forward {
		if i := slices.IndexFunc(starts, func(at int) bool { return at > r.line }); i >= 0 {
			r.line = starts[i]
		}
		return
	}
	for _, at := range slices.Backward(starts) {
		if at < r.line {
			r.line = at
			return
		}
	}
}

// replyFromReview sends the comments: as the answer to the request, which denies it, or else as a message to finish.
func (a *TuiApp) replyFromReview() {
	req := a.reviewedRequest()
	text := a.review.commentText()
	switch {
	case req != nil && text != "":
		a.review = nil
		a.answer(req.ID, core.ApprovalResponse{Reason: text})
	case req != nil:
		a.review = nil
		a.startReply(req.ID)
	default:
		a.closeReview()
		a.setFocus(paneComposer)
	}
}

func (a *TuiApp) commentKey(ev KeyEvent) {
	r := a.review
	switch {
	case ev.Name == "escape":
		r.editing = nil
	case ev.Name == "enter" && !ev.Shift && !ev.Alt:
		text := strings.TrimSpace(r.editing.Text())
		r.editing = nil
		file, _ := r.current(a.changedFiles())
		if text == "" || file == nil || file.diff == nil {
			return
		}
		if lines, _ := file.diff.all(); r.line < len(lines) {
			r.comments = append(r.comments, diffComment{file: r.file, line: lines[r.line], text: text})
		}
	case ev.Name == "enter", ev.Ctrl && ev.Name == "j":
		r.editing.Newline()
	default:
		editKey(r.editing, ev, commentWidth(r.laid.width), 0)
	}
}
