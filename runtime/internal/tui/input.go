package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// paneID names what the keys go to.
type paneID int

const (
	paneComposer paneID = iota
	paneConversation
	paneWorkspace
	paneSessions
)

// is says whether ev is the character text, typed without Ctrl or Alt.
func (ev KeyEvent) is(text string) bool {
	return ev.Name == "char" && ev.Text == text
}

// scroll is how far ev moves in a list or a text whose page has that many rows, 0 if it does not move.
func (ev KeyEvent) scroll(page int) int {
	const all = 1 << 30
	switch {
	case ev.is("j"), ev.Name == "down":
		return 1
	case ev.is("k"), ev.Name == "up":
		return -1
	case ev.Name == "pagedown":
		return page
	case ev.Name == "pageup":
		return -page
	case ev.is("g"), ev.Name == "home":
		return -all
	case ev.is("G"), ev.Name == "end":
		return all
	}
	return 0
}

// answerKey answers req if ev is one of the keys that do.
func (a *TuiApp) answerKey(ev KeyEvent, req *ApprovalRequest) bool {
	var response core.ApprovalResponse
	switch {
	case ev.is("a"), ev.is("A"):
		response.Allow = true
	case (ev.is("s") || ev.is("S")) && req.ScopeKey != "":
		response = core.ApprovalResponse{Allow: true, Remember: "session"}
	case ev.is("d"), ev.is("D"):
	default:
		return false
	}
	a.answer(req.ID, response)
	return true
}

// viewRequest shows all of what req would do: its diff, or else what the model sent.
func (a *TuiApp) viewRequest(req *ApprovalRequest) {
	if req.diff == nil {
		a.openRequest(*req)
		return
	}
	a.openReview(changedFile{path: req.diff.Path, request: req.ID}.key())
}

// waitingRequest is the request that waits for an answer, if it is the one with that ID.
func (a *TuiApp) waitingRequest(id string) *ApprovalRequest {
	if len(a.state.Pending) == 0 || a.state.Pending[0].ID != id {
		return nil
	}
	return &a.state.Pending[0]
}

// startReply lets the user type what to do instead of the request.
func (a *TuiApp) startReply(id string) {
	a.overlay = nil
	a.replyTo, a.replyDraft = id, a.composer.Text()
	a.composer.Clear()
	a.setFocus(paneComposer)
}

// endReply gives the message box back what was in it. What has been typed stays if keep is set.
func (a *TuiApp) endReply(keep bool) {
	typed := a.composer.Text()
	a.composer.SetText(a.replyDraft, len(a.replyDraft))
	a.replyTo, a.replyDraft = "", ""
	if keep && strings.TrimSpace(typed) != "" {
		a.addDraft(typed)
	}
}

// followPending keeps the screen in step with the request that waits for an answer.
func (a *TuiApp) followPending() {
	id := ""
	if len(a.state.Pending) > 0 {
		id = a.state.Pending[0].ID
	}
	if id == a.pendingID {
		return
	}
	a.pendingID = id
	// What was opened to read another request must not be taken for this one.
	if a.overlay != nil && a.overlay.request != "" {
		a.overlay = nil
	}
	if a.review != nil && a.review.request != "" {
		a.closeReview()
	}
	if a.replyTo != "" {
		a.endReply(true)
	}
	if id == "" {
		if a.autoFocus {
			a.setFocus(paneComposer)
		}
		return
	}
	a.loadProposal(a.state.Pending[0])
	if a.focus == paneComposer && a.composer.Text() == "" && a.completion == nil {
		a.setFocus(paneConversation)
		a.autoFocus = true
	}
}

// setFocus is the only place that sets focus: what was half done in the pane that had it ends.
func (a *TuiApp) setFocus(pane paneID) {
	a.focus, a.autoFocus = pane, false
	a.closeCompletion()
	a.sessions.deleting, a.search.typing = "", false
}

// showWorkspace moves to the workspace pane with that tab.
func (a *TuiApp) showWorkspace(tab workspaceTab) {
	a.browse, a.workspace.tab = true, tab
	a.setFocus(paneWorkspace)
	if tab != tabChanges {
		a.loadTimeline()
	}
}

func (a *TuiApp) cycleFocus(back bool) {
	order := []paneID{paneComposer, paneConversation, paneWorkspace, paneSessions}
	if a.welcoming() {
		order = []paneID{paneComposer}
		if len(a.resumable()) > 0 {
			order = append(order, paneSessions)
		}
	}
	at := max(0, slices.Index(order, a.focus))
	if back {
		at += len(order) - 1
	} else {
		at++
	}
	next := order[at%len(order)]
	if next == paneWorkspace {
		a.showWorkspace(a.workspace.tab)
		return
	}
	if a.welcoming() && next == paneSessions {
		a.sessions.cursor = a.resumable()[0].ID
	}
	a.setFocus(next)
}

func (a *TuiApp) handleInput(ev KeyEvent) (needFlush bool) {
	if a.closed {
		return false
	}
	switch ev.Type {
	case KeyEventMouse:
		return a.handleMouse(ev)
	case KeyEventPaste:
		a.exitArmedUntil = time.Time{}
		a.paste(ev.Text)
		return true
	}
	ctrl := ev.Ctrl && !ev.Alt

	if ctrl && ev.Name == "c" {
		return a.interrupt()
	}
	a.exitArmedUntil = time.Time{}

	// Ctrl+Y and Ctrl+N answer whatever has the focus, but only what is on the screen.
	if ctrl && (ev.Name == "y" || ev.Name == "n") && len(a.state.Pending) > 0 {
		if !a.requestInSight() {
			a.overlay, a.browse = nil, true
			if a.review != nil {
				a.closeReview()
			}
			a.setFocus(paneConversation)
			if !a.requestInSight() {
				a.openRequest(a.state.Pending[0]) // the screen is too low for its card
			}
			return true
		}
		a.answer(a.state.Pending[0].ID, core.ApprovalResponse{Allow: ev.Name == "y"})
		return true
	}

	switch {
	case a.overlay != nil:
		a.overlayKey(ev)
		return true
	case a.review != nil:
		a.reviewKey(ev)
		return true
	case a.search.typing:
		a.searchKey(ev)
		return true
	case a.focus == paneSessions && a.sessions.filtering:
		a.filterKey(ev)
		return true
	}

	if a.completion != nil && a.focus == paneComposer && !ev.Ctrl && !ev.Alt && a.completionKey(ev) {
		return true
	}
	if ev.Name == "tab" && !ev.Ctrl && !ev.Alt {
		a.cycleFocus(ev.Shift)
		return true
	}

	editing := a.focus == paneComposer && a.composer.Text() != ""
	if ctrl {
		switch ev.Name {
		case "p":
			a.openModels()
			return true
		case "t":
			a.showWorkspace(tabTimeline)
			return true
		case "x":
			return a.cancelQueued()
		}
		if !editing {
			switch ev.Name {
			case "k":
				a.browse = true
				a.setFocus(paneSessions)
				return true
			case "w":
				a.showWorkspace(a.workspace.tab)
				return true
			case "d":
				a.openReview(fileKey{})
				return true
			}
		}
	}
	if !editing && a.replyTo == "" && ev.is("?") {
		a.openHelp()
		return true
	}
	if ev.Name == "pageup" || ev.Name == "pagedown" {
		if a.focus == paneComposer || a.focus == paneConversation {
			a.scrollConversation(ev.scroll(a.conversationPage()))
			return true
		}
	}

	switch a.focus {
	case paneConversation:
		a.conversationKey(ev)
	case paneWorkspace:
		a.workspaceKey(ev)
	case paneSessions:
		a.sessionsKey(ev)
	default:
		return a.composerKey(ev)
	}
	return true
}

// requestInSight says whether the request that waits can be read where the user is.
func (a *TuiApp) requestInSight() bool {
	switch {
	case a.overlay != nil:
		return a.overlayRequest() != nil
	case a.review != nil:
		return a.reviewedRequest() != nil
	}
	return a.arrange(a.terminal.Columns(), a.terminal.Rows()).conversation.h >= minCardRows
}

// interrupt is Ctrl+C: it stops the turn, else clears the message, else leaves when pressed again.
func (a *TuiApp) interrupt() bool {
	if a.isRunning() {
		a.active.Session.Abort()
		a.exitArmedUntil = time.Time{}
		return true
	}
	now := time.Now()
	if a.composer.Text() != "" {
		a.composer.Clear()
		a.closeCompletion()
		a.exitArmedUntil = now.Add(ctrlCExitWindow)
		a.setHint("Input cleared. Press Ctrl+C again to exit.")
		return true
	}
	if !a.exitArmedUntil.IsZero() && !now.After(a.exitArmedUntil) {
		a.closed = true
		return false
	}
	a.exitArmedUntil = now.Add(ctrlCExitWindow)
	a.setHint("Press Ctrl+C again to exit.")
	return true
}

func (a *TuiApp) cancelQueued() bool {
	q := a.state.Queues
	for _, list := range [][]types.QueuedInput{q.FollowUp, q.Insert, q.Steer} {
		if n := len(list); n > 0 {
			a.active.Session.CancelQueued(list[n-1].ID)
			return true
		}
	}
	return false
}

func (a *TuiApp) paste(text string) {
	line := SanitizeInlineText(strings.TrimSpace(text))
	switch {
	case a.overlay != nil:
		if a.overlay.models != nil {
			a.overlay.models.filter += line
		}
	case a.review != nil:
		if a.review.editing != nil {
			a.review.editing.Insert(text)
		}
	case a.search.typing:
		a.search.query += line
	case a.focus == paneSessions && a.sessions.filtering:
		a.sessions.filter += line
	default:
		a.setFocus(paneComposer)
		a.composer.Insert(text)
		a.refreshCompletion()
	}
}

func (a *TuiApp) handleMouse(ev KeyEvent) bool {
	step := 3
	if ev.Name == "wheelup" {
		step = -3
	}
	wheel := ev.Name != "click"
	switch {
	case a.overlay != nil:
		if wheel && a.overlay.models == nil {
			a.overlay.top = max(0, a.overlay.top+step)
		}
		return wheel
	case a.review != nil:
		if wheel && a.review.editing == nil {
			key := KeyEvent{Type: KeyEventKey, Name: "down"}
			if step < 0 {
				key.Name = "up"
			}
			for range 3 {
				a.reviewKey(key)
			}
		}
		return wheel
	}
	ar := a.areas
	for pane, r := range map[paneID]rect{
		paneComposer: ar.composer, paneConversation: ar.conversation, paneWorkspace: ar.workspace, paneSessions: ar.sessions,
	} {
		if !r.contains(ev.X, ev.Y) {
			continue
		}
		if !wheel {
			if pane == paneWorkspace {
				a.showWorkspace(a.workspace.tab)
			} else {
				a.setFocus(pane)
			}
			return true
		}
		switch pane {
		case paneConversation:
			a.scrollConversation(step)
		case paneWorkspace:
			a.moveInWorkspace(step / 3)
		case paneSessions:
			a.sessions.move(a.sessions.shown(), a.active.ID, step/3)
		default:
			return false
		}
		return true
	}
	return false
}

// editField applies ev to a one-line field that is only typed into at its end.
func editField(text *string, ev KeyEvent) bool {
	switch {
	case ev.Name == "char" && !ev.Ctrl && !ev.Alt:
		*text += SanitizeInlineText(ev.Text)
	case ev.Name == "backspace":
		g := SegmentGraphemes(*text)
		if len(g) > 0 {
			*text = strings.Join(g[:len(g)-1], "")
		}
	case ev.Ctrl && ev.Name == "u":
		*text = ""
	default:
		return false
	}
	return true
}

func (a *TuiApp) searchKey(ev KeyEvent) {
	switch ev.Name {
	case "escape":
		a.search = searchState{}
	case "enter":
		a.search.typing = false
		a.search.on = strings.TrimSpace(a.search.query) != ""
		if a.search.on {
			a.search.row = a.conversation.top + a.conversation.height
			a.findNext(-1)
		}
	default:
		editField(&a.search.query, ev)
	}
}

func (a *TuiApp) filterKey(ev KeyEvent) {
	switch ev.Name {
	case "escape":
		a.sessions.filter, a.sessions.filtering = "", false
	case "enter", "up", "down", "tab":
		a.sessions.filtering = false
	default:
		editField(&a.sessions.filter, ev)
	}
	if list := a.sessions.shown(); len(list) > 0 && a.sessions.filter != "" {
		a.sessions.cursor = list[a.sessions.chosen(list, a.active.ID)].ID
	}
}

func (a *TuiApp) conversationKey(ev KeyEvent) {
	if len(a.state.Pending) > 0 {
		req := &a.state.Pending[0]
		switch {
		case ev.is("v"), ev.is("V"):
			a.viewRequest(req)
			return
		case ev.is("r"), ev.is("R"):
			a.startReply(req.ID)
			return
		case !a.requestInSight():
			a.openRequest(*req)
			return
		case ev.Name == "escape":
			a.answer(req.ID, core.ApprovalResponse{})
			return
		case a.answerKey(ev, req):
			return
		}
	}
	page := a.conversationPage()
	if by := ev.scroll(page); by != 0 {
		a.scrollConversation(by)
		return
	}
	switch {
	case ev.is(" "):
		a.scrollConversation(page)
	case ev.is("/"):
		a.search = searchState{typing: true}
	case ev.is("n") && a.search.on:
		a.findNext(1)
	case ev.is("N") && a.search.on:
		a.findNext(-1)
	case ev.Name == "escape" && a.search.on:
		a.search = searchState{}
	case ev.Name == "escape" && a.isRunning():
		a.active.Session.Abort()
	case ev.Name == "escape", ev.Name == "enter":
		a.setFocus(paneComposer)
	}
}

func (a *TuiApp) moveInWorkspace(by int) {
	at := &a.workspace.cursor[a.workspace.tab]
	*at = max(0, *at+by) // drawing it sets the other limit
}

func (a *TuiApp) workspaceKey(ev KeyEvent) {
	w := &a.workspace
	if by := ev.scroll(10); by != 0 {
		a.moveInWorkspace(by)
		return
	}
	switch {
	case ev.is("1"), ev.is("2"), ev.is("3"), ev.is("4"):
		a.showWorkspace(workspaceTab(ev.Text[0] - '1'))
	case ev.Name == "left":
		a.showWorkspace(max(0, w.tab-1))
	case ev.Name == "right":
		a.showWorkspace(min(tabActivity, w.tab+1))
	case ev.Name == "escape":
		a.leavePane()
	case ev.Name == "enter" && w.tab == tabChanges:
		if files := a.changedFiles(); len(files) > 0 {
			a.openReview(files[min(w.cursor[tabChanges], len(files)-1)].key())
		}
	case w.tab == tabTimeline && (ev.is("b") || ev.is("f") || ev.is("r")):
		// These change the conversation or files, so the command is only filled in: Enter runs it.
		if cp := a.chosenCheckpoint(); cp != nil && a.composer.Text() == "" {
			command := map[string]string{"b": "/branch ", "f": "/fork ", "r": "/rollback "}[ev.Text] + cp.ID
			a.composer.SetText(command, len(command))
			a.setFocus(paneComposer)
		} else if cp != nil {
			a.setHint("There is a message in the box. Send or clear it first.")
		}
	}
}

// leavePane goes back to the message box, and to the welcome page if that is where the user was.
func (a *TuiApp) leavePane() {
	a.browse = false
	a.setFocus(paneComposer)
}

func (a *TuiApp) sessionsKey(ev KeyEvent) {
	p := &a.sessions
	list := p.shown()
	if a.welcoming() {
		list = a.resumable()
	}
	if p.deleting != "" {
		if ev.is("y") || ev.is("Y") {
			a.deleteSession(p.deleting)
		}
		p.deleting = ""
		return
	}
	if by := ev.scroll(10); by != 0 {
		p.move(list, a.active.ID, by)
		return
	}
	switch {
	case ev.Name == "escape":
		a.leavePane()
	case ev.Name == "enter":
		if len(list) > 0 {
			a.openSession(list[p.chosen(list, a.active.ID)].ID)
		}
	case a.welcoming():
	case ev.is("/"):
		p.filtering = true
	case ev.is("n"):
		a.newSession()
	case ev.is("x"):
		if len(list) > 0 {
			p.deleting = list[p.chosen(list, a.active.ID)].ID
		}
	}
}

func (a *TuiApp) openSession(id string) {
	if id == a.active.ID {
		a.leavePane()
		return
	}
	a.background(func(ctx context.Context) func() {
		managed, err := a.opts.Manager.Open(ctx, id, server.OpenOverrides{})
		return func() { a.showSession(managed, err) }
	})
}

func (a *TuiApp) deleteSession(id string) {
	a.deletedHere = id
	a.background(func(ctx context.Context) func() {
		err := a.opts.Manager.Delete(ctx, id)
		return func() {
			if err != nil {
				a.setHint(err.Error())
			}
			a.sessions.cursor = ""
			a.loadSessions()
		}
	})
}

// completionKey is a key while the completion menu is open. It returns false for one that is for the message.
func (a *TuiApp) completionKey(ev KeyEvent) bool {
	menu := a.completion
	n := len(menu.items)
	switch ev.Name {
	case "up", "down":
		by := 1
		if ev.Name == "up" {
			by = n - 1
		}
		menu.selectedIndex = (menu.selectedIndex + by) % n
		menu.touched = true
		return true
	case "tab":
		a.acceptCompletion()
		return true
	case "escape":
		a.closeCompletion()
		return true
	case "enter":
		if !ev.Shift && ((menu.trigger.Kind == TriggerCommand && ParseCommand(a.composer.Text()) == nil) || (menu.trigger.Kind == TriggerMention && menu.touched)) {
			a.acceptCompletion()
			return true
		}
	}
	return false
}

func (a *TuiApp) composerKey(ev KeyEvent) bool {
	if ev.Name == "escape" && !ev.Ctrl && !ev.Alt {
		switch {
		case a.replyTo != "":
			a.endReply(false)
			a.setFocus(paneConversation)
		case a.isRunning():
			a.active.Session.Abort()
		case a.browse && a.composer.Text() == "":
			a.browse = false
		default:
			return false
		}
		return true
	}
	if a.welcoming() && a.composer.Text() == "" && ev.Name == "char" && len(ev.Text) == 1 && ev.Text >= "1" && ev.Text <= "4" {
		text := a.starters()[ev.Text[0]-'1']
		a.composer.SetText(text, len(text))
		return true
	}
	if ev.Name == "enter" && !ev.Ctrl {
		switch {
		case ev.Shift, ev.Alt && (!a.isRunning() || a.replyTo != ""):
			a.composer.Newline()
			a.refreshCompletion()
		case ev.Alt:
			text := strings.TrimSpace(a.composer.Text())
			if text == "" {
				return false
			}
			a.composer.PushHistory(a.composer.Text())
			a.composer.Clear()
			a.closeCompletion()
			if _, err := a.active.Session.FollowUp(text); err != nil {
				AddLocalMessage(a.state, ItemNotice, err.Error())
			}
		case a.replyTo != "":
			a.sendReply()
		default:
			a.submitComposer()
		}
		return true
	}
	if ev.Ctrl && !ev.Alt && ev.Name == "j" {
		a.composer.Newline()
	} else {
		editKey(a.composer, ev, a.composerWidth(a.terminal.Columns()), VisibleWidth(promptFirst))
	}
	a.refreshCompletion()
	return true
}

// sendReply denies the request with what was typed as the reason, which the model reads.
func (a *TuiApp) sendReply() {
	text := strings.TrimSpace(a.composer.Text())
	if text == "" {
		return
	}
	id := a.replyTo
	a.composer.PushHistory(a.composer.Text())
	a.endReply(false)
	a.closeCompletion()
	a.answer(id, core.ApprovalResponse{Reason: text})
}

// editKey applies an editing key to c, whose text is laid out in width columns with a prompt of prefix columns.
func editKey(c *Composer, ev KeyEvent, width, prefix int) {
	if ev.Type != KeyEventKey {
		return
	}
	if ev.Ctrl && !ev.Alt {
		switch ev.Name {
		case "a":
			c.MoveHome()
		case "d":
			c.DeleteForward()
		case "e":
			c.MoveEnd()
		case "w":
			c.DeleteWordBack()
		case "u":
			c.DeleteToStart()
		case "k":
			c.DeleteToEnd()
		}
		return
	}
	if ev.Alt {
		if ev.Name == "backspace" && !ev.Ctrl {
			c.DeleteWordBack()
		}
		return
	}
	switch ev.Name {
	case "backspace":
		c.Backspace()
	case "delete":
		c.DeleteForward()
	case "left":
		c.MoveLeft()
	case "right":
		c.MoveRight()
	case "home":
		c.MoveHome()
	case "end":
		c.MoveEnd()
	case "up":
		c.MoveUp(width, prefix)
	case "down":
		c.MoveDown(width, prefix)
	case "char":
		if ev.Text != "" {
			c.Insert(ev.Text)
		}
	}
}
