package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

const (
	promptFirst     = "› "
	promptCont      = "  "
	maxComposerRows = 6
	ctrlCExitWindow = 2 * time.Second
	renderCoalesce  = 16 * time.Millisecond
	tickEvery       = 600 * time.Millisecond // how often what is running is drawn anew
)

// TuiController provides thread-safe external control over a running TuiApp.
type TuiController interface {
	PushNotice(text string)
	Close()
}

// TuiOptions configures RunTui and NewTuiApp.
type TuiOptions struct {
	Manager          *server.SessionManager
	Secrets          *vault.SecretManager
	InitialSessionID string
	InitialNotices   []string
	AutoApprove      []core.Risk // what the sessions run without asking, to show it
	Terminal         TerminalIO
	OnReady          func(controller TuiController)
}

type activeCompletion struct {
	trigger       Trigger
	items         []CompletionDisplayItem
	selectedIndex int
	touched       bool
}

type uiMsgKind int

const (
	msgInput uiMsgKind = iota + 1
	msgResize
	msgSecretsChanged
	msgSessionRemoved
	msgSessionEvent
	msgNotice
	msgSessionsChanged
	msgDo // runs do
	msgClose
)

type uiMsg struct {
	kind      uiMsgKind
	keyEvent  KeyEvent
	sessionID string
	event     core.LoggedEvent
	text      string
	do        func()
}

type uiQueue struct {
	mu     sync.Mutex
	msgs   []uiMsg
	closed bool
	wakeup chan struct{}
}

func newUIQueue() *uiQueue {
	return &uiQueue{
		wakeup: make(chan struct{}, 1),
	}
}

func (q *uiQueue) push(m uiMsg) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.msgs = append(q.msgs, m)
	q.mu.Unlock()
	select {
	case q.wakeup <- struct{}{}:
	default:
	}
}

func (q *uiQueue) drain() []uiMsg {
	q.mu.Lock()
	if len(q.msgs) == 0 {
		q.mu.Unlock()
		return nil
	}
	out := q.msgs
	q.msgs = nil
	q.mu.Unlock()
	return out
}

func (q *uiQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.msgs = nil
	q.mu.Unlock()
}

// TuiApp drives interactive terminal rendering and input routing over SessionManager and SecretManager.
type TuiApp struct {
	opts        TuiOptions
	terminal    TerminalIO
	termSession *TerminalSession
	style       Style
	renderer    *ScreenRenderer
	canvas      canvas
	keyParser   *KeyParser
	composer    *Composer
	workspaces  server.Workspaces

	q              *uiQueue
	appCtx         context.Context
	appCancel      context.CancelFunc
	state          *TuiChatState
	active         *server.ManagedSession
	unsubSession   func()
	unsubs         []func()
	completion     *activeCompletion
	mentionSeq     uint64
	exitArmedUntil time.Time
	hintMessage    string
	hintTimer      *time.Timer
	renderTimer    *time.Timer
	renderPending  bool
	closed         bool

	held map[string][]ChatItem // messages for sessions that are not open, by session ID

	working sync.WaitGroup // the goroutines of background
	secrets vault.SecretsStatus

	focus     paneID
	autoFocus bool // the focus went to the conversation by itself, for a request
	// deletedHere is the ID of the last session deleted from the list. Losing the last session any other way ends the TUI.
	deletedHere string
	browse      bool // panes were asked for, so the welcome page is not shown
	areas       areas
	overlay     *overlay
	review      *diffReview

	conversation conversationView
	follow       bool // the conversation stays at its end
	search       searchState
	turnStarted  time.Time

	pendingID  string // the request the screen was last set up for
	replyTo    string // the ID of the request the message box answers, "" when it takes a message
	replyDraft string // what was in the box before

	sessions     sessionsPane
	sessionsLoad loader
	workspace    workspacePane
	changes      changesView
	changesLoad  loader
	preview      laidDiff
	timeline     []types.CheckpointInfo
	breakdown    core.ContextBreakdown
	timelineLoad loader
	// timelineStale is set when the checkpoints are needed even if nobody looks at them: messages take their times from them.
	timelineStale bool
}

// NewTuiApp constructs an initialized TuiApp ready for Run.
func NewTuiApp(opts TuiOptions) *TuiApp {
	termIO := opts.Terminal
	if termIO == nil {
		termIO = NewOSTerminalIO()
	}
	q := newUIQueue()
	app := &TuiApp{
		opts:        opts,
		terminal:    termIO,
		termSession: NewTerminalSession(termIO),
		style:       Style{enabled: termIO.ColorEnabled(), trueColor: DetectTrueColor()},
		renderer:    NewScreenRenderer(termIO),
		composer:    NewComposer(),
		q:           q,
		state:       NewChatState(),
		held:        map[string][]ChatItem{},
	}
	app.keyParser = NewKeyParser(func(ev KeyEvent) {
		q.push(uiMsg{kind: msgInput, keyEvent: ev})
	})
	return app
}

// PushNotice safely injects a notice into the active TUI event stream from any goroutine.
func (a *TuiApp) PushNotice(text string) {
	a.q.push(uiMsg{kind: msgNotice, text: text})
}

// Close terminates the TUI event loop safely from any goroutine.
func (a *TuiApp) Close() {
	a.q.push(uiMsg{kind: msgClose})
}

// Run attaches to the initial session, enters raw mode, runs the single-owner event loop,
// and guarantees terminal restoration before returning.
func (a *TuiApp) Run(ctx context.Context) error {
	if a.opts.Manager == nil {
		return errors.New("SessionManager is required for TUI.")
	}
	if a.opts.Secrets == nil {
		return errors.New("SecretManager is required for TUI.")
	}
	initial := a.opts.Manager.Get(a.opts.InitialSessionID)
	if initial == nil {
		initial = a.opts.Manager.Primary()
	}
	if initial == nil {
		return errors.New("No initial session is available for TUI.")
	}

	a.appCtx, a.appCancel = context.WithCancel(ctx)
	a.termSession.Enter()
	defer a.cleanup()

	a.unsubs = append(a.unsubs,
		a.terminal.OnData(func(chunk string) { a.keyParser.Feed(chunk) }),
		a.terminal.OnResize(func() { a.q.push(uiMsg{kind: msgResize}) }),
		a.opts.Secrets.OnChange(func() { a.q.push(uiMsg{kind: msgSecretsChanged}) }),
		a.opts.Manager.OnRemoved(func(ms *server.ManagedSession) {
			a.q.push(uiMsg{kind: msgSessionRemoved, sessionID: ms.ID})
		}),
		a.opts.Manager.OnChange(func() { a.q.push(uiMsg{kind: msgSessionsChanged}) }),
	)
	a.secrets = a.opts.Secrets.Status()

	a.attachSession(initial, false)
	for _, note := range a.opts.InitialNotices {
		AddLocalMessage(a.state, ItemNotice, note)
	}
	if vaultAlert := FormatVaultAttention(a.secrets, a.state.Provider); vaultAlert != "" && !a.welcoming() {
		AddLocalMessage(a.state, ItemNotice, vaultAlert) // the welcome page says it anyway
	}

	a.flushRender()
	if a.opts.OnReady != nil {
		a.opts.OnReady(a)
	}

	return a.loop()
}

func (a *TuiApp) loop() error {
	tick := time.NewTicker(tickEvery)
	defer tick.Stop()
	for !a.closed {
		if msgs := a.q.drain(); len(msgs) > 0 {
			flushNow, schedule := a.processBatch(msgs)
			if a.closed {
				return nil
			}
			if flushNow {
				a.flushNow()
			} else if schedule {
				a.scheduleRender()
			}
			continue
		}

		var renderCh <-chan time.Time
		if a.renderPending && a.renderTimer != nil {
			renderCh = a.renderTimer.C
		}
		var hintCh <-chan time.Time
		if a.hintMessage != "" {
			hintCh = a.hintTimer.C
		}

		var tickCh <-chan time.Time
		if a.isRunning() || len(a.state.Pending) > 0 {
			tickCh = tick.C
		}

		select {
		case <-tickCh:
			a.scheduleRender()
		case <-a.appCtx.Done():
			a.closed = true
			return nil
		case <-renderCh:
			a.renderPending = false
			a.flushRender()
		case <-hintCh:
			a.hintMessage = ""
			a.scheduleRender()
		case <-a.q.wakeup:
		}
	}
	return nil
}

func (a *TuiApp) processBatch(msgs []uiMsg) (flushNow, schedule bool) {
	for _, m := range msgs {
		if a.closed {
			return false, false
		}
		switch m.kind {
		case msgClose:
			a.closed = true
			return false, false
		case msgNotice:
			AddLocalMessage(a.state, ItemNotice, m.text)
			flushNow = true
		case msgResize:
			flushNow = true
		case msgSecretsChanged:
			a.secrets = a.opts.Secrets.Status()
			schedule = true
		case msgSessionsChanged:
			a.loadSessions()
		case msgDo:
			m.do()
			schedule = true
		case msgSessionRemoved:
			delete(a.held, m.sessionID)
			if a.active != nil && m.sessionID == a.active.ID {
				if sessions := a.opts.Manager.Sessions(); len(sessions) > 0 {
					a.attachSession(sessions[0], false)
				} else if a.deletedHere == m.sessionID && a.opts.Manager.CanCreate() {
					a.createSession()
				} else {
					a.closed = true
					return false, false
				}
				flushNow = true
			}
		case msgSessionEvent:
			if a.active == nil || m.sessionID != a.active.ID {
				continue
			}
			ApplyEvent(a.state, m.event.KernelEvent)
			a.noteLiveEvent(m.event.KernelEvent)
			a.followPending()
			switch m.event.Type {
			case core.EventRequestStart, core.EventRequestEnd, core.EventRequestFirstToken, core.EventTextDelta, core.EventReasoningDelta, core.EventToolUpdate, core.EventTaskUpdate, core.EventQueueChanged:
				schedule = true
			default:
				flushNow = true
			}
		case msgInput:
			if a.handleInput(m.keyEvent) {
				flushNow = true
			}
		}
	}
	return flushNow, schedule
}

func (a *TuiApp) scheduleRender() {
	if a.closed || a.renderPending {
		return
	}
	a.renderPending = true
	if a.renderTimer == nil {
		a.renderTimer = time.NewTimer(renderCoalesce)
	} else {
		a.renderTimer.Reset(renderCoalesce)
	}
}

func (a *TuiApp) flushNow() {
	if a.closed {
		return
	}
	if a.renderPending {
		a.renderTimer.Stop()
		a.renderPending = false
	}
	a.flushRender()
}

func (a *TuiApp) setHint(message string) {
	a.hintMessage = message
	if a.hintTimer == nil {
		a.hintTimer = time.NewTimer(ctrlCExitWindow)
	} else {
		a.hintTimer.Reset(ctrlCExitWindow)
	}
}

func (a *TuiApp) cleanup() {
	a.closed = true
	if a.appCancel != nil {
		a.appCancel()
	}
	if a.hintTimer != nil {
		a.hintTimer.Stop()
	}
	if a.renderTimer != nil {
		a.renderTimer.Stop()
	}
	a.keyParser.Dispose()
	if a.unsubSession != nil {
		a.unsubSession()
		a.unsubSession = nil
	}
	for _, off := range a.unsubs {
		off()
	}
	a.unsubs = nil
	a.q.close()
	a.termSession.Exit()
	a.waitForLoads()
}

// attachSession shows managed. byUser says that the user went there, rather than losing the session that was open.
func (a *TuiApp) attachSession(managed *server.ManagedSession, byUser bool) {
	if a.replyTo != "" {
		a.endReply(false)
	}
	if byUser && a.active != nil {
		a.composer.SaveDraft(a.active.ID)
	}
	if a.unsubSession != nil {
		a.unsubSession()
	}
	a.active = managed
	a.composer.LoadDraft(managed.ID)
	a.closeCompletion()

	sessID := managed.ID
	snap, unsub := managed.Session.SnapshotAndSubscribe(func(ev core.LoggedEvent) {
		a.q.push(uiMsg{
			kind:      msgSessionEvent,
			sessionID: sessID,
			event:     ev,
		})
	})
	a.unsubSession = unsub

	a.state = NewChatState()
	ApplySnapshot(a.state, snap)
	for _, item := range a.held[managed.ID] {
		AddLocalMessage(a.state, item.Kind, item.Text)
	}
	delete(a.held, managed.ID)

	a.follow, a.search, a.overlay, a.review = true, searchState{}, nil, nil
	a.pendingID, a.autoFocus, a.turnStarted = "", false, time.Time{}
	a.changes, a.breakdown = changesView{}, core.ContextBreakdown{}
	a.timeline, a.timelineStale = nil, true
	a.workspace = workspacePane{tab: a.workspace.tab}
	a.sessions.cursor = ""
	if byUser {
		a.leavePane()
	}
	a.followPending()
	a.loadSessions()
	a.loadChanges()
	a.loadTimeline()
}

// tell adds a message about the session with that ID to its conversation. If another session is open, the message waits
// until the user comes back, and a hint says so. Only for the loop: elsewhere it is tellLater.
func (a *TuiApp) tell(sessionID string, kind ChatItemKind, text string) {
	switch {
	case a.active.ID == sessionID:
		AddLocalMessage(a.state, kind, text)
	case a.opts.Manager.Get(sessionID) != nil: // it was not deleted meanwhile
		a.held[sessionID] = append(a.held[sessionID], ChatItem{Kind: kind, Text: text})
		a.setHint("New message in “" + TruncateWidth(cmp.Or(a.listedTitle(sessionID), untitled), 40) + "”")
	}
}

// tellLater is tell from any goroutine, after the events that are on their way.
func (a *TuiApp) tellLater(sessionID string, kind ChatItemKind, text string) {
	a.q.push(uiMsg{kind: msgDo, do: func() { a.tell(sessionID, kind, text) }})
}

// tellError is tellLater for an error, if there is one.
func (a *TuiApp) tellError(sessionID string, err error) {
	if err != nil {
		a.tellLater(sessionID, ItemNotice, err.Error())
	}
}

// showSession goes to a session that was opened or created, or says why there is none.
func (a *TuiApp) showSession(ms *server.ManagedSession, err error) {
	if err != nil {
		AddLocalMessage(a.state, ItemNotice, err.Error())
		return
	}
	a.attachSession(ms, true)
}

// closeCompletion closes the menu, also for the files that are still being looked for.
func (a *TuiApp) closeCompletion() {
	a.completion = nil
	a.mentionSeq++
}

func (a *TuiApp) acceptCompletion() {
	if a.completion == nil || a.completion.selectedIndex < 0 || a.completion.selectedIndex >= len(a.completion.items) {
		return
	}
	chosen := a.completion.items[a.completion.selectedIndex]
	nextText, nextCaret := ApplyCompletion(a.composer.Text(), a.completion.trigger, chosen.Replacement)
	a.composer.SetText(nextText, nextCaret)
	a.refreshCompletion()
}

func (a *TuiApp) refreshCompletion() {
	trig := ActiveTrigger(a.composer.Text(), a.composer.Caret())
	if trig == nil {
		a.closeCompletion()
		return
	}
	if trig.Kind == TriggerCommand {
		matches := MatchCommands(trig.Query)
		if len(matches) == 0 {
			a.closeCompletion()
			return
		}
		items := make([]CompletionDisplayItem, len(matches))
		for i, c := range matches {
			items[i] = CompletionDisplayItem{
				Label:       "/" + c.Name,
				Description: c.Summary,
				Replacement: "/" + c.Name,
			}
		}
		a.completion = &activeCompletion{trigger: *trig, items: items}
		return
	}

	ws := a.workspaces.Of(a.active.Session.Roots())
	if ws == nil {
		a.closeCompletion()
		return
	}
	a.mentionSeq++
	seq := a.mentionSeq
	a.background(func(ctx context.Context) func() {
		res, err := ws.Files(ctx, trig.Query, 12)
		return func() {
			if seq == a.mentionSeq {
				a.showMentions(trig.Query, res.Files, err)
			}
		}
	})
}

// showMentions opens the menu with the files found for query, if that is still what is being typed.
func (a *TuiApp) showMentions(query string, files []string, err error) {
	latest := ActiveTrigger(a.composer.Text(), a.composer.Caret())
	if latest == nil || latest.Kind != TriggerMention || latest.Query != query {
		return
	}
	if err != nil || len(files) == 0 {
		a.closeCompletion()
		return
	}
	items := make([]CompletionDisplayItem, len(files))
	for i, f := range files {
		items[i] = CompletionDisplayItem{Label: f, Replacement: FormatMention(f)}
	}
	a.completion = &activeCompletion{trigger: *latest, items: items}
}

func (a *TuiApp) submitComposer() {
	raw := a.composer.Text()
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}

	a.composer.PushHistory(raw)
	a.composer.Clear()
	a.closeCompletion()

	a.follow = true
	if cmd := ParseCommand(trimmed); cmd != nil {
		a.runSlashCommand(cmd)
		return
	}

	if a.isRunning() {
		if _, err := a.active.Session.Steer(trimmed); err != nil {
			AddLocalMessage(a.state, ItemNotice, err.Error())
		}
		return
	}

	ms := a.active
	go func() { a.tellError(ms.ID, ms.Session.Send(a.appCtx, trimmed)) }()
}

// busyFor says that what has to wait for the end of the running turn, if there is one.
func (a *TuiApp) busyFor(what string) bool {
	if a.isRunning() {
		AddLocalMessage(a.state, ItemNotice, "Wait for the running turn to finish before "+what+".")
		return true
	}
	return false
}

// switchModel changes what the session talks to. An empty model is the provider's default one.
func (a *TuiApp) switchModel(provider, model string) {
	if a.busyFor("switching models") {
		return
	}
	sess := a.active.Session
	var err error
	if model != "" {
		err = sess.SwitchProvider(provider, model)
	} else {
		err = sess.SwitchProvider(provider)
	}
	if err != nil {
		AddLocalMessage(a.state, ItemError, err.Error())
		return
	}
	if vaultAlert := FormatVaultAttention(a.opts.Secrets.Status(), sess.ProviderID()); vaultAlert != "" {
		a.tellLater(a.active.ID, ItemNotice, vaultAlert)
	}
}

// newSession starts a session in the folders of this one.
func (a *TuiApp) newSession() {
	if a.isRunning() {
		AddLocalMessage(a.state, ItemNotice, "Wait for the running turn to finish (or press Esc to abort) before /new.")
		return
	}
	if !a.opts.Manager.CanCreate() {
		AddLocalMessage(a.state, ItemNotice, "Creating new sessions is disabled in single-session mode.")
		return
	}
	a.createSession()
}

func (a *TuiApp) createSession() {
	sess := a.active.Session
	opts := server.CreateSessionOptions{
		Folders:       types.RootPaths(sess.Roots()),
		WorkspaceMode: sess.WorkspaceMode(),
		Provider:      sess.ProviderID(),
	}
	a.background(func(ctx context.Context) func() {
		created, err := a.opts.Manager.Create(ctx, opts)
		return func() { a.showSession(created, err) }
	})
}

func (a *TuiApp) runSlashCommand(cmd *ParsedCommand) {
	sess, activeID := a.active.Session, a.active.ID
	switch cmd.Name {
	case "exit":
		a.closed = true
	case "help":
		a.openHelp()
	case "context":
		status := a.opts.Secrets.Status()
		AddLocalMessage(a.state, ItemNotice, FormatContextSummary(a.state, &status))
	case "retry":
		if a.isRunning() {
			AddLocalMessage(a.state, ItemNotice, "A turn is currently running.")
			return
		}
		if !a.state.CanRetry {
			AddLocalMessage(a.state, ItemNotice, "Nothing to retry.")
			return
		}
		go func() { a.tellError(activeID, sess.Retry(a.appCtx)) }()
	case "clear":
		if a.busyFor("/clear") {
			return
		}
		if err := sess.Clear(); err != nil {
			AddLocalMessage(a.state, ItemNotice, err.Error())
		}
	case "compact":
		if a.busyFor("/compact") {
			return
		}
		opts := core.CompactOptions{Instructions: cmd.RawArgs}
		a.background(func(ctx context.Context) func() {
			res, err := sess.Compact(ctx, opts)
			return func() {
				switch {
				case err != nil:
					a.tell(activeID, ItemNotice, err.Error())
				case !res.Compacted:
					a.tell(activeID, ItemNotice, cmp.Or(res.Summary, "Nothing to compact."))
				}
			}
		})
	case "model":
		req := ResolveModelArgs(cmd.Args, a.state.Providers, a.state.Provider)
		if req.Error != "" {
			AddLocalMessage(a.state, ItemError, req.Error)
			return
		}
		if req.Show {
			status := a.opts.Secrets.Status()
			lines := []string{
				fmt.Sprintf("Active: %s", FormatProviderModel(a.state.Provider, a.state.Model)),
				fmt.Sprintf("Providers: %s", strings.Join(a.state.Providers, ", ")),
			}
			if prov, ok := status.Providers[a.state.Provider]; ok && len(prov.Models) > 0 {
				ids := make([]string, len(prov.Models))
				for i, m := range prov.Models {
					ids[i] = m.ID
				}
				lines = append(lines, fmt.Sprintf("Suggested models (%s): %s", a.state.Provider, strings.Join(ids, ", ")))
			}
			lines = append(lines, "Usage: /model [provider] [model]")
			AddLocalMessage(a.state, ItemNotice, strings.Join(lines, "\n"))
			return
		}
		a.switchModel(req.Provider, req.Model)
	case "new":
		a.newSession()
	case "insert":
		text := strings.TrimSpace(cmd.RawArgs)
		if text == "" {
			AddLocalMessage(a.state, ItemError, "Usage: /insert <text>")
			return
		}
		if _, err := sess.Insert(text); err != nil {
			AddLocalMessage(a.state, ItemError, err.Error())
		}
	case "checkpoints":
		res, err := a.opts.Manager.Checkpoints(activeID)
		if err != nil {
			AddLocalMessage(a.state, ItemError, err.Error())
			return
		}
		AddLocalMessage(a.state, ItemNotice, FormatCheckpointsSummary(res.Checkpoints))
	case "fork":
		if !a.opts.Manager.CanCreate() {
			AddLocalMessage(a.state, ItemNotice, "Forking sessions is disabled in single-session mode.")
			return
		}
		if len(cmd.Args) > 1 {
			AddLocalMessage(a.state, ItemError, "Usage: /fork [checkpointId]")
			return
		}
		var targetID *string
		if len(cmd.Args) == 1 {
			idCopy := cmd.Args[0]
			targetID = &idCopy
		}
		a.background(func(ctx context.Context) func() {
			forked, err := a.opts.Manager.Fork(ctx, activeID, server.ForkSessionOptions{TargetNodeID: targetID})
			return func() {
				a.showSession(forked, err)
				if err == nil {
					AddLocalMessage(a.state, ItemNotice, fmt.Sprintf("Forked into session %s.", forked.ID))
				}
			}
		})
	case "branch":
		if a.busyFor("/branch") {
			return
		}
		if len(cmd.Args) != 1 {
			AddLocalMessage(a.state, ItemError, "Usage: /branch <checkpointId|root>")
			return
		}
		var targetID *string
		if cmd.Args[0] != "root" {
			idCopy := cmd.Args[0]
			targetID = &idCopy
		}
		if err := sess.Branch(targetID); err != nil {
			AddLocalMessage(a.state, ItemError, err.Error())
		}
	case "rollback":
		if a.busyFor("/rollback") {
			return
		}
		req := ResolveRollbackArgs(cmd.Args)
		if req.Error != "" {
			AddLocalMessage(a.state, ItemError, req.Error)
			return
		}
		targetID := req.TargetID
		if !req.ToRoot && targetID == nil {
			cpRes, err := a.opts.Manager.Checkpoints(activeID)
			if err != nil {
				AddLocalMessage(a.state, ItemError, err.Error())
				return
			}
			targetID = defaultRollbackTarget(cpRes.Checkpoints)
			if targetID == nil {
				AddLocalMessage(a.state, ItemNotice, "Nothing to roll back.")
				return
			}
		}
		opts := server.RollbackSessionOptions{
			TargetID: targetID,
			Mode:     req.Mode,
			Scope:    req.Scope,
		}
		a.background(func(ctx context.Context) func() {
			res, err := a.opts.Manager.Rollback(ctx, activeID, opts)
			return func() {
				if err != nil {
					a.tell(activeID, ItemError, err.Error())
				} else {
					a.tell(activeID, ItemNotice, formatRollback(res))
				}
			}
		})
	case "workspace":
		raw := strings.TrimSpace(cmd.RawArgs)
		if raw == "" {
			AddLocalMessage(a.state, ItemNotice, fmt.Sprintf("Workspace: %s\nUsage: %s", workspaceLabel(a.state.WorkspaceMode, a.state.Roots), workspaceUsage))
			return
		}
		if a.busyFor("/workspace") {
			return
		}
		modeStr := cmd.Args[0]
		add := strings.EqualFold(modeStr, "add")
		mode, ok := types.ParseWorkspaceMode(modeStr)
		if add {
			mode, ok = a.state.WorkspaceMode, true
			if mode == types.WorkspaceModeNone {
				AddLocalMessage(a.state, ItemError, "This session has no workspace to add a folder to. Attach one: /workspace general|coding <dir>")
				return
			}
		}
		if !ok || mode == types.WorkspaceModeNone {
			AddLocalMessage(a.state, ItemError, "Usage: "+workspaceUsage)
			return
		}
		restDir := strings.TrimSpace(raw[len(modeStr):])
		if len(restDir) >= 2 && ((restDir[0] == '"' && restDir[len(restDir)-1] == '"') || (restDir[0] == '\'' && restDir[len(restDir)-1] == '\'')) {
			restDir = restDir[1 : len(restDir)-1]
		}
		if restDir == "" && add {
			AddLocalMessage(a.state, ItemError, "Specify the folder to add: /workspace add <dir>")
			return
		}
		if restDir == "" && len(a.state.Roots) == 0 {
			AddLocalMessage(a.state, ItemError, fmt.Sprintf("Specify a directory path: /workspace %s <dir>", mode))
			return
		}
		var folders []string
		if restDir != "" {
			abs, err := filepath.Abs(restDir)
			if err != nil {
				AddLocalMessage(a.state, ItemError, "Invalid workspace directory path.")
				return
			}
			folders = []string{abs}
			if add {
				folders = append(types.RootPaths(a.state.Roots), abs)
			}
		}
		go func() {
			_, err := a.opts.Manager.UpdateWorkspace(a.appCtx, activeID, folders, mode)
			a.tellError(activeID, err)
		}()
	}
}

func (a *TuiApp) flushRender() {
	if a.closed {
		return
	}
	c := &a.canvas
	c.reset(max(1, a.terminal.Columns()), max(1, a.terminal.Rows()), a.style)
	if a.review != nil {
		a.drawReview(c)
	} else {
		a.drawSession(c)
	}
	if a.overlay != nil {
		c.cursor = nil
		a.drawOverlay(c)
	}
	a.renderer.Render(RenderFrame{Lines: c.lines(), Columns: c.w, Cursor: c.cursor})
}

// RunTui runs an interactive TUI session until closed by user or context cancellation.
func RunTui(ctx context.Context, opts TuiOptions) error {
	app := NewTuiApp(opts)
	return app.Run(ctx)
}

func formatRollback(res core.RollbackResult) string {
	msg := fmt.Sprintf("Rollback complete (%s).", res.Scope)
	if len(res.RestoredFiles) > 0 {
		msg = fmt.Sprintf("Rollback complete: restored %d workspace file(s).", len(res.RestoredFiles))
	}
	if res.UndoCheckpointNote != "" {
		msg += " " + res.UndoCheckpointNote
	}
	for _, w := range res.Warnings {
		msg += "\nWarning: " + w
	}
	return msg
}

func defaultRollbackTarget(cps []types.CheckpointInfo) *string {
	var fallback *string
	for _, cp := range slices.Backward(cps) {
		if !cp.Active {
			continue
		}
		if cp.Role == "user" {
			id := cp.ID
			return &id
		}
		if fallback == nil {
			id := cp.ID
			fallback = &id
		}
	}
	return fallback
}
