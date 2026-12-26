package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	wideColumns    = 140 // from here on all three panes are next to each other
	mediumColumns  = 110 // from here on the conversation has one pane next to it
	sessionsWidth  = 31
	workspaceWidth = 46
	narrowSide     = 42 // the side pane between the two
	logo           = "✦"
)

// areas is where the parts of the session view are on the screen. A part that is not shown has no width.
type areas struct {
	header, chips, sessions, conversation, workspace, status, queues, composer, footer rect

	welcome rect // instead of the panes

	framed bool // the panes have borders
}

// arrange divides a screen of w by h cells. The message box gets its rows first: what is left decides what else is shown.
func (a *TuiApp) arrange(w, h int) areas {
	var out areas
	framed := w >= mediumColumns
	left := h
	take := func(n int) int {
		n = max(0, min(n, left))
		left -= n
		return n
	}
	lines := max(1, min(a.composerRows(w), h-12))
	composer := take(lines + 2)
	if h < 6 {
		left = h
		composer = take(1)
	}
	var header, chips, footer, status int
	if h >= 10 {
		header, footer = take(1), take(1)
	}
	if h >= 8 {
		status = take(1)
	}
	if !framed && h >= 16 {
		chips = take(1)
	}
	queues := take(min(len(a.state.Queues.Steer)+len(a.state.Queues.Insert)+len(a.state.Queues.FollowUp), max(0, left-8)))

	y := 0
	row := func(rows int) rect {
		r := rect{0, y, w, rows}
		y += rows
		return r
	}
	out.header, out.chips = row(header), row(chips)
	main := row(left)
	out.status, out.queues, out.composer, out.footer = row(status), row(queues), row(composer), row(footer)

	out.framed = framed && main.h >= 6
	if a.welcoming() {
		out.welcome = main
		return out
	}
	side := func(width int, right bool) rect {
		r := rect{main.x, main.y, width, main.h}
		if right {
			r.x = main.x + main.w - width
		} else {
			main.x += width + 1
		}
		main.w -= width + 1
		return r
	}
	switch {
	case w >= wideColumns:
		out.sessions, out.workspace = side(sessionsWidth, false), side(workspaceWidth, true)
	case w >= mediumColumns && a.focus == paneSessions:
		out.sessions = side(narrowSide, true)
	case w >= mediumColumns:
		out.workspace = side(narrowSide, true)
	case a.focus == paneSessions:
		out.sessions, main = main, rect{}
	case a.focus == paneWorkspace:
		out.workspace, main = main, rect{}
	}
	out.conversation = main
	return out
}

// edge is the color of a pane's border.
func (a *TuiApp) edge(pane paneID) rgb {
	if a.focus == pane {
		return colWorking
	}
	return colBorder
}

// frame draws the border of a pane, if it has one, and returns the room inside.
func (a *TuiApp) frame(c *canvas, r rect, pane paneID, title, key string) rect {
	name := a.style.Bold(title)
	if a.focus == pane {
		name = a.style.Bold(a.style.Blue(title))
	}
	if key != "" {
		name += " " + a.style.Dim(key)
	}
	if a.areas.framed {
		c.box(r, a.style, a.edge(pane), name)
		return r.inset(2, 1)
	}
	if pane == paneConversation {
		return r.inset(min(2, r.w/8), 0)
	}
	c.put(r.x+2, r.y, r.w-4, name)
	in := r.inset(2, 0)
	return rect{in.x, in.y + 1, in.w, max(0, in.h-1)}
}

func (a *TuiApp) drawSession(c *canvas) {
	a.areas = a.arrange(c.w, c.h)
	ar := a.areas
	about, right := a.changesLabel(), SanitizeInlineText(FormatProviderModel(a.state.Provider, a.state.Model))+"  "+a.tokensLabel()
	if c.w < mediumColumns {
		about, right = "", a.style.Dim(about)
	}
	a.drawHeader(c, ar.header, a.title(), about, right)
	if ar.chips.h > 0 {
		a.drawChips(c, ar.chips)
	}
	if ar.welcome.w > 0 {
		a.drawWelcome(c, ar.welcome)
	}
	if ar.sessions.w > 0 {
		a.drawSessions(c, a.frame(c, ar.sessions, paneSessions, "Sessions", "^K"))
	}
	if ar.workspace.w > 0 {
		a.drawWorkspace(c, a.frame(c, ar.workspace, paneWorkspace, "Workspace", "^W"))
	}
	if ar.conversation.w > 0 {
		a.drawConversation(c, a.frame(c, ar.conversation, paneConversation, "Conversation", ""))
	}
	a.drawStatus(c, ar.status)
	c.rows(ar.queues, textRows(FormatQueuesStrip(a.state.Queues, a.style), row{pad: 2}), 0)
	a.drawComposer(c, ar.composer)
	keys := a.footerKeys()
	if ar.chips.h > 0 {
		keys = slices.DeleteFunc(keys, func(k keyHint) bool { return k.key == "^K" }) // it is at the top
	}
	a.drawFooter(c, ar.footer, keys, a.placeLabel(ar.footer.w))
	if a.completion != nil {
		menu := formatCompletionMenu(a.completion.items, a.completion.selectedIndex, a.style)
		width := min(c.w-2, 90)
		top := max(0, ar.composer.y-len(menu))
		c.rows(rect{1, top, width, min(len(menu), ar.composer.y)}, menu, 0)
	}
}

func (a *TuiApp) drawHeader(c *canvas, r rect, title, about, right string) {
	if r.h == 0 {
		return
	}
	s := a.style
	text := s.Blue(logo) + " " + s.Bold("albiagent") + s.Dim(" › ") + title
	if about != "" {
		text += "  " + s.Dim(about)
	}
	c.row(r.x, r.y, r.w, row{text: text, right: right, bg: s.bg(colSurface), pad: 1})
}

func (a *TuiApp) changesLabel() string {
	var parts []string
	if a.changes.branch != "" {
		parts = append(parts, SanitizeInlineText(a.changes.branch))
	}
	if n := len(a.changedFiles()); n > 0 {
		parts = append(parts, plural(n, "file", "files")+" changed")
	}
	return strings.Join(parts, " · ")
}

func (a *TuiApp) tokensLabel() string {
	return a.style.Dim("↑ " + FormatTokens(a.state.Usage.Input+a.state.Usage.CacheRead) + " ↓ " + FormatTokens(a.state.Usage.Output))
}

// drawChips is what the side panes would show, on a screen that has no room for them.
func (a *TuiApp) drawChips(c *canvas, r rect) {
	s := a.style
	sessions := s.key("^K", "sessions")
	waiting := 0
	for _, other := range a.sessions.list {
		if other.Pending > 0 && other.ID != a.active.ID {
			waiting++
		}
	}
	if waiting > 0 {
		sessions += " " + s.Attention("◉ "+strconv.Itoa(waiting))
	}
	workspace := s.key("^W", "workspace")
	if added, removed := countChanges(a.changedFiles()); added+removed > 0 {
		workspace += " " + countsLabel(added, removed, s)
	}
	size, window := a.contextSize()
	usage := "ctx " + FormatTokens(size)
	if window > 0 {
		usage = fmt.Sprintf("ctx %d%%", contextPercent(size, window))
	}
	c.row(r.x, r.y, r.w, row{text: sessions + "  " + workspace, right: s.Dim(usage+" · ") + a.tokensLabel(), pad: 1})
}

// contextSize is how much the next request holds, and how much the model takes (0 when that is not known).
func (a *TuiApp) contextSize() (size, window int) {
	window = a.breakdown.Window
	if w := ActiveModelContextWindow(&a.secrets, a.state.Provider, a.state.Model); w > 0 {
		window = w
	}
	size = a.state.Context
	if size == 0 {
		size = a.breakdown.Estimated
	}
	return size, window
}

func (a *TuiApp) frameInfo() frameInfo {
	f := frameInfo{style: a.style, now: time.Now(), waiting: map[string]bool{}}
	f.bright = f.now.UnixMilli()/tickEvery.Milliseconds()%2 == 0
	for _, p := range a.state.Pending {
		f.waiting[p.ID] = true
	}
	return f
}

func (a *TuiApp) drawConversation(c *canvas, r rect) {
	if r.h <= 0 || r.w <= 0 {
		return
	}
	f := a.frameInfo()
	if len(a.state.Pending) > 0 {
		r.h = a.drawCard(c, r, f)
	}

	blocks := conversationBlocks(a.state.Items, r.w, f)
	total := 0
	for _, b := range blocks {
		total += b.len()
	}
	view := &a.conversation
	if view.total > 0 && view.width != r.w {
		view.top = view.top * total / view.total // the same part of it, about
	}
	view.total, view.width, view.height = total, r.w, r.h
	last := max(0, total-r.h)
	if a.follow || view.top >= last {
		view.top, a.follow = last, true
	}
	view.top = max(0, view.top)

	at, above := 0, 0
	for _, b := range blocks {
		n := b.len()
		if b.item != nil && at < view.top && (b.item.Kind == ItemUser || b.item.Kind == ItemAssistant) {
			above++
		}
		for i := max(0, view.top-at); i < n && at+i < view.top+r.h; i++ {
			line := b.at(i)
			if a.search.on && at+i == a.search.row {
				line.bg = a.style.bg(colActive)
			}
			c.row(r.x, r.y+at+i-view.top, r.w, line)
		}
		at += n
	}
	marker := func(y int, text string) {
		c.fill(rect{r.x, y, r.w, 1}, "")
		c.put(r.x+max(0, (r.w-VisibleWidth(text))/2), y, r.w, a.style.Dim(text))
	}
	if view.top > 0 && r.h > 4 {
		text, key := "↑ earlier", "PgUp"
		if above > 0 {
			text = "↑ " + plural(above, "earlier message", "earlier messages")
		}
		if a.focus == paneConversation {
			key = "k"
		}
		marker(r.y, text+" · "+key+" to scroll")
	}
	if !a.follow && r.h > 4 {
		marker(r.y+r.h-1, "↓ newer · G for the latest")
	}
}

// drawCard draws the request that waits for an answer at the bottom of r and returns how many rows are left above it. It
// does not scroll, so what the keys answer is always there to read.
func (a *TuiApp) drawCard(c *canvas, r rect, f frameInfo) int {
	req := &a.state.Pending[0]
	mode := answerByCtrl
	if a.focus == paneConversation {
		mode = answerByLetter
	}
	border := 1
	if r.h < 5 {
		border = 0
	}
	most := r.h - 2*border
	if r.h > 12 {
		most -= 3 // some of what led to it stays in sight
	}
	inside := r.w - 2*border*2
	rows, _ := approvalCard(req, len(a.state.Pending), mode, inside, f, most)
	height := min(r.h, len(rows)+2*border)
	card := rect{r.x, r.y + r.h - height, r.w, height}
	c.fill(card, a.style.bg(colAttentionSoft))
	if border > 0 {
		c.box(card, a.style, colAttentionEdge, "")
	}
	if len(rows) > card.h-2*border {
		// Too few rows even for the title and the keys: the keys matter less, ^Y and ^N still work.
		rows = rows[:max(0, card.h-2*border)]
	}
	c.rows(card.inset(2*border, border), rows, 0)
	left := r.h - height
	if left > 1 {
		left--
	}
	return left
}

func (a *TuiApp) drawStatus(c *canvas, r rect) {
	if r.h == 0 {
		return
	}
	s, f := a.style, a.frameInfo()
	line := row{pad: 2, right: a.tasksLabel()}
	switch {
	case a.search.typing:
		field := s.field(a.search.query)
		line.text, line.caret = field.text, field.caret
		line.right = s.Dim("⏎ search · esc cancel")
	case a.hintMessage != "":
		line.text = s.AttentionText(a.hintMessage)
	case len(a.state.Pending) > 0:
		line.text = f.waitMark() + " " + s.AttentionText("needs you") + s.Dim(" · ") + requestTitle(&a.state.Pending[0], s)
		if a.replyTo != "" {
			line.text += s.Dim(" · your reply denies it · esc to go back")
		} else if a.focus != paneConversation {
			line.text += s.Dim(" · Tab to answer")
		}
	case a.isRunning():
		line.text = f.runMark() + " running"
		if call := a.runningCall(); call != nil {
			line.text += s.Dim(" · " + toolVerb(call.Name) + " " + call.summary())
		}
		if !a.turnStarted.IsZero() {
			line.text += s.Dim(" · " + formatElapsed(f.now.Sub(a.turnStarted)))
		}
	case a.search.on:
		line.text = s.Dim(fmt.Sprintf("“%s” · %s · n next · N previous · esc", a.search.query, a.search.found))
	default:
		if alert := FormatVaultAttention(a.secrets, a.state.Provider); alert != "" {
			line.text = s.AttentionText("! " + SanitizeInlineText(alert))
		} else if a.state.CanRetry {
			line.text = s.Red("×") + s.Dim(" the last turn did not finish · /retry runs it again")
		} else {
			line.text = s.Dim("○ ready")
		}
	}
	c.row(r.x, r.y, r.w, line)
}

func (a *TuiApp) runningCall() *ToolCall {
	for _, item := range slices.Backward(a.state.Items) {
		if item.Kind != ItemTools {
			continue
		}
		for _, call := range slices.Backward(item.Calls) {
			if call.Result == nil {
				return call
			}
		}
		return nil
	}
	return nil
}

// tasksLabel lists the background tasks: how many are done, and those that run or failed.
func (a *TuiApp) tasksLabel() string {
	s := a.style
	done := 0
	var parts []string
	for _, t := range a.state.Tasks {
		label := TruncateWidth(SanitizeInlineText(t.Label), 28)
		switch t.Status {
		case types.TaskStatusCompleted:
			done++
		case types.TaskStatusRunning:
			parts = append(parts, s.Blue("●")+" "+label)
		case types.TaskStatusFailed:
			parts = append(parts, s.Red("×")+" "+label)
		}
	}
	if done > 0 {
		parts = append([]string{s.Green("✓") + " " + strconv.Itoa(done)}, parts...)
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) > 3 {
		parts = append(parts[:3:3], s.Dim(fmt.Sprintf("+%d", len(parts)-3)))
	}
	return s.Dim("tasks ") + strings.Join(parts, " ")
}

// composerRight is what the message box has at its right end.
func (a *TuiApp) composerRight(w int) string {
	s := a.style
	running := a.isRunning()
	send := "⏎ send"
	switch {
	case a.replyTo != "":
		send = "⏎ deny and reply"
	case running:
		send = "⏎ steer"
	}
	stop := ""
	if running {
		stop = " " + s.button("^C", "■ Stop", colStop, s.Red)
	}
	if w < mediumColumns {
		if running {
			return s.Dim(send) + stop
		}
		return s.Dim(send)
	}
	model := TruncateWidth(SanitizeInlineText(a.state.Model), 28)
	if model == "" {
		model = "model"
	}
	return s.Dim(model+" ^P  "+send) + stop
}

// composerWidth is the width of the message box's text with its prompt, on a screen of w columns.
func (a *TuiApp) composerWidth(w int) int {
	return max(4, w-4-VisibleWidth(a.composerRight(w))-1)
}

func (a *TuiApp) layoutComposer(w, rows int) ComposerLayout {
	placeholder := "Ask for a change, a review, or an explanation…"
	switch {
	case a.replyTo != "":
		placeholder = "Say what to do instead…"
	case a.isRunning():
		placeholder = "Steer the running turn… (Alt+Enter: afterwards)"
	}
	return a.composer.Layout(a.composerWidth(w), a.style.Bold(a.style.Blue(promptFirst)), promptCont,
		VisibleWidth(promptFirst), rows, a.style.Dim(placeholder))
}

func (a *TuiApp) composerRows(w int) int {
	return len(a.layoutComposer(w, maxComposerRows).Lines)
}

func (a *TuiApp) drawComposer(c *canvas, r rect) {
	if r.h == 0 {
		return
	}
	c.fill(r, a.style.bg(colComposer))
	in := r
	if r.h >= 3 {
		c.box(r, a.style, a.edge(paneComposer), "")
		in = r.inset(2, 1)
	}
	laid := a.layoutComposer(c.w, in.h)
	for i, line := range laid.Lines {
		if i >= in.h {
			break
		}
		one := row{text: line}
		if i == len(laid.Lines)-1 && r.h >= 3 {
			one.right = a.composerRight(c.w)
		}
		if a.focus == paneComposer && a.overlay == nil && i == laid.Cursor.Row {
			one.caret = laid.Cursor.Col + 1
		}
		c.row(in.x, in.y+i, in.w, one)
	}
}

type keyHint struct{ key, what string }

func (a *TuiApp) footerKeys() []keyHint {
	if a.welcoming() {
		if a.focus == paneSessions {
			return []keyHint{{"j k", "choose"}, {"⏎", "resume"}, {"Tab", "back"}, {"^K", "all sessions"}, {"?", "help"}}
		}
		keys := []keyHint{{"⏎", "send"}, {"1–4", "starter"}}
		if len(a.resumable()) > 0 {
			keys = append(keys, keyHint{"Tab", "resume"})
		}
		return append(keys, keyHint{"^K", "sessions"}, keyHint{"^P", "model"}, keyHint{"^C", "quit"}, keyHint{"?", "help"})
	}
	switch a.focus {
	case paneSessions:
		if a.sessions.filtering {
			return []keyHint{{"⏎", "done"}, {"esc", "clear"}}
		}
		return []keyHint{{"j k", "choose"}, {"⏎", "open"}, {"n", "new"}, {"x", "delete"}, {"/", "filter"}, {"Tab", "focus"}, {"esc", "back"}}
	case paneWorkspace:
		hints := []keyHint{{"1–4", "tab"}, {"j k", "choose"}}
		switch a.workspace.tab {
		case tabChanges:
			hints = append(hints, keyHint{"⏎", "review"})
		case tabTimeline:
			hints = append(hints, keyHint{"b", "branch"}, keyHint{"f", "fork"}, keyHint{"r", "roll back"})
		}
		return append(hints, keyHint{"Tab", "focus"}, keyHint{"esc", "back"})
	case paneConversation:
		return []keyHint{{"Tab", "focus"}, {"j k", "scroll"}, {"/", "search"}, {"^K", "sessions"}, {"^P", "model"}, {"^D", "diff"}, {"^T", "timeline"}, {"?", "help"}}
	}
	return []keyHint{{"Tab", "focus"}, {"^K", "sessions"}, {"^P", "model"}, {"^D", "diff"}, {"^T", "timeline"}, {"/", "commands"}, {"?", "help"}}
}

// placeLabel is where the session works: in full if there is room for it, else the first folder's name.
func (a *TuiApp) placeLabel(w int) string {
	roots := a.state.Roots
	if len(roots) == 0 {
		return "no workspace"
	}
	if full := workspaceLabel(a.state.WorkspaceMode, roots); VisibleWidth(full) <= max(w/3, w-110) {
		return full
	}
	name := roots[0].Name
	if len(roots) > 1 {
		name += fmt.Sprintf(" +%d", len(roots)-1)
	}
	return name + " · " + string(a.state.WorkspaceMode)
}

// drawFooter names as many keys as there is room for.
func (a *TuiApp) drawFooter(c *canvas, r rect, keys []keyHint, right string) {
	if r.h == 0 {
		return
	}
	right = SanitizeInlineText(right)
	room := r.w - 2 - VisibleWidth(right) - 2
	text, used := "", 0
	for i, k := range keys {
		hint := a.style.key(k.key, k.what)
		if used+VisibleWidth(hint) > room {
			continue
		}
		// The key that lists all the others stays.
		if help := keys[len(keys)-1]; help.key == "?" && i < len(keys)-1 && used+VisibleWidth(hint)+2+VisibleWidth(a.style.key(help.key, help.what)) > room {
			continue
		}
		text += hint + "  "
		used += VisibleWidth(hint) + 2
	}
	c.row(r.x, r.y, r.w, row{text: text, right: a.style.Dim(right), bg: a.style.bg(colSurface), pad: 1})
}

// conversationView is how the conversation was last drawn.
type conversationView struct {
	top, total, width, height int
}

func (a *TuiApp) conversationPage() int { return max(1, a.conversation.height-2) }

func (a *TuiApp) scrollConversation(by int) {
	v := &a.conversation
	last := max(0, v.total-v.height)
	v.top = max(0, min(v.top+by, last))
	a.follow = v.top == last
}

// searchState is a search in the conversation. row is the row it has come to.
type searchState struct {
	typing, on bool
	query      string
	row        int
	found      string
}

// findNext goes to the next row with the search's words in it, or with step -1 to the one before.
func (a *TuiApp) findNext(step int) {
	want := strings.ToLower(a.search.query)
	var hits []int
	at := 0
	for _, b := range conversationBlocks(a.state.Items, max(1, a.conversation.width), a.frameInfo()) {
		for i := range b.len() {
			if strings.Contains(strings.ToLower(StripSGR(b.at(i).text)), want) {
				hits = append(hits, at+i)
			}
		}
		at += b.len()
	}
	if len(hits) == 0 {
		a.search.row, a.search.found = -1, "not found"
		return
	}
	var i int
	if step > 0 {
		if i = slices.IndexFunc(hits, func(row int) bool { return row > a.search.row }); i < 0 {
			i = 0
		}
	} else {
		i = len(hits) - 1
		for i > 0 && hits[i] >= a.search.row {
			i--
		}
		if hits[i] >= a.search.row {
			i = len(hits) - 1
		}
	}
	a.search.row, a.search.found = hits[i], fmt.Sprintf("%d of %d", i+1, len(hits))
	a.conversation.top, a.follow = max(0, hits[i]-a.conversation.height/2), false
}

func (a *TuiApp) isRunning() bool { return a.state.Status == "running" }

// answer sends the answer to the request that waits, if it is still the one the user has seen.
func (a *TuiApp) answer(id string, response core.ApprovalResponse) {
	if a.waitingRequest(id) != nil {
		a.active.Session.Approve(id, response)
	}
}
