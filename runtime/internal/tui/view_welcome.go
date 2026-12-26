package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/server"
)

const (
	welcomeWidth   = 97
	welcomeNotices = 4 // more lines than this and the notices are read as a conversation
	welcomeResume  = 5
)

// welcoming says whether the screen shows the welcome page: nothing has been said yet, and no pane was asked for.
func (a *TuiApp) welcoming() bool {
	if a.browse || a.isRunning() || len(a.state.Pending) > 0 || a.terminal.Rows() < 16 || a.terminal.Columns() < 40 {
		return false
	}
	lines := 0
	for _, item := range a.state.Items {
		if item.Kind != ItemNotice {
			return false
		}
		lines += 1 + strings.Count(item.Text, "\n")
	}
	return lines <= welcomeNotices
}

// starters are the first messages the keys 1 to 4 fill in.
func (a *TuiApp) starters() []string {
	if len(a.state.Roots) == 0 {
		return []string{
			"Explain how ",
			"Compare the ways to ",
			"Draft a plan for ",
			"Review this text: ",
		}
	}
	out := []string{
		"Explain how this project is organized",
		"Review the uncommitted changes",
		"Run the tests and fix what fails",
		"Write tests for what has none",
	}
	if len(a.state.Instructions) == 0 {
		out[3] = "Write an AGENTS.md for this project"
	}
	return out
}

// resumable lists the sessions the welcome page offers: the latest ones besides this one.
func (a *TuiApp) resumable() []server.SessionSummary {
	var out []server.SessionSummary
	for _, s := range a.sessions.list {
		if s.ID != a.active.ID && s.MessageCount > 0 && len(out) < welcomeResume {
			out = append(out, s)
		}
	}
	return out
}

func (a *TuiApp) modeLabel() string {
	switch {
	case slices.Contains(a.opts.AutoApprove, core.RiskExec):
		return "runs everything without asking"
	case slices.Contains(a.opts.AutoApprove, core.RiskWrite):
		return "asks before commands"
	}
	return "asks before writes and commands"
}

func (a *TuiApp) environmentRows() []row {
	s := a.style
	check := func(ok bool, name, text string) row {
		mark := s.Green("✓")
		if !ok {
			mark = s.Dim("○")
		}
		return row{text: mark + " " + s.Dim(name+strings.Repeat(" ", max(1, 11-len(name)))) + text}
	}
	alert := FormatVaultAttention(a.secrets, a.state.Provider)
	model := SanitizeInlineText(FormatProviderModel(a.state.Provider, a.state.Model))
	out := []row{check(alert == "", "model", model), check(true, "mode", a.modeLabel())}
	if len(a.state.Roots) == 0 {
		return append(out, check(false, "folder", "none · /workspace coding <dir>"))
	}
	place := workspaceLabel(a.state.WorkspaceMode, a.state.Roots)
	if where := a.changesLabel(); where != "" {
		place += s.Dim(" · " + where)
	}
	out = append(out, check(true, "folder", place))
	if len(a.state.Instructions) > 0 {
		names := make([]string, len(a.state.Instructions))
		for i, f := range a.state.Instructions {
			names[i] = SanitizeInlineText(f.Path)
		}
		out = append(out, check(true, "AGENTS.md", strings.Join(names, ", ")))
	} else {
		out = append(out, check(false, "AGENTS.md", "not found · 4 to write one"))
	}
	if n := len(a.state.Skills); n > 0 {
		out = append(out, check(true, "skills", strconv.Itoa(n)))
	}
	return out
}

func (a *TuiApp) drawWelcome(c *canvas, r rect) {
	s := a.style
	width := min(welcomeWidth, r.w-4)
	x := r.x + (r.w-width)/2

	var notices []row
	for _, item := range a.state.Items {
		notices = append(notices, itemRows(item, width, a.frameInfo())...)
	}
	environment := a.environmentRows()
	starters := a.starters()
	resume := a.resumable()
	beside := width >= 76 && len(resume) > 0
	listRows := len(starters) + 1
	if beside {
		listRows = max(listRows, len(resume))
	}

	// What there is no room for goes, the least useful first.
	head, env, below := 3, len(environment)+2, 0
	start := listRows + 2
	if !beside && len(resume) > 0 {
		below = len(resume) + 2
	}
	total := func() int {
		n := head + env + start + below + len(notices)
		if len(notices) > 0 {
			n++
		}
		return n
	}
	if total() > r.h {
		below = 0
	}
	if total() > r.h {
		head = 0
	}
	if total() > r.h {
		env = 0
	}
	y := r.y + max(0, (r.h-total())/2)
	if head > 0 {
		for i, line := range []string{s.Blue(logo) + " " + s.Bold("albiagent"), s.Dim("Ask for a change, a review, or an explanation.")} {
			c.put(x+max(0, (width-VisibleWidth(line))/2), y+i, width, line)
		}
		y += head
	}
	box := func(b rect, edge rgb, title string, rows []row) {
		if b.y+b.h > r.y+r.h {
			b.h = r.y + r.h - b.y
		}
		if b.h < 3 {
			return
		}
		c.box(b, s, edge, title)
		c.rows(b.inset(2, 1), rows, 0)
	}
	if env > 0 {
		box(rect{x, y, width, env}, colBorder, s.Bold("Environment"), environment)
		y += env
	}
	startRows := make([]row, 0, len(starters)+1)
	for i, text := range starters {
		startRows = append(startRows, row{text: s.Blue(strconv.Itoa(i+1)) + "  " + strings.TrimSpace(text)})
	}
	startRows = append(startRows, row{text: s.Dim("edit before sending")})

	chosen := -1
	if a.focus == paneSessions {
		chosen = a.sessions.chosen(resume, "")
	}
	now := time.Now()
	var resumeRows []row
	for i, one := range resume {
		mark, _ := a.sessionMark(one, a.frameInfo())
		line := row{text: mark + " " + SanitizeInlineText(one.Title), right: s.Dim(formatAgo(time.UnixMilli(one.UpdatedAt), now))}
		if i == chosen {
			line.bg = s.bg(colActive)
			line.text = s.Bold(line.text)
			if !s.enabled {
				line.text = "› " + line.text
			}
		}
		resumeRows = append(resumeRows, line)
	}
	startBox := rect{x, y, width, start}
	resumeTitle := s.Bold("Resume") + " " + s.Dim("Tab")
	if beside {
		half := (width - 1) / 2
		startBox.w = half
		box(rect{x + half + 1, y, width - half - 1, start}, a.edge(paneSessions), resumeTitle, resumeRows)
	}
	box(startBox, colBorder, s.Bold("Start"), startRows)
	y += start
	if below > 0 {
		box(rect{x, y, width, below}, a.edge(paneSessions), resumeTitle, resumeRows)
		y += below
	}
	if len(notices) > 0 {
		c.rows(rect{x, y + 1, width, max(0, r.y+r.h-y-1)}, notices, 0)
	}
}
