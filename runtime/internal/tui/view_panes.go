package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// sessionsPane is the list of sessions.
type sessionsPane struct {
	list      []server.SessionSummary
	failed    map[string]bool // whose last turn did not finish
	cursor    string          // the ID of the chosen one, "" for the open one
	filter    string
	filtering bool
	deleting  string // the ID of the one to delete, once that is confirmed
	top       int
}

func (p *sessionsPane) shown() []server.SessionSummary {
	want := strings.ToLower(strings.TrimSpace(p.filter))
	if want == "" {
		return p.list
	}
	var out []server.SessionSummary
	for _, s := range p.list {
		if strings.Contains(strings.ToLower(s.Title+" "+s.Cwd+" "+s.Model), want) {
			out = append(out, s)
		}
	}
	return out
}

// chosen returns the index of the chosen one in list.
func (p *sessionsPane) chosen(list []server.SessionSummary, open string) int {
	id := p.cursor
	if id == "" {
		id = open
	}
	return max(0, slices.IndexFunc(list, func(s server.SessionSummary) bool { return s.ID == id }))
}

func (p *sessionsPane) move(list []server.SessionSummary, open string, by int) {
	if len(list) > 0 {
		p.cursor = list[max(0, min(p.chosen(list, open)+by, len(list)-1))].ID
	}
}

func dayOf(at, now time.Time) string {
	day := func(t time.Time) time.Time {
		y, m, d := t.Date()
		return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	}
	switch days := int(day(now).Sub(day(at)).Hours() / 24); {
	case days <= 0:
		return "Today"
	case days == 1:
		return "Yesterday"
	case days < 7:
		return "This week"
	}
	return "Earlier"
}

func (a *TuiApp) sessionMark(s server.SessionSummary, f frameInfo) (mark, state string) {
	switch {
	case s.Pending > 0:
		return f.waitMark(), a.style.AttentionText("needs you")
	case s.Status == "running":
		return f.runMark(), "running"
	case a.sessions.failed[s.ID]:
		return a.style.Red("×"), "stopped"
	case s.MessageCount == 0:
		return a.style.Dim("○"), "new"
	}
	return a.style.Green("✓"), "done"
}

func (a *TuiApp) drawSessions(c *canvas, r rect) {
	if r.h <= 0 {
		return
	}
	s, f, p := a.style, a.frameInfo(), &a.sessions
	filter := row{text: s.Dim("/ filter…")}
	if p.filtering || p.filter != "" {
		filter = s.field(p.filter)
		if !p.filtering {
			filter.caret = 0
		}
	}
	c.row(r.x, r.y, r.w, filter)

	list := p.shown()
	chosen := p.chosen(list, a.active.ID)
	var rows []row
	from, group := 0, ""
	for i, one := range list {
		at := time.UnixMilli(one.UpdatedAt)
		if day := dayOf(at, f.now); day != group {
			group = day
			rows = append(rows, row{text: s.Dim(day), pad: 1})
		}
		title := SanitizeInlineText(one.Title)
		if strings.TrimSpace(title) == "" {
			title = untitled
		}
		if one.ID == a.active.ID {
			title = s.Bold(title)
		}
		mark, state := a.sessionMark(one, f)
		about := s.Dim(state + " · " + formatAgo(at, f.now))
		if len(one.Roots) > 0 {
			about += s.Dim(" · " + SanitizeInlineText(one.Roots[0].Name))
		}
		if p.deleting == one.ID {
			about = s.Red("delete for good? y / n")
		}
		ground := ""
		if i == chosen {
			from = len(rows)
			ground = s.bg(colSunken)
			if a.focus == paneSessions {
				ground = s.bg(colActive)
			}
		}
		rows = append(rows, row{text: mark + " " + title, bg: ground, pad: 1}, row{text: "  " + about, bg: ground, pad: 1})
	}
	if len(list) == 0 {
		rows = append(rows, row{text: s.Dim("no session matches"), pad: 1})
	}
	body := rect{r.x, r.y + 2, r.w, r.h - 4}
	if r.h < 10 {
		body = rect{r.x, r.y + 1, r.w, r.h - 1}
	} else {
		c.put(r.x, r.y+r.h-1, r.w, s.Dim("n new  ⏎ open  x delete"))
	}
	if body.h <= 0 {
		return
	}
	first := from
	if from == 1 {
		first = 0 // with the name of its day
	}
	p.top = keepVisible(p.top, first, from+2, body.h, len(rows))
	c.rows(body, rows, p.top)
	if len(list) > 0 && a.focus == paneSessions {
		for i := range 2 {
			if y := from + i - p.top; y >= 0 && y < body.h {
				c.put(body.x, body.y+y, 1, s.Blue("▌"))
			}
		}
	}
}

type workspaceTab int

const (
	tabChanges workspaceTab = iota
	tabTimeline
	tabContext
	tabActivity
)

var workspaceTabs = []string{"Changes", "Timeline", "Context", "Activity"}

// workspacePane is the pane about the session's folders and requests. Each tab has its own place in its list.
type workspacePane struct {
	tab    workspaceTab
	cursor [4]int
	top    [4]int
}

func (a *TuiApp) drawWorkspace(c *canvas, r rect) {
	if r.h <= 0 {
		return
	}
	s := a.style
	x := r.x
	for i, name := range workspaceTabs {
		label := " " + name + " "
		if i == int(a.workspace.tab) {
			label = s.on(colActive, s.Bold(label))
			if !s.enabled {
				label = "[" + name + "]"
			}
		} else {
			label = s.Dim(label)
		}
		x += c.put(x, r.y, r.x+r.w-x, label)
	}
	if left := r.x + r.w - x; left >= 4 {
		c.put(r.x+r.w-3, r.y, 3, s.Dim("1–4"))
	}
	body := rect{r.x, r.y + 2, r.w, r.h - 2}
	if r.h >= 14 {
		meter := a.contextMeter(r.w)
		body.h -= len(meter) + 1
		c.rows(rect{r.x, r.y + r.h - len(meter), r.w, len(meter)}, meter, 0)
	}
	if body.h <= 0 {
		return
	}
	switch a.workspace.tab {
	case tabChanges:
		a.drawChanges(c, body)
	case tabTimeline:
		a.drawList(c, body, a.timelineRows(), 2)
	case tabContext:
		a.drawList(c, body, a.contextRows(r.w), 1)
	case tabActivity:
		a.drawList(c, body, a.activityRows(), 1)
	}
}

func (a *TuiApp) contextMeter(w int) []row {
	s := a.style
	size, window := a.contextSize()
	head := row{text: s.Dim("Context"), right: FormatTokens(size)}
	if window > 0 {
		head.right = fmt.Sprintf("%s / %s", FormatTokens(size), FormatTokens(window)) + s.Dim(fmt.Sprintf(" · %d%%", contextPercent(size, window)))
	}
	out := []row{head}
	if window > 0 {
		out = append(out, row{text: s.bar(w, size, window)})
	}
	return append(out, row{text: a.tokensLabel()})
}

func (s Style) bar(w, part, whole int) string {
	full := 0
	if whole > 0 {
		full = min(w, (part*w+whole-1)/whole)
	}
	return s.Blue(strings.Repeat("█", full)) + s.fg(colBarEmpty, strings.Repeat("░", w-full))
}

// drawList draws rows, each perEntry of which are one that can be chosen.
func (a *TuiApp) drawList(c *canvas, r rect, rows []row, perEntry int) {
	tab := a.workspace.tab
	n := (len(rows) + perEntry - 1) / perEntry
	at := max(0, min(a.workspace.cursor[tab], n-1))
	a.workspace.cursor[tab] = at
	if a.focus == paneWorkspace {
		for i := at * perEntry; i < min(len(rows), (at+1)*perEntry); i++ {
			rows[i].bg = a.style.bg(colActive)
		}
	}
	a.workspace.top[tab] = keepVisible(a.workspace.top[tab], at*perEntry, (at+1)*perEntry, r.h, len(rows))
	c.rows(r, rows, a.workspace.top[tab])
}

func statusLetter(status server.ChangeStatus, style Style) string {
	switch status {
	case server.StatusAdded, server.StatusUntracked:
		return style.Green("A")
	case server.StatusDeleted:
		return style.Red("D")
	case server.StatusRenamed:
		return style.Blue("R")
	case server.StatusConflicted:
		return style.Red("!")
	}
	return style.AttentionText("M")
}

func (a *TuiApp) drawChanges(c *canvas, r rect) {
	s := a.style
	files := a.changedFiles()
	if len(files) == 0 {
		text := "Nothing has changed"
		switch {
		case !a.changes.loaded:
			text = "Asking git…"
		case a.changes.note != "":
			text = SanitizeInlineText(a.changes.note)
		case a.changes.branch != "":
			text += " on " + SanitizeInlineText(a.changes.branch)
		}
		c.put(r.x, r.y, r.w, s.Dim(text))
		return
	}
	added, removed := countChanges(files)
	about := fmt.Sprintf("%s · +%d −%d", plural(len(files), "file", "files"), added, removed)
	if a.changes.branch != "" {
		about = SanitizeInlineText(a.changes.branch) + " · " + about
	}
	c.put(r.x, r.y, r.w, s.Dim(about))

	at := max(0, min(a.workspace.cursor[tabChanges], len(files)-1))
	a.workspace.cursor[tabChanges] = at
	rows := make([]row, len(files))
	for i, f := range files {
		one := row{text: statusLetter(f.status, s) + " " + SanitizeInlineText(f.path)}
		if f.diff != nil {
			one.right = f.diff.counts(s)
		}
		if f.request != "" {
			one.right = strings.TrimSpace(s.AttentionText("pending") + " " + one.right)
		}
		if i == at {
			one.bg = s.bg(colSunken)
			if a.focus == paneWorkspace {
				one.bg = s.bg(colActive)
			}
		}
		rows[i] = one
	}
	listed := min(len(rows), max(3, (r.h-2)/2), r.h-1)
	a.workspace.top[tabChanges] = keepVisible(a.workspace.top[tabChanges], at, at+1, listed, len(rows))
	c.rows(rect{r.x, r.y + 1, r.w, listed}, rows, a.workspace.top[tabChanges])

	preview := rect{r.x, r.y + listed + 3, r.w, r.h - listed - 3}
	if preview.h < 3 {
		return
	}
	c.row(r.x, preview.y-1, r.w, row{text: s.Dim("Preview · " + SanitizeInlineText(files[at].path))})
	if files[at].diff == nil {
		c.put(r.x, preview.y, r.w, s.Dim(a.noDiffText()))
		return
	}
	lines := a.preview.of(files[at].diff, r.w, diffNarrow, s)
	for i := range min(preview.h, len(lines)) {
		c.diffRow(preview.x, preview.y+i, preview.w, lines[i], -1, s)
	}
}

// noDiffText stands where the diff of a file would be.
func (a *TuiApp) noDiffText() string {
	if !a.changes.loaded {
		return "Asking git…"
	}
	return "There is no diff to show for this one"
}

// timelineRows lists the checkpoints, the newest first, two rows each.
func (a *TuiApp) timelineRows() []row {
	s, now := a.style, time.Now()
	if len(a.timeline) == 0 {
		return []row{{text: s.Dim("No checkpoints yet")}, {}}
	}
	var out []row
	for _, cp := range slices.Backward(a.timeline) {
		mark := s.Dim("○")
		if cp.Active {
			mark = s.Blue("●")
		}
		about := cp.ID
		if cp.HasSnapshot {
			about += " · files"
			if cp.SnapshotPartial {
				about += " (partly)"
			}
		}
		out = append(out,
			row{text: mark + " " + SanitizeInlineText(cp.Role) + s.Dim(" · ") + SanitizeInlineText(cp.Preview), right: s.Dim(formatAgo(time.UnixMilli(cp.At), now))},
			row{text: "  " + s.Dim(SanitizeInlineText(about))})
	}
	return out
}

func (a *TuiApp) chosenCheckpoint() *types.CheckpointInfo {
	i := len(a.timeline) - 1 - a.workspace.cursor[tabTimeline]
	if i < 0 || i >= len(a.timeline) {
		return nil
	}
	return &a.timeline[i]
}

var contextPartNames = map[core.ContextPartKey]string{
	core.ContextPartSystem:       "System prompt",
	core.ContextPartToolPrompts:  "Tool guidance",
	core.ContextPartSkills:       "Skills",
	core.ContextPartInstructions: "Instructions",
	core.ContextPartTools:        "Tool definitions",
	core.ContextPartUser:         "Your messages",
	core.ContextPartAssistant:    "Answers",
	core.ContextPartToolCalls:    "Tool calls",
	core.ContextPartToolResults:  "Tool results",
	core.ContextPartCleared:      "Cleared results",
	core.ContextPartSummary:      "Summaries",
}

func (a *TuiApp) contextRows(w int) []row {
	s := a.style
	var out []row
	for _, part := range a.breakdown.Parts {
		name := contextPartNames[part.Key]
		if name == "" {
			name = string(part.Key)
		}
		size := fmt.Sprintf("%6s", FormatTokens(part.Tokens))
		const nameWidth = 17
		bar := max(4, w-nameWidth-8)
		out = append(out, row{text: fmt.Sprintf("%-*s", nameWidth, name) + s.bar(bar, part.Tokens, a.breakdown.Estimated), right: s.Dim(size)})
	}
	if len(out) == 0 {
		return []row{{text: s.Dim("Nothing yet")}}
	}
	out = append(out, row{}, row{text: s.Dim("Estimated, for the next request")})
	if a.breakdown.Trigger > 0 {
		out = append(out, row{text: s.Dim("Compacts by itself at " + FormatTokens(a.breakdown.Trigger))})
	}
	for _, f := range a.state.Instructions {
		out = append(out, row{text: s.Green("✓") + " " + SanitizeInlineText(f.Path), right: s.Dim(fmt.Sprintf("%dB", f.Bytes))})
	}
	for _, sk := range a.state.Skills {
		out = append(out, row{text: s.Dim("skill ") + SanitizeInlineText(sk.Name)})
	}
	return out
}

func (a *TuiApp) activityRows() []row {
	s := a.style
	var out []row
	if t := a.state.Totals; t != nil {
		text := fmt.Sprintf("%s · %s", plural(t.Requests, "request", "requests"), formatElapsed(time.Duration(t.DurationMs)*time.Millisecond))
		if t.Failed > 0 {
			text += fmt.Sprintf(" · %d failed", t.Failed)
		}
		out = append(out, row{text: s.Dim(text)})
	}
	for _, r := range slices.Backward(a.state.Requests) {
		mark := s.Green("✓")
		switch r.Outcome {
		case "":
			mark = a.frameInfo().runMark()
		case core.RequestOutcomeError:
			mark = s.Red("×")
		case core.RequestOutcomeAborted:
			mark = s.Dim("■")
		}
		name := "step " + strconv.Itoa(r.Step+1)
		if r.Purpose == core.RequestPurposeSummary {
			name = "summary"
		}
		text := mark + " " + time.UnixMilli(r.At).Format("15:04:05") + "  " + name
		right := "running"
		if r.Outcome != "" {
			cached := 0
			if r.Usage.CacheReadTokens != nil {
				cached = *r.Usage.CacheReadTokens
			}
			right = fmt.Sprintf("↑%s ↓%s %.1fs", FormatTokens(r.Usage.InputTokens+cached), FormatTokens(r.Usage.OutputTokens), float64(r.DurationMs)/1000)
		}
		out = append(out, row{text: text, right: s.Dim(right)})
	}
	if len(out) == 0 {
		return []row{{text: s.Dim("No requests yet")}}
	}
	return out
}
