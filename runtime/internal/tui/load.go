package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// loader keeps one kind of background load to one at a time: what is asked for meanwhile runs once, afterwards.
type loader struct {
	busy bool
	next func(ctx context.Context) func()
}

// background runs work off the loop and what it returns, if anything, on it.
func (a *TuiApp) background(work func(ctx context.Context) func()) {
	a.working.Go(func() {
		if done := work(a.appCtx); done != nil {
			a.q.push(uiMsg{kind: msgDo, do: done})
		}
	})
}

// whileActive makes done do nothing once another session than ms is open.
func (a *TuiApp) whileActive(ms *server.ManagedSession, done func()) func() {
	return func() {
		if a.active == ms {
			done()
		}
	}
}

func (a *TuiApp) load(l *loader, work func(ctx context.Context) func()) {
	if l.busy {
		l.next = work
		return
	}
	l.busy = true
	a.background(func(ctx context.Context) func() {
		apply := work(ctx)
		return func() {
			l.busy = false
			apply()
			if next := l.next; next != nil {
				l.next = nil
				a.load(l, next)
			}
		}
	})
}

// waitForLoads gives the loads that cleanup has cancelled a moment to end: a git process that is still running keeps
// the folder it works in busy.
func (a *TuiApp) waitForLoads() {
	done := make(chan struct{})
	go func() {
		a.working.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func (a *TuiApp) loadSessions() {
	a.load(&a.sessionsLoad, func(context.Context) func() {
		res, err := a.opts.Manager.List()
		failed := map[string]bool{}
		for _, s := range res.Sessions {
			if ms := a.opts.Manager.Get(s.ID); ms != nil && s.Status != "running" && ms.Session.CanRetry() {
				failed[s.ID] = true
			}
		}
		return func() {
			if err == nil {
				a.sessions.list, a.sessions.failed = res.Sessions, failed
			}
		}
	})
}

// changedFile is one row of the Changes tab.
type changedFile struct {
	path, from string
	status     server.ChangeStatus
	diff       *fileDiff // nil until it is loaded, or when there is none to show
	request    string    // the ID of the request that proposes the change, "" for one that is on disk
}

const (
	maxDiffsLoaded  = 40
	diffsLoadedOnce = 4
)

// loadChanges asks git what changed in the session's folders. The list of files comes first: the
// diffs take git longer.
func (a *TuiApp) loadChanges() {
	ms := a.active
	ws := a.workspaces.Of(ms.Session.Roots())
	if ws == nil {
		a.changes = changesView{loaded: true, note: "No workspace"}
		return
	}
	a.load(&a.changesLoad, func(ctx context.Context) func() {
		res, err := ws.Changes(ctx)
		view := changesView{loaded: true}
		if err != nil {
			view.note = err.Error()
		}
		for _, folder := range res.Folders {
			if !folder.Git {
				if view.note == "" {
					view.note = map[string]string{"no-git": "git is not installed", "no-repo": "Not a git repository"}[folder.Reason]
				}
				continue
			}
			if view.branch == "" {
				view.branch = folder.Branch
			}
			for _, f := range folder.Files {
				view.files = append(view.files, changedFile{path: f.Path, from: f.From, status: f.Status})
			}
		}
		if len(view.files) > 0 || view.branch != "" {
			view.note = ""
		}
		if len(view.files) > 0 {
			listed := view
			listed.loaded, listed.files = false, slices.Clone(view.files)
			a.q.push(uiMsg{kind: msgDo, do: a.whileActive(ms, func() {
				for i := range listed.files {
					f := &listed.files[i]
					if at := slices.IndexFunc(a.changes.files, func(old changedFile) bool { return old.path == f.path }); at >= 0 {
						f.diff = a.changes.files[at].diff // until the new one is there
					}
				}
				a.changes = listed
			})})
		}
		loadDiffs(ctx, ws, view.files[:min(len(view.files), maxDiffsLoaded)])
		return a.whileActive(ms, func() { a.changes = view })
	})
}

// loadDiffs fills in the diffs of files. Starting git is what takes long, so one run is for all the files it tracks and
// none for the others. Only what neither gives, such as the diff of a file with a quote in its name, takes runs of its own.
func loadDiffs(ctx context.Context, ws *server.Workspace, files []changedFile) {
	var tracked []server.ChangedFile
	for _, f := range files {
		if f.status != server.StatusUntracked {
			tracked = append(tracked, server.ChangedFile{Path: f.path, From: f.from})
		}
	}
	diffs := ws.Diffs(ctx, tracked)
	var each sync.WaitGroup
	slots := make(chan struct{}, diffsLoadedOnce)
	for i := range files {
		f := &files[i]
		if d, ok := diffs[f.path]; ok {
			f.diff = parseDiff(f.path, d.Diff, d.Truncated)
			continue
		}
		each.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if f.status == server.StatusUntracked {
				if file, err := ws.Preview(ctx, f.path); err == nil {
					f.diff = newFileDiff(f.path, file)
					return
				}
			}
			if d, err := ws.Diff(ctx, f.path, f.from); err == nil {
				f.diff = parseDiff(f.path, d.Diff, d.Truncated)
			}
		})
	}
	each.Wait()
}

// loadTimeline updates what the next request holds, and the checkpoints if they are looked at or timelineStale is set:
// listing them takes long in a long session.
func (a *TuiApp) loadTimeline() {
	ms := a.active
	withCheckpoints := a.timelineStale || a.workspace.tab == tabTimeline
	a.load(&a.timelineLoad, func(context.Context) func() {
		breakdown := ms.Session.ContextBreakdown()
		var list []types.CheckpointInfo
		if withCheckpoints {
			if res, err := a.opts.Manager.Checkpoints(ms.ID); err == nil {
				list = res.Checkpoints
			}
		}
		return a.whileActive(ms, func() {
			a.breakdown = breakdown
			if !withCheckpoints {
				return
			}
			a.timeline, a.timelineStale = list, false
			at := map[string]int64{}
			for _, cp := range list {
				at[cp.ID] = cp.At
			}
			for _, item := range a.state.Items {
				if when := at[item.NodeID]; item.Kind == ItemUser && item.At.IsZero() && when > 0 {
					item.At = time.UnixMilli(when)
				}
			}
		})
	})
}

// loadProposal works out what the write or edit in req would change. Until it has, and if it cannot, the request is shown
// as the model sent it.
func (a *TuiApp) loadProposal(req ApprovalRequest) {
	ms := a.active
	change, ok := parseFileChange(req.Name, req.Input)
	ws := a.workspaces.Of(ms.Session.Roots())
	if !ok || ws == nil || change.Path == "" {
		return
	}
	a.background(func(ctx context.Context) func() {
		file, err := ws.Preview(ctx, change.Path)
		var missing *server.WorkspaceError
		added := errors.As(err, &missing) && missing.Code == server.WorkspaceErrNotFound
		if (err != nil && !added) || file.Binary || file.Truncated {
			return nil
		}
		after, err := change.apply(file.Content)
		if err != nil {
			return nil
		}
		diff := compareTexts(SanitizeInlineText(change.Path), file.Content, after)
		if len(diff.Hunks) == 0 {
			return nil
		}
		status := server.StatusModified
		if added {
			status = server.StatusAdded
		}
		// A request of another session can have the same ID.
		return a.whileActive(ms, func() {
			i := slices.IndexFunc(a.state.Pending, func(p ApprovalRequest) bool { return p.ID == req.ID })
			if i >= 0 {
				a.state.Pending[i].diff, a.state.Pending[i].status = diff, status
			}
		})
	})
}

// changedFiles is what the Changes tab and the diff review list: the change that waits for an answer, then what is on disk.
func (a *TuiApp) changedFiles() []changedFile {
	var out []changedFile
	for _, req := range a.state.Pending {
		if req.diff != nil {
			out = append(out, changedFile{path: req.diff.Path, status: req.status, diff: req.diff, request: req.ID})
		}
	}
	return append(out, a.changes.files...)
}

// changesView is the working tree of the session's folders, as git sees it.
type changesView struct {
	loaded bool
	branch string
	note   string // why there is nothing to list
	files  []changedFile
}

func countChanges(files []changedFile) (added, removed int) {
	for _, f := range files {
		if f.diff != nil {
			added += f.diff.Added
			removed += f.diff.Removed
		}
	}
	return added, removed
}

const untitled = "new session"

// listedTitle is the title of a session in the list, "" if it has none.
func (a *TuiApp) listedTitle(id string) string {
	for _, s := range a.sessions.list {
		if s.ID == id {
			return strings.TrimSpace(SanitizeInlineText(s.Title))
		}
	}
	return ""
}

// title is what the open session is called.
func (a *TuiApp) title() string {
	if listed := a.listedTitle(a.active.ID); listed != "" {
		return listed
	}
	for _, item := range a.state.Items {
		if item.Kind == ItemUser {
			first, _, _ := strings.Cut(strings.TrimSpace(SanitizeTerminalText(item.Text)), "\n")
			return store.NormalizeTitle(first)
		}
	}
	return untitled
}

// noteLiveEvent keeps what only the events seen as they happen tell: when things began.
func (a *TuiApp) noteLiveEvent(ev core.KernelEvent) {
	now := time.Now()
	switch ev.Type {
	case core.EventStatus:
		if ev.State == "running" {
			a.turnStarted = now
		} else {
			a.loadChanges()
			a.loadTimeline()
		}
	case core.EventUser:
		if last := lastChatItem(a.state); last != nil && last.Kind == ItemUser {
			last.At = now
		}
		a.follow = true
	case core.EventToolCall, core.EventApprovalResolved:
		if call := findToolCall(a.state, ev.ID); call != nil {
			call.startedAt = now
		}
	case core.EventToolResult:
		if call := findToolCall(a.state, ev.ID); call != nil && call.acts() {
			a.loadChanges()
		}
	case core.EventHistoryReset:
		a.setHint("Conversation updated.")
		a.follow, a.timelineStale = true, true
		a.loadChanges()
		a.loadTimeline()
	case core.EventWorkspaceChanged:
		a.changes = changesView{}
		a.loadChanges()
	}
}
