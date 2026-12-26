package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/snapshot"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// ManagerErrorCode classifies SessionManager errors returned to panel/HTTP callers.
type ManagerErrorCode string

const (
	ManagerErrInvalid     ManagerErrorCode = "invalid"
	ManagerErrNotFound    ManagerErrorCode = "not_found"
	ManagerErrUnsupported ManagerErrorCode = "unsupported"
	ManagerErrConflict    ManagerErrorCode = "conflict"
)

// ManagerError is a user-safe error emitted by SessionManager.
type ManagerError struct {
	Code    ManagerErrorCode
	Message string
}

func (e *ManagerError) Error() string {
	return e.Message
}

// checkFolder validates that value is the absolute path of an existing directory and returns its normal spelling.
// Error messages never quote the path.
func checkFolder(value string) (string, error) {
	resolved, err := filepath.Abs(value)
	if err != nil || strings.ContainsRune(value, 0) || !filepath.IsAbs(value) {
		return "", &ManagerError{Code: ManagerErrInvalid, Message: "The folder must be an absolute path."}
	}
	if !isDirExists(resolved) {
		return "", &ManagerError{Code: ManagerErrInvalid, Message: "That folder does not exist."}
	}
	return resolved, nil
}

// checkWorkspace is checkFolder for the folder a session works in, which can't be a filesystem root.
func checkWorkspace(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", &ManagerError{Code: ManagerErrInvalid, Message: "A workspace folder is required."}
	}
	resolved, err := checkFolder(value)
	if err != nil {
		return "", err
	}
	if filepath.Dir(resolved) == resolved {
		return "", &ManagerError{Code: ManagerErrInvalid, Message: "A drive or filesystem root can't be a workspace; pick a folder inside it."}
	}
	return resolved, nil
}

// askedMode checks a workspace mode that was asked for, or "" for nothing. withFolders is whether folders were as well.
func askedMode(mode types.WorkspaceMode, withFolders bool) (types.WorkspaceMode, error) {
	if mode == "" {
		return "", nil
	}
	parsed, ok := types.ParseWorkspaceMode(string(mode))
	if !ok {
		return "", &ManagerError{Code: ManagerErrInvalid, Message: "Invalid workspace mode (expected none, general, or coding)."}
	}
	if withFolders && parsed == types.WorkspaceModeNone {
		return "", &ManagerError{Code: ManagerErrInvalid, Message: "No workspace folder may be set when workspace mode is none."}
	}
	return parsed, nil
}

// ResumeWorkspace decides the folders and mode a saved session goes on in: its own, wherever the program was started.
// folders and mode are what the user asked for, empty for nothing. They may attach folders to a session without any, say
// where the only folder of a session has moved to when it no longer exists, or upgrade general to coding; a session that
// has worked in a folder never goes on in another, because its history and its snapshots are about the files of that one.
func ResumeWorkspace(meta store.SessionMeta, folders []string, mode types.WorkspaceMode) ([]types.WorkspaceRoot, types.WorkspaceMode, error) {
	invalid := func(format string, args ...any) ([]types.WorkspaceRoot, types.WorkspaceMode, error) {
		return nil, "", &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf(format, args...)}
	}
	asked := len(folders) > 0
	mode, err := askedMode(mode, asked)
	if err != nil {
		return nil, "", err
	}

	roots := meta.Workspace()
	if len(roots) == 0 {
		if !asked && (mode == "" || mode == types.WorkspaceModeNone) {
			return nil, types.WorkspaceModeNone, nil
		}
		roots, err := CheckWorkspaces(folders)
		if err != nil {
			return nil, "", err
		}
		return roots, cmp.Or(mode, types.WorkspaceModeCoding), nil
	}

	saved := meta.WorkspaceMode
	mode = cmp.Or(mode, saved)
	if mode != saved && (saved != types.WorkspaceModeGeneral || mode != types.WorkspaceModeCoding) {
		return invalid("Cannot change workspace mode from %s to %s.", saved, mode)
	}
	gone := slices.IndexFunc(roots, func(r types.WorkspaceRoot) bool { return !isDirExists(r.Path) })
	switch {
	case gone < 0:
		if asked && !types.SameFolders(roots, folders) {
			return invalid("This session works in %s. Start a new session to work in another folder.", types.ListRoots(roots))
		}
		return roots, mode, nil
	case len(roots) > 1:
		return invalid("This session's workspace folder %s (%s) no longer exists. The session can go on once it is back.", roots[gone].Name, roots[gone].Path)
	case !asked:
		return invalid("This session's workspace (%s) no longer exists. If it moved, continue with: albiagent --resume %s --cwd <its new folder>", meta.Cwd, meta.ID)
	case len(folders) > 1:
		return invalid("This session worked in one folder, so it can't go on in several.")
	}
	roots, err = CheckWorkspaces(folders)
	if err != nil {
		return nil, "", err
	}
	return roots, mode, nil
}

// ResumeChoice picks the provider and optional pinned model for a resumed session.
func ResumeChoice(
	meta store.SessionMeta,
	registry types.ProviderLookup,
	fallback string,
	explicitProvider string,
	explicitModel string,
) (provID, model, note string) {
	provID = explicitProvider
	if provID == "" {
		if meta.Provider != "" && registry.Has(meta.Provider) {
			provID = meta.Provider
		} else {
			provID = fallback
			if meta.Provider != "" {
				if fallback != "" {
					note = fmt.Sprintf("the saved session used provider %q, which is not available; using %s", meta.Provider, fallback)
				} else {
					note = fmt.Sprintf("the saved session used provider %q, which is not available; no configured provider is available", meta.Provider)
				}
			}
		}
	}
	var savedModel string
	if provID != "" && provID == meta.Provider {
		if p, err := registry.Get(provID); err == nil && meta.Model != p.DefaultModel() {
			savedModel = meta.Model
		}
	}
	if explicitModel != "" {
		model = explicitModel
	} else {
		model = savedModel
	}
	return provID, model, note
}

// ManagerOptions configures NewSessionManager.
type ManagerOptions struct {
	Registry    *provider.Registry
	Tools       []*core.Tool
	AutoApprove []core.Risk
	Store       *store.SessionStore
	Save        *bool // defaults to true when Store != nil
	// Projects groups the sessions. Without it there are no projects.
	Projects *store.ProjectStore
	Provider string
	// DefaultProvider dynamically resolves a fallback provider ID when Provider is empty.
	DefaultProvider func() string
	// DefaultFolders and DefaultWorkspaceMode are where a new session works unless told otherwise.
	DefaultFolders       []string
	DefaultWorkspaceMode types.WorkspaceMode
	Artifacts            types.ArtifactStore
	SnapshotsDir         string
	DisableSnapshots     bool
	AutoCompact          *core.AutoCompactOptions
	Secrets              types.SecretResolver
	DisableSubagents     bool
	SkillsDir            string
	DisableSkills        bool
	McpConfigFile        string
	McpServers           []tools.McpServerConfig
	Plugins              []ManagerPlugin
	HooksConfigFile      string
	ExternalHookAdapter  core.ExternalHookAdapter
	OnPackError          func(packID string, err error)
	OnSaveError          func(err error)
}

// CreateSessionOptions overrides workspace, provider, or model when creating a session.
type CreateSessionOptions struct {
	// Folders are absolute paths, the first being the session's cwd. Without any, it works in those of its project, or in
	// ManagerOptions.DefaultFolders.
	Folders []string
	// ProjectID is the project to start in, if any.
	ProjectID     string
	WorkspaceMode types.WorkspaceMode
	Provider      string
	// Model without any provider to run it waits for the one the session gets later.
	Model string
}

// ForkSessionOptions configures cloning a prefix of an existing session into a new independent session.
type ForkSessionOptions struct {
	TargetNodeID *string
	// Cwd is another folder to work in than that of the source, which must have no more than one.
	Cwd           string
	WorkspaceMode types.WorkspaceMode
	Provider      string
	Model         string
}

// RollbackSessionOptions configures previewing or applying timeline and/or workspace rollback.
type RollbackSessionOptions struct {
	TargetID *string
	Mode     types.RollbackMode
	Scope    types.RollbackScope
}

// OpenOverrides is what a caller asks for when it opens a saved session. ResumeWorkspace says what may become of the
// workspace.
type OpenOverrides struct {
	Folders       []string
	WorkspaceMode types.WorkspaceMode
	Provider      string
	Model         string
}

// ManagedSession represents one live Session managed by SessionManager.
type ManagedSession struct {
	ID         string
	Session    *core.Session
	CreatedAt  int64
	Recording  *store.Recording
	ForkedFrom *types.ForkOrigin
	Snapshots  *snapshot.Manager

	// title is the live title when Recording == nil (explicit rename or first titled user message); guarded by m.mu.
	title string
	// offered is the folders of its project that the session last got, as far as it could have them.
	offered []string
	// pendingModel is the model asked for when no provider was available yet. The session itself stays unset;
	// the first provider attached to it starts with this model.
	pendingModel string
}

const (
	maxSavedListed = 200
	changeDelay    = 40 * time.Millisecond
)

// openCall holds one saved session's id while it is being opened or mutated exclusively.
type openCall struct {
	done      chan struct{}
	exclusive bool
	managed   *ManagedSession // what opening produced
	err       error
}

type installedManagerPlugin struct {
	mu           sync.Mutex
	plugin       ManagerPlugin
	cleanups     []func()
	uninstalling bool
}

// SessionManager orchestrates multiple concurrent live and persisted Sessions.
type SessionManager struct {
	options   ManagerOptions
	canCreate bool

	mu        sync.Mutex
	live      map[string]*ManagedSession
	liveOrder []string
	primaryID *string
	opening   map[string]*openCall
	stops     map[string]func()

	plugins          map[string]*installedManagerPlugin
	pluginOrder      []string
	sessionFactories map[int]SessionPluginFactory
	factoryOrder     []int
	commands         map[string]CommandHandler
	nextPluginExtID  int

	changeListeners  map[int]func()
	addedListeners   map[int]func(*ManagedSession)
	removedListeners map[int]func(*ManagedSession)
	nextListenerID   int
	changeTimer      *time.Timer
	disposed         bool

	closing  context.Context // done once Dispose has begun: nothing new is admitted from then on
	shutDown context.CancelFunc
	pending  sync.WaitGroup // creations, openings and deletions under way
}

func newSessionManagerBase(opts ManagerOptions, canCreate bool) *SessionManager {
	closing, shutDown := context.WithCancel(context.Background())
	return &SessionManager{
		closing:          closing,
		shutDown:         shutDown,
		options:          opts,
		canCreate:        canCreate,
		live:             make(map[string]*ManagedSession),
		opening:          make(map[string]*openCall),
		stops:            make(map[string]func()),
		plugins:          make(map[string]*installedManagerPlugin),
		sessionFactories: make(map[int]SessionPluginFactory),
		commands:         make(map[string]CommandHandler),
		changeListeners:  make(map[int]func()),
		addedListeners:   make(map[int]func(*ManagedSession)),
		removedListeners: make(map[int]func(*ManagedSession)),
	}
}

// NewSessionManager constructs a multi-session manager.
func NewSessionManager(opts ManagerOptions) *SessionManager {
	m := newSessionManagerBase(opts, true)
	for _, p := range opts.Plugins {
		if p == nil {
			continue
		}
		if err := m.InstallPlugin(context.Background(), p); err != nil && opts.OnPackError != nil {
			opts.OnPackError("plugin:"+p.ID(), err)
		}
	}
	return m
}

// SingleSessionManager wraps one pre-built Session with canCreate=false.
func SingleSessionManager(sess *core.Session) *SessionManager {
	m := newSessionManagerBase(ManagerOptions{
		Registry:       provider.NewRegistry(),
		DefaultFolders: types.RootPaths(sess.Roots()),
	}, false)
	sid := sess.SessionID()
	if sid == "" {
		sid = store.NewSessionID()
	}
	_, _ = m.add(&ManagedSession{
		ID:        sid,
		Session:   sess,
		CreatedAt: time.Now().UnixMilli(),
	}) // cannot fail: nothing has disposed of this manager yet
	return m
}

func (m *SessionManager) CanCreate() bool { return m.canCreate }
func (m *SessionManager) defaultProvider() string {
	if m.options.Provider != "" {
		return m.options.Provider
	}
	if m.options.DefaultProvider != nil {
		return m.options.DefaultProvider()
	}
	return ""
}

func (m *SessionManager) Provider() string {
	return m.defaultProvider()
}

func (m *SessionManager) Primary() *ManagedSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.primaryID == nil {
		return nil
	}
	return m.live[*m.primaryID]
}

func (m *SessionManager) Get(id string) *ManagedSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[id]
}

func (m *SessionManager) Sessions() []*ManagedSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*ManagedSession, 0, len(m.liveOrder))
	for _, id := range m.liveOrder {
		if ms := m.live[id]; ms != nil {
			out = append(out, ms)
		}
	}
	return out
}

func (m *SessionManager) requireCreate() error {
	if !m.canCreate {
		return &ManagerError{Code: ManagerErrUnsupported, Message: "This server runs a single session."}
	}
	return nil
}

func shuttingDown() error {
	return &ManagerError{Code: ManagerErrUnsupported, Message: "The session manager is shutting down."}
}

// admit lets in an operation that adds or removes sessions, unless Dispose has begun, and has Dispose
// wait for it. The caller calls done when the operation is over.
func (m *SessionManager) admit() (done func(), err error) {
	if err := m.requireCreate(); err != nil {
		return nil, err
	}
	return m.admitAny()
}

func (m *SessionManager) admitAny() (done func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing.Err() != nil {
		return nil, shuttingDown()
	}
	m.pending.Add(1)
	return m.pending.Done, nil
}

// untilClosing is ctx, canceled as well once the manager starts shutting down, so that Dispose does not
// have to sit out a slow MCP server that a new session is still connecting to.
func (m *SessionManager) untilClosing(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.closing, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func (m *SessionManager) effectiveDefaultWorkspaceMode() types.WorkspaceMode {
	if len(m.options.DefaultFolders) == 0 {
		return types.WorkspaceModeNone
	}
	return cmp.Or(m.options.DefaultWorkspaceMode, types.WorkspaceModeCoding)
}

func (m *SessionManager) resolveCreateWorkspace(mode types.WorkspaceMode, folders []string) ([]types.WorkspaceRoot, types.WorkspaceMode, error) {
	asked := len(folders) > 0
	mode, err := askedMode(mode, asked)
	if err != nil {
		return nil, "", err
	}
	switch {
	case mode != "":
	case asked:
		mode = types.WorkspaceModeCoding
		if m.options.DefaultWorkspaceMode == types.WorkspaceModeGeneral {
			mode = types.WorkspaceModeGeneral
		}
	default:
		mode = m.effectiveDefaultWorkspaceMode()
	}
	if mode == types.WorkspaceModeNone {
		return nil, mode, nil
	}
	if !asked {
		folders = m.options.DefaultFolders
	}
	roots, err := CheckWorkspaces(folders)
	if err != nil {
		return nil, "", err
	}
	return roots, mode, nil
}

// Create starts a new Session in the validated workspace directory (or without one in `none` mode).
func (m *SessionManager) Create(ctx context.Context, opts CreateSessionOptions) (*ManagedSession, error) {
	done, err := m.admit()
	if err != nil {
		return nil, err
	}
	defer done()
	if opts.ProjectID != "" {
		p, err := m.project(opts.ProjectID)
		if err != nil {
			return nil, err
		}
		if len(opts.Folders) == 0 {
			opts.Folders = p.Folders
		}
	}
	roots, wsMode, err := m.resolveCreateWorkspace(opts.WorkspaceMode, opts.Folders)
	if err != nil {
		return nil, err
	}
	provID := opts.Provider
	if provID == "" {
		provID = m.defaultProvider()
	}
	if provID != "" && (m.options.Registry == nil || !m.options.Registry.Has(provID)) {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("Unknown provider %q.", provID)}
	}
	model, pendingModel := splitPendingModel(provID, opts.Model)
	buildCtx, stopBuild := m.untilClosing(ctx)
	defer stopBuild()
	sessionID := store.NewSessionID()
	sess, snapMgr, err := m.build(buildCtx, buildSessionParams{
		sessionID:     sessionID,
		roots:         roots,
		workspaceMode: wsMode,
		provider:      provID,
		model:         model,
	})
	if err != nil {
		return nil, err
	}
	if opts.ProjectID != "" {
		if err := m.assignProject(sessionID, opts.ProjectID); err != nil {
			_ = sess.Dispose(context.Background())
			return nil, err
		}
	}
	return m.start(sessionID, sess, snapMgr, pendingModel)
}

// splitPendingModel sets a model aside when there is no provider to run it.
func splitPendingModel(provID, asked string) (model, pending string) {
	if provID == "" {
		return "", asked
	}
	return asked, ""
}

// UpdateWorkspace attaches folders to a `none` session, adds some to another, or upgrades a `general` session to
// `coding`. folders are all the folders the session is to work in, or empty to keep those it has.
func (m *SessionManager) UpdateWorkspace(ctx context.Context, id string, folders []string, mode types.WorkspaceMode) (*ManagedSession, error) {
	ms := m.Get(id)
	if ms == nil {
		return nil, &ManagerError{Code: ManagerErrNotFound, Message: "No such session."}
	}
	parsedMode, ok := types.ParseWorkspaceMode(string(mode))
	if !ok || parsedMode == types.WorkspaceModeNone {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: "Workspace mode must be general or coding."}
	}

	curRoots, curMode := ms.Session.Roots(), ms.Session.WorkspaceMode()
	if curMode == types.WorkspaceModeCoding && parsedMode == types.WorkspaceModeGeneral {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("Cannot change workspace mode from %s to %s.", curMode, parsedMode)}
	}
	roots := curRoots
	var err error
	switch {
	case curMode == types.WorkspaceModeNone:
		roots, err = CheckWorkspaces(folders)
	case len(folders) > 0:
		roots, err = extendWorkspaces(curRoots, folders)
	}
	if err != nil {
		return nil, err
	}
	if curMode == parsedMode && len(roots) == len(curRoots) {
		return ms, nil
	}
	if err := m.setWorkspace(ctx, ms, roots, parsedMode); err != nil {
		if errors.Is(err, core.ErrTurnRunning) {
			return nil, &ManagerError{Code: ManagerErrUnsupported, Message: err.Error()}
		}
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: err.Error()}
	}
	return ms, nil
}

// setWorkspace has a session go on in roots, which are checked and start with those it has, and in mode.
func (m *SessionManager) setWorkspace(ctx context.Context, ms *ManagedSession, roots []types.WorkspaceRoot, mode types.WorkspaceMode) error {
	upd := core.WorkspaceUpdate{Mode: mode}
	if len(roots) > len(ms.Session.Roots()) {
		upd.Roots = roots
		upd.Instructions = core.LoadInstructions(roots)
		if m.options.Tools == nil {
			upd.Packs = tools.WorkspacePacks(mode, tools.CodingOptions{Roots: roots})
		}
		if !m.options.DisableSkills {
			upd.Skills = core.DiscoverSkills(core.DefaultWorkspaceSkillRoots(roots, m.options.SkillsDir))
			upd.ReplaceSkills = true
		}
	} else if m.options.Tools == nil {
		upd.Packs = []*core.CapabilityPack{tools.CreateExecPack(tools.CodingOptions{Roots: roots})}
	}

	return ms.Session.ConfigureWorkspace(ctx, upd)
}

// Open brings a saved session into memory (single-flight by id) or returns the already-live session.
func (m *SessionManager) Open(ctx context.Context, id string, overrides OpenOverrides) (*ManagedSession, error) {
	done, err := m.admit()
	if err != nil {
		return nil, err
	}
	defer done()

	for {
		m.mu.Lock()
		inflight, busy := m.opening[id]
		if !busy {
			break // still holding m.mu
		}
		m.mu.Unlock()
		select {
		case <-inflight.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if !inflight.exclusive {
			return inflight.managed, inflight.err
		}
		// An exclusive operation (delete/rename) finished: look again at what it left.
	}
	if live, ok := m.live[id]; ok {
		m.mu.Unlock()
		return live, nil
	}
	call := m.holdLocked(id)
	m.mu.Unlock()
	defer m.release(id, call)

	call.managed, call.err = m.restore(ctx, id, overrides)
	return call.managed, call.err
}

// holdLocked marks id as being opened or deleted. The caller holds m.mu and has seen that it is not.
func (m *SessionManager) holdLocked(id string) *openCall {
	call := &openCall{done: make(chan struct{})}
	m.opening[id] = call
	return call
}

func (m *SessionManager) release(id string, call *openCall) {
	m.mu.Lock()
	delete(m.opening, id)
	m.mu.Unlock()
	close(call.done)
}

// acquireExclusiveLocked waits for any in-flight open or exclusive operation on id,
// then reserves an exclusive slot and returns with m.mu held.
func (m *SessionManager) acquireExclusiveLocked(ctx context.Context, id string) (*openCall, error) {
	for {
		m.mu.Lock()
		inflight, busy := m.opening[id]
		if !busy {
			call := m.holdLocked(id)
			call.exclusive = true
			return call, nil
		}
		m.mu.Unlock()
		select {
		case <-inflight.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Delete aborts, stops recording, disposes, forgets, and deletes the saved session on disk.
func (m *SessionManager) Delete(ctx context.Context, id string) error {
	done, err := m.admit()
	if err != nil {
		return err
	}
	defer done()

	// An opening under way would bring the session back after its files are gone, so wait first
	// and hold exclusive access until deletion finishes.
	call, err := m.acquireExclusiveLocked(ctx, id)
	if err != nil {
		return err
	}
	managed := m.live[id]
	m.mu.Unlock()
	defer m.release(id, call)

	if managed == nil && m.options.Store == nil {
		return &ManagerError{Code: ManagerErrNotFound, Message: "No session with that id."}
	}
	if managed != nil {
		m.stop(ctx, managed)
	}
	if m.options.Store != nil {
		if err := m.options.Store.Delete(id); err != nil {
			var se *store.Error
			if managed == nil || !errors.As(err, &se) || se.Code != store.ErrNotFound {
				return toManagerError(err)
			}
		}
	}
	if m.projectOf(id) != "" {
		_ = m.assignProject(id, "") // if that fails, an id that means nothing stays behind
	}
	_ = snapshot.CleanupSession(m.options.SnapshotsDir, id)
	return nil
}

// Rename assigns an explicit single-line title to a live or saved session without altering its timestamp ordering.
func (m *SessionManager) Rename(ctx context.Context, id, rawTitle string) (SessionSummary, error) {
	done, err := m.admitAny()
	if err != nil {
		return SessionSummary{}, err
	}
	defer done()

	if strings.TrimSpace(id) == "" {
		return SessionSummary{}, &ManagerError{Code: ManagerErrInvalid, Message: "Session id is required."}
	}
	title := store.NormalizeTitle(rawTitle)
	if title == "" {
		return SessionSummary{}, &ManagerError{Code: ManagerErrInvalid, Message: "Session title cannot be empty."}
	}

	call, err := m.acquireExclusiveLocked(ctx, id)
	if err != nil {
		return SessionSummary{}, err
	}
	managed := m.live[id]
	m.mu.Unlock()
	defer m.release(id, call)

	if managed != nil {
		if managed.Recording != nil {
			managed.Recording.UpdateTitle(title)
			managed.Recording.Flush()
		} else {
			m.mu.Lock()
			managed.title = title
			m.mu.Unlock()
		}
		m.changed()
		return m.Summarize(managed), nil
	}
	if m.options.Store != nil {
		meta, rerr := m.options.Store.Rename(id, title)
		if rerr != nil {
			return SessionSummary{}, toManagerError(rerr)
		}
		m.changed()
		return summaryFromMeta(meta, m.projectOf(id)), nil
	}
	return SessionSummary{}, &ManagerError{Code: ManagerErrNotFound, Message: "No session with that id."}
}

// Flush waits until all queued recording writes across live sessions have been written to disk.
func (m *SessionManager) Flush() {
	for _, ms := range m.Sessions() {
		if ms.Recording != nil {
			ms.Recording.Flush()
		}
	}
}

// Dispose aborts every live session, flushes recordings, disposes background tasks/packs, and clears timers.
func (m *SessionManager) Dispose(ctx context.Context) error {
	m.mu.Lock()
	m.shutDown()
	m.mu.Unlock()
	// What is already under way finishes first: a session still being built finds the manager closing
	// and is disposed of by its builder, and a deletion is not cut off half way.
	settled := make(chan struct{})
	go func() {
		m.pending.Wait()
		close(settled)
	}()
	select {
	case <-settled:
	case <-ctx.Done():
	}

	all := m.Sessions()
	for _, ms := range all {
		ms.Session.Abort()
	}
	// Turns run on their own goroutines and may still be committing a message, so let the aborted ones
	// wind down before their recordings close.
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	for _, ms := range all {
		_ = ms.Session.WaitForIdle(waitCtx)
	}
	cancel()
	for _, ms := range all {
		if ms.Recording != nil {
			ms.Recording.Stop()
		}
	}
	m.Flush()
	for _, ms := range all {
		_ = ms.Session.Dispose(ctx)
		m.forget(ms)
	}

	m.mu.Lock()
	pluginIDs := slices.Clone(m.pluginOrder)
	m.mu.Unlock()
	for _, id := range slices.Backward(pluginIDs) {
		_, _ = m.RemovePlugin(ctx, id)
	}

	m.mu.Lock()
	m.disposed = true
	if m.changeTimer != nil {
		m.changeTimer.Stop()
		m.changeTimer = nil
	}
	m.changeListeners = make(map[int]func())
	m.mu.Unlock()
	return nil
}

// List merges persisted sessions with live sessions, sorted newest first.
func (m *SessionManager) List() (SessionsResponse, error) {
	var saved []store.SessionMeta
	if m.options.Store != nil {
		list, err := m.options.Store.List(store.ListFilter{})
		if err == nil {
			if len(list) > maxSavedListed {
				list = list[:maxSavedListed]
			}
			saved = list
		}
	}

	projects := m.projects()
	rows := make(map[string]SessionSummary, len(saved)+8)
	for _, meta := range saved {
		rows[meta.ID] = summaryFromMeta(meta, projects.Sessions[meta.ID])
	}
	for _, ms := range m.Sessions() {
		rows[ms.ID] = m.summarize(ms, projects.Sessions[ms.ID])
	}

	sessions := make([]SessionSummary, 0, len(rows))
	for _, row := range rows {
		sessions = append(sessions, row)
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].UpdatedAt != sessions[j].UpdatedAt {
			return sessions[i].UpdatedAt > sessions[j].UpdatedAt
		}
		return sessions[i].ID > sessions[j].ID
	})

	workspaces := []string{}
	used := func(folder string) {
		// Nearly every folder is there already, spelled the same: that is quicker to see.
		if !slices.Contains(workspaces, folder) && !fsutil.ContainsDir(workspaces, folder) {
			workspaces = append(workspaces, folder)
		}
	}
	for _, row := range sessions {
		for _, root := range row.Roots {
			used(root.Path)
		}
	}
	var infos []ProjectInfo
	if m.options.Projects != nil {
		infos = make([]ProjectInfo, len(projects.Projects))
	}
	for i, p := range projects.Projects {
		infos[i] = projectInfo(p)
		for _, folder := range p.Folders {
			used(folder)
		}
	}
	for _, folder := range m.options.DefaultFolders {
		used(folder)
	}

	m.mu.Lock()
	var primaryCopy *string
	if m.primaryID != nil {
		p := *m.primaryID
		primaryCopy = &p
	}
	m.mu.Unlock()

	return SessionsResponse{
		Sessions:             sessions,
		Projects:             infos,
		Workspaces:           workspaces,
		Primary:              primaryCopy,
		CanCreate:            m.canCreate,
		DefaultFolders:       append([]string{}, m.options.DefaultFolders...),
		DefaultWorkspaceMode: m.effectiveDefaultWorkspaceMode(),
	}, nil
}

func summaryFromMeta(meta store.SessionMeta, projectID string) SessionSummary {
	wsMode := meta.WorkspaceMode
	if wsMode == "" {
		if meta.Cwd == "" {
			wsMode = types.WorkspaceModeNone
		} else {
			wsMode = types.WorkspaceModeCoding
		}
	}
	return SessionSummary{
		ID:            meta.ID,
		Title:         meta.Title,
		Cwd:           meta.Cwd,
		Roots:         append([]types.WorkspaceRoot{}, meta.Workspace()...),
		WorkspaceMode: wsMode,
		ForkedFrom:    meta.ForkedFrom,
		ProjectID:     projectID,
		Provider:      meta.Provider,
		Model:         meta.Model,
		CreatedAt:     meta.CreatedAt,
		UpdatedAt:     meta.UpdatedAt,
		MessageCount:  meta.MessageCount,
		Live:          false,
		Status:        "idle",
		Pending:       0,
	}
}

// Summarize builds a SessionSummary snapshot for a live ManagedSession.
func (m *SessionManager) Summarize(ms *ManagedSession) SessionSummary {
	return m.summarize(ms, m.projectOf(ms.ID))
}

func (m *SessionManager) summarize(ms *ManagedSession, projectID string) SessionSummary {
	var title string
	updatedAt := ms.CreatedAt
	var msgCount int
	forkedFrom := ms.ForkedFrom

	if ms.Recording != nil {
		info := ms.Recording.Info()
		title = info.Title
		updatedAt = info.UpdatedAt
		msgCount = info.MessageCount
		if forkedFrom == nil {
			forkedFrom = info.ForkedFrom
		}
	} else {
		m.mu.Lock()
		title = ms.title
		m.mu.Unlock()

		hist := ms.Session.History()
		msgCount = len(hist)
		var lastAt int64
		for _, msg := range hist {
			if msg.Meta != nil && msg.Meta.At > lastAt {
				lastAt = msg.Meta.At
			}
		}
		if lastAt > 0 {
			updatedAt = lastAt
		}
	}

	roots := ms.Session.Roots()
	if roots == nil {
		roots = []types.WorkspaceRoot{}
	}

	return SessionSummary{
		ID:            ms.ID,
		Title:         title,
		Cwd:           types.RootsCwd(roots),
		Roots:         roots,
		WorkspaceMode: ms.Session.WorkspaceMode(),
		ForkedFrom:    forkedFrom,
		ProjectID:     projectID,
		Provider:      ms.Session.ProviderID(),
		Model:         ms.Session.Model(),
		CreatedAt:     ms.CreatedAt,
		UpdatedAt:     updatedAt,
		MessageCount:  msgCount,
		Live:          true,
		Status:        ms.Session.Status(),
		Pending:       ms.Session.PendingApprovals(),
	}
}

// OnChange subscribes a debounced listener invoked whenever the session list or live session states change.
func (m *SessionManager) OnChange(fn func()) func() {
	m.mu.Lock()
	id := m.nextListenerID
	m.nextListenerID++
	m.changeListeners[id] = fn
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.changeListeners, id)
		m.mu.Unlock()
	}
}

// OnRemoved subscribes a listener invoked when a live session is removed (deleted or disposed).
func (m *SessionManager) OnRemoved(fn func(*ManagedSession)) func() {
	m.mu.Lock()
	id := m.nextListenerID
	m.nextListenerID++
	m.removedListeners[id] = fn
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.removedListeners, id)
		m.mu.Unlock()
	}
}

// Each invokes visit for every live session now and each future one, calling returned cleanups on removal or unsubscribe.
func (m *SessionManager) Each(visit func(sess *core.Session, id string) func()) func() {
	var cleanMu sync.Mutex
	cleanups := make(map[string]func())

	onAdded := func(ms *ManagedSession) {
		cleanup := visit(ms.Session, ms.ID)
		if cleanup != nil {
			cleanMu.Lock()
			cleanups[ms.ID] = cleanup
			cleanMu.Unlock()
		}
	}
	onRemoved := func(ms *ManagedSession) {
		cleanMu.Lock()
		fn := cleanups[ms.ID]
		delete(cleanups, ms.ID)
		cleanMu.Unlock()
		if fn != nil {
			fn()
		}
	}

	m.mu.Lock()
	addID := m.nextListenerID
	m.nextListenerID++
	remID := m.nextListenerID
	m.nextListenerID++
	m.addedListeners[addID] = onAdded
	m.removedListeners[remID] = onRemoved
	existing := make([]*ManagedSession, 0, len(m.liveOrder))
	for _, id := range m.liveOrder {
		if ms := m.live[id]; ms != nil {
			existing = append(existing, ms)
		}
	}
	m.mu.Unlock()

	for _, ms := range existing {
		onAdded(ms)
	}

	return func() {
		m.mu.Lock()
		delete(m.addedListeners, addID)
		delete(m.removedListeners, remID)
		m.mu.Unlock()

		cleanMu.Lock()
		toRun := make([]func(), 0, len(cleanups))
		for _, fn := range cleanups {
			toRun = append(toRun, fn)
		}
		cleanups = make(map[string]func())
		cleanMu.Unlock()

		for _, fn := range toRun {
			fn()
		}
	}
}

type buildSessionParams struct {
	sessionID     string
	roots         []types.WorkspaceRoot
	workspaceMode types.WorkspaceMode
	provider      string
	model         string
	history       []types.Message
	tree          *types.SessionTreeState
	forkedFrom    *types.ForkOrigin
}

func hasToolWithName(list []*core.Tool, name string) bool {
	for _, t := range list {
		if t != nil && t.Name == name {
			return true
		}
	}
	return false
}

func (m *SessionManager) build(ctx context.Context, p buildSessionParams) (*core.Session, *snapshot.Manager, error) {
	var mcpPacks []*core.CapabilityPack
	disposeMcp := func() {
		for _, mp := range mcpPacks {
			if mp.Dispose != nil {
				_ = mp.Dispose(context.Background())
			}
		}
	}

	wsMode, err := types.ResolveWorkspaceMode(p.workspaceMode, types.RootsCwd(p.roots))
	if err != nil {
		return nil, nil, &ManagerError{Code: ManagerErrInvalid, Message: err.Error()}
	}

	var packs []*core.CapabilityPack
	if m.options.Tools == nil {
		packs = tools.WorkspacePacks(wsMode, tools.CodingOptions{Roots: p.roots})
	}
	if m.options.Artifacts != nil && !hasToolWithName(m.options.Tools, "read_artifact") {
		packs = append(packs, core.CreateArtifactPack(m.options.Artifacts))
	}
	if !m.options.DisableSubagents && !hasToolWithName(m.options.Tools, "spawn_subagent") {
		packs = append(packs, core.CreateSubagentPack())
	}

	var skills []core.SkillEntry
	if !m.options.DisableSkills {
		skills = core.DiscoverSkills(core.DefaultWorkspaceSkillRoots(p.roots, m.options.SkillsDir))
	}
	instructions := core.LoadInstructions(p.roots)

	var mcpConfigs []tools.McpServerConfig
	if m.options.McpConfigFile != "" {
		cfgs, err := tools.LoadMcpConfig(m.options.McpConfigFile)
		if err != nil {
			if m.options.OnPackError != nil {
				m.options.OnPackError("mcp", err)
			}
		} else {
			mcpConfigs = append(mcpConfigs, cfgs...)
		}
	}
	if len(m.options.McpServers) > 0 {
		mcpConfigs = append(mcpConfigs, m.options.McpServers...)
	}

	if len(mcpConfigs) > 0 {
		results := make([]*core.CapabilityPack, len(mcpConfigs))
		errs := make([]error, len(mcpConfigs))
		var wg sync.WaitGroup
		wg.Add(len(mcpConfigs))
		for i, cfg := range mcpConfigs {
			go func(idx int, serverCfg tools.McpServerConfig) {
				defer wg.Done()
				results[idx], errs[idx] = tools.CreateMcpPack(ctx, serverCfg, tools.McpPackOptions{Secrets: m.options.Secrets})
			}(i, cfg)
		}
		wg.Wait()
		for i, cfg := range mcpConfigs {
			if errs[i] != nil {
				if m.options.OnPackError != nil {
					m.options.OnPackError("mcp:"+cfg.ID, errs[i])
				}
			} else if results[i] != nil {
				mcpPacks = append(mcpPacks, results[i])
			}
		}
	}
	packs = append(packs, mcpPacks...)

	var snapMgr *snapshot.Manager
	var sessionPlugins []core.Plugin
	if strings.TrimSpace(m.options.SnapshotsDir) != "" && !m.options.DisableSnapshots && p.sessionID != "" {
		snapMgr = snapshot.NewManager(snapshot.ManagerOptions{
			Dir:       m.options.SnapshotsDir,
			SessionID: p.sessionID,
		})
		sessionPlugins = append(sessionPlugins, snapshot.NewPlugin(snapMgr))
	}

	buildInfo := SessionBuildInfo{
		SessionID:     p.sessionID,
		Cwd:           types.RootsCwd(p.roots),
		Roots:         slices.Clone(p.roots),
		WorkspaceMode: wsMode,
		Provider:      p.provider,
		Model:         p.model,
		ForkedFrom:    cloneForkOriginPtr(p.forkedFrom),
	}
	for _, factory := range m.snapshotFactories() {
		list, ferr := factory(ctx, buildInfo)
		if ferr != nil {
			disposeMcp()
			return nil, nil, &ManagerError{Code: ManagerErrInvalid, Message: ferr.Error()}
		}
		for _, pl := range list {
			if pl != nil {
				sessionPlugins = append(sessionPlugins, pl)
			}
		}
	}

	if strings.TrimSpace(m.options.HooksConfigFile) != "" {
		hooksCfg, herr := core.LoadExternalHooksConfig(m.options.HooksConfigFile)
		if herr != nil {
			if m.options.OnPackError != nil {
				m.options.OnPackError("hooks", herr)
			}
		} else if m.options.ExternalHookAdapter != nil {
			for _, rule := range hooksCfg.Hooks {
				if !rule.IsEnabled() {
					continue
				}
				pl, berr := m.options.ExternalHookAdapter.BuildPlugin(rule)
				if berr != nil {
					if m.options.OnPackError != nil {
						m.options.OnPackError("hook:"+rule.ID, berr)
					}
					continue
				}
				if pl != nil {
					sessionPlugins = append(sessionPlugins, pl)
				}
			}
		}
	}

	sess, err := core.NewSession(core.SessionOptions{
		SessionID:     p.sessionID,
		Providers:     m.options.Registry,
		Provider:      p.provider,
		Model:         p.model,
		Tools:         m.options.Tools,
		Packs:         packs,
		Plugins:       sessionPlugins,
		Orchestrator:  &managerOrchestratorBridge{m: m},
		Roots:         p.roots,
		WorkspaceMode: wsMode,
		AutoApprove:   m.options.AutoApprove,
		Artifacts:     m.options.Artifacts,
		AutoCompact:   m.options.AutoCompact,
		Secrets:       m.options.Secrets,
		Instructions:  instructions,
		Skills:        skills,
		History:       p.history,
		Tree:          p.tree,
	})
	if err != nil {
		disposeMcp()
		return nil, nil, &ManagerError{Code: ManagerErrInvalid, Message: err.Error()}
	}
	return sess, snapMgr, nil
}

func (m *SessionManager) shouldSave() bool {
	if m.options.Store == nil {
		return false
	}
	if m.options.Save != nil {
		return *m.options.Save
	}
	return true
}

func (m *SessionManager) start(
	sessionID string,
	sess *core.Session,
	snapMgr *snapshot.Manager,
	pendingModel string,
) (*ManagedSession, error) {
	var rec *store.Recording
	id := sessionID
	if id == "" {
		id = store.NewSessionID()
	}
	if m.shouldSave() {
		rec = m.options.Store.Record(sess.ProviderID(), sess.Model(), sess.Roots(), store.RecordingOptions{
			ID:            id,
			OnError:       m.options.OnSaveError,
			WorkspaceMode: sess.WorkspaceMode(),
		})
		id = rec.ID
	}
	return m.add(&ManagedSession{
		ID:        id,
		Session:   sess,
		CreatedAt: time.Now().UnixMilli(),
		Recording: rec,
		Snapshots: snapMgr,

		pendingModel: pendingModel,
	})
}

func (m *SessionManager) restore(_ context.Context, id string, overrides OpenOverrides) (*ManagedSession, error) {
	st := m.options.Store
	if st == nil {
		return nil, &ManagerError{Code: ManagerErrNotFound, Message: "Sessions are not saved on this server."}
	}
	loaded, err := st.Load(id)
	if err != nil {
		return nil, toManagerError(err)
	}

	roots, wsMode, err := ResumeWorkspace(loaded.Meta, overrides.Folders, overrides.WorkspaceMode)
	if err != nil {
		return nil, err
	}

	provID, modelID, _ := ResumeChoice(loaded.Meta, m.options.Registry, m.defaultProvider(), overrides.Provider, overrides.Model)
	modelID, pendingModel := splitPendingModel(provID, modelID)
	// Not the caller's context: others may be waiting for this same opening.
	buildCtx, stopBuild := m.untilClosing(context.Background())
	defer stopBuild()
	sess, snapMgr, err := m.build(buildCtx, buildSessionParams{
		sessionID:     id,
		roots:         roots,
		workspaceMode: wsMode,
		provider:      provID,
		model:         modelID,
		history:       loaded.Messages,
		tree:          loaded.Tree,
		forkedFrom:    loaded.Meta.ForkedFrom,
	})
	if err != nil {
		return nil, err
	}

	var rec *store.Recording
	if m.shouldSave() {
		rec, err = st.Resume(sess.ProviderID(), sess.Model(), sess.Roots(), loaded.Meta, len(sess.History()), store.RecordingOptions{
			WorkspaceMode: wsMode,
			OnError:       m.options.OnSaveError,
		})
		if err != nil {
			_ = sess.Dispose(context.Background())
			return nil, toManagerError(err)
		}
	}
	return m.add(&ManagedSession{
		ID:         id,
		Session:    sess,
		CreatedAt:  loaded.Meta.CreatedAt,
		Recording:  rec,
		ForkedFrom: cloneForkOriginPtr(loaded.Meta.ForkedFrom),
		Snapshots:  snapMgr,

		title:        loaded.Meta.Title,
		pendingModel: pendingModel,
	})
}

func initialSessionTitle(sess *core.Session) string {
	for _, msg := range sess.History() {
		if t := store.TitleFromMessage(msg); t != "" {
			return t
		}
	}
	for _, node := range sess.TreeState().Nodes {
		if t := store.TitleFromMessage(node.Message); t != "" {
			return t
		}
	}
	return ""
}

// add registers a session. A manager that is shutting down disposes of it instead.
func (m *SessionManager) add(ms *ManagedSession) (*ManagedSession, error) {
	sess := ms.Session
	needsTitle := ms.Recording == nil && ms.title == ""
	offEv := sess.On(func(ev core.LoggedEvent) {
		if ev.Type == core.EventProviderChanged && ms.Recording != nil {
			ms.Recording.UpdateProvider(ev.Provider, ev.Model)
		}
		if ev.Type == core.EventWorkspaceChanged && ms.Recording != nil {
			ms.Recording.UpdateWorkspace(ev.Roots, ev.WorkspaceMode)
		}
		switch ev.Type {
		case core.EventStatus, core.EventApprovalRequest, core.EventApprovalResolved, core.EventProviderChanged, core.EventWorkspaceChanged:
			m.changed()
		}
		if ev.Type == core.EventStatus && ev.State == "idle" && m.options.Projects != nil {
			go m.afterTurn(ms) // not here: the session is still telling its listeners
		}
	})
	offMsg := sess.OnMessage(func(types.Message) { m.changed() })
	offHist := sess.OnHistoryEvent(func(ev types.HistoryEvent) {
		if ms.Recording != nil {
			ms.Recording.RecordEvent(ev, len(sess.History()))
		} else if ev.Type == types.HistoryEventMessage && ev.Node != nil {
			if t := store.TitleFromMessage(ev.Node.Message); t != "" {
				m.mu.Lock()
				if ms.title == "" {
					ms.title = t
				}
				m.mu.Unlock()
			}
		}
		m.changed()
	})
	stopFn := func() {
		offEv()
		offMsg()
		offHist()
	}

	var seedTitle string
	if needsTitle {
		seedTitle = initialSessionTitle(sess)
	}

	m.mu.Lock()
	if m.closing.Err() != nil {
		m.mu.Unlock()
		stopFn()
		if ms.Recording != nil {
			ms.Recording.Stop()
		}
		_ = sess.Dispose(context.Background())
		return nil, shuttingDown()
	}
	if needsTitle && ms.title == "" {
		ms.title = seedTitle
	}
	m.live[ms.ID] = ms
	m.liveOrder = append(m.liveOrder, ms.ID)
	if m.primaryID == nil {
		id := ms.ID
		m.primaryID = &id
	}
	m.stops[ms.ID] = stopFn
	added := make([]func(*ManagedSession), 0, len(m.addedListeners))
	for _, fn := range m.addedListeners {
		added = append(added, fn)
	}
	m.mu.Unlock()

	for _, fn := range added {
		fn(ms)
	}
	// Its project may have folders that it does not know of yet. It is of use without them.
	ctx, stop := m.untilClosing(context.Background())
	m.takeProjectFolders(ctx, ms)
	stop()
	m.changed()
	return ms, nil
}

func (m *SessionManager) stop(ctx context.Context, ms *ManagedSession) {
	sess := ms.Session
	if sess.Status() == "running" {
		sess.Abort()
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = sess.WaitForIdle(waitCtx)
		cancel()
	}
	if ms.Recording != nil {
		ms.Recording.Stop()
	}
	_ = sess.Dispose(ctx)
	m.forget(ms)
}

func (m *SessionManager) forget(ms *ManagedSession) {
	m.mu.Lock()
	cur, ok := m.live[ms.ID]
	if !ok || cur != ms {
		m.mu.Unlock()
		return
	}
	delete(m.live, ms.ID)
	for i, oid := range m.liveOrder {
		if oid == ms.ID {
			m.liveOrder = append(m.liveOrder[:i], m.liveOrder[i+1:]...)
			break
		}
	}
	stopFn := m.stops[ms.ID]
	delete(m.stops, ms.ID)
	if m.primaryID != nil && *m.primaryID == ms.ID {
		if len(m.liveOrder) > 0 {
			last := m.liveOrder[len(m.liveOrder)-1]
			m.primaryID = &last
		} else {
			m.primaryID = nil
		}
	}
	removed := make([]func(*ManagedSession), 0, len(m.removedListeners))
	for _, fn := range m.removedListeners {
		removed = append(removed, fn)
	}
	m.mu.Unlock()

	if stopFn != nil {
		stopFn()
	}
	for _, fn := range removed {
		fn(ms)
	}
	m.changed()
}

func (m *SessionManager) changed() {
	m.mu.Lock()
	if m.disposed || m.changeTimer != nil || len(m.changeListeners) == 0 {
		m.mu.Unlock()
		return
	}
	m.changeTimer = time.AfterFunc(changeDelay, func() {
		m.mu.Lock()
		m.changeTimer = nil
		listeners := make([]func(), 0, len(m.changeListeners))
		for _, fn := range m.changeListeners {
			listeners = append(listeners, fn)
		}
		m.mu.Unlock()
		for _, fn := range listeners {
			fn()
		}
	})
	m.mu.Unlock()
}

func isDirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func toManagerError(err error) *ManagerError {
	if me, ok := errors.AsType[*ManagerError](err); ok {
		return me
	}
	if se, ok := errors.AsType[*store.Error](err); ok {
		code := ManagerErrInvalid
		if se.Code == store.ErrNotFound {
			code = ManagerErrNotFound
		}
		return &ManagerError{Code: code, Message: se.Message}
	}
	return &ManagerError{Code: ManagerErrInvalid, Message: "The session could not be read."}
}

// ---- Vault SecretManager synchronization helpers -------------------------------------------------

type secretSyncHook struct {
	manager   *SessionManager
	registry  *provider.Registry
	factories map[string]provider.ProviderFactory
}

// NewSecretSyncHook creates a vault.SessionSyncHook bridging SecretManager updates to live Sessions.
func NewSecretSyncHook(manager *SessionManager, reg *provider.Registry, factories map[string]provider.ProviderFactory) vault.SessionSyncHook {
	return &secretSyncHook{
		manager:   manager,
		registry:  reg,
		factories: factories,
	}
}

func (h *secretSyncHook) ActiveProviderIDs() []string {
	sessions := h.manager.Sessions()
	seen := make(map[string]struct{}, len(sessions))
	out := make([]string, 0, len(sessions))
	for _, ms := range sessions {
		pid := ms.Session.ProviderID()
		if pid == "" {
			continue
		}
		if _, ok := seen[pid]; !ok {
			seen[pid] = struct{}{}
			out = append(out, pid)
		}
	}
	return out
}

func (h *secretSyncHook) RefreshIdleSessions(v *vault.VaultStore, cfg *vault.ProviderConfigStore) bool {
	provider.RegisterVaultProviders(h.registry, v, h.factories, cfg)
	avail := vault.FirstConfiguredProvider(v, cfg)
	waiting := false
	for _, ms := range h.manager.Sessions() {
		if ms.Session.ProviderID() == "" {
			if avail == "" {
				continue
			}
			if err := ms.Session.SwitchProvider(avail, ms.pendingModel); errors.Is(err, core.ErrTurnRunning) {
				waiting = true
			}
			continue
		}
		// A running session refuses, also one whose turn starts during the refresh; it is tried
		// again when the turn ends.
		if err := ms.Session.RefreshProvider(); errors.Is(err, core.ErrTurnRunning) {
			waiting = true
		}
	}
	return waiting
}

// TrackSecrets watches every live session so finished turns flush pending vault refreshes
// and provider switches clean up retained removed providers.
func TrackSecrets(manager *SessionManager, sm *vault.SecretManager) func() {
	if sm == nil {
		return func() {}
	}
	return manager.Each(func(sess *core.Session, _ string) func() {
		off := sess.On(func(ev core.LoggedEvent) {
			if ev.Type == core.EventStatus && ev.State == "idle" {
				sm.NotifySessionIdle()
			}
			if ev.Type == core.EventProviderChanged && sm.Config != nil && len(sm.Config.Retained()) > 0 {
				_ = sm.ReloadProviderConfig()
			}
		})
		return func() {
			off()
			if sm.Config != nil && len(sm.Config.Retained()) > 0 {
				_ = sm.ReloadProviderConfig()
			}
		}
	})
}

// ---- Orchestration plugins, Fork, Checkpoints, and Rollback ------------------------------------

func cloneForkOriginPtr(in *types.ForkOrigin) *types.ForkOrigin {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneStrPtr(in *string) *string {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func isBuiltinCommandName(name string) bool {
	switch name {
	case "send",
		"steer",
		"insert",
		"follow_up",
		"cancel_queued",
		"cancel_task",
		"approve",
		"abort",
		"retry",
		"switch",
		"compact",
		"clear",
		"branch":
		return true
	default:
		return false
	}
}

type sessionManagerHost struct {
	m      *SessionManager
	record *installedManagerPlugin
}

func (h *sessionManagerHost) RegisterSessionPluginFactory(factory SessionPluginFactory) func() {
	if factory == nil {
		return func() {}
	}
	off := h.m.registerSessionPluginFactory(factory)
	h.record.mu.Lock()
	h.record.cleanups = append(h.record.cleanups, off)
	h.record.mu.Unlock()
	return off
}

func (h *sessionManagerHost) RegisterCommand(name string, handler CommandHandler) func() {
	off := h.m.registerCommand(name, handler)
	h.record.mu.Lock()
	h.record.cleanups = append(h.record.cleanups, off)
	h.record.mu.Unlock()
	return off
}

func (h *sessionManagerHost) Sessions() []*ManagedSession   { return h.m.Sessions() }
func (h *sessionManagerHost) Get(id string) *ManagedSession { return h.m.Get(id) }
func (h *sessionManagerHost) Each(visit func(sess *core.Session, id string) func()) func() {
	return h.m.Each(visit)
}
func (h *sessionManagerHost) Create(ctx context.Context, opts CreateSessionOptions) (*ManagedSession, error) {
	return h.m.Create(ctx, opts)
}
func (h *sessionManagerHost) Fork(ctx context.Context, sourceID string, opts ForkSessionOptions) (*ManagedSession, error) {
	return h.m.Fork(ctx, sourceID, opts)
}
func (h *sessionManagerHost) PreviewRollback(ctx context.Context, sessionID string, opts RollbackSessionOptions) (core.RollbackPreview, error) {
	return h.m.PreviewRollback(ctx, sessionID, opts)
}
func (h *sessionManagerHost) Rollback(ctx context.Context, sessionID string, opts RollbackSessionOptions) (core.RollbackResult, error) {
	return h.m.Rollback(ctx, sessionID, opts)
}

func (m *SessionManager) registerSessionPluginFactory(factory SessionPluginFactory) func() {
	m.mu.Lock()
	m.nextPluginExtID++
	id := m.nextPluginExtID
	m.sessionFactories[id] = factory
	m.factoryOrder = append(m.factoryOrder, id)
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.sessionFactories, id)
		m.factoryOrder = slices.DeleteFunc(m.factoryOrder, func(fid int) bool { return fid == id })
		m.mu.Unlock()
	}
}

func (m *SessionManager) snapshotFactories() []SessionPluginFactory {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SessionPluginFactory, 0, len(m.factoryOrder))
	for _, id := range m.factoryOrder {
		if fn := m.sessionFactories[id]; fn != nil {
			out = append(out, fn)
		}
	}
	return out
}

func (m *SessionManager) registerCommand(name string, handler CommandHandler) func() {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || handler == nil || isBuiltinCommandName(trimmed) {
		return func() {}
	}
	m.mu.Lock()
	if _, exists := m.commands[trimmed]; exists {
		m.mu.Unlock()
		return func() {}
	}
	m.commands[trimmed] = handler
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.commands, trimmed)
		m.mu.Unlock()
	}
}

func (m *SessionManager) dispatchCommand(ctx context.Context, name string, cctx CommandContext) (map[string]any, bool, error) {
	m.mu.Lock()
	handler := m.commands[name]
	m.mu.Unlock()
	if handler == nil {
		return nil, false, nil
	}
	res, err := handler(ctx, cctx)
	return res, true, err
}

// InstallPlugin installs an orchestration-level ManagerPlugin onto this SessionManager.
func (m *SessionManager) InstallPlugin(ctx context.Context, p ManagerPlugin) error {
	if p == nil || strings.TrimSpace(p.ID()) == "" {
		return &ManagerError{Code: ManagerErrInvalid, Message: "Plugin id must not be empty."}
	}
	id := p.ID()

	m.mu.Lock()
	if m.disposed || m.closing.Err() != nil {
		m.mu.Unlock()
		return shuttingDown()
	}
	if _, exists := m.plugins[id]; exists {
		m.mu.Unlock()
		return &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("Manager plugin %q is already installed.", id)}
	}
	rec := &installedManagerPlugin{plugin: p}
	m.plugins[id] = rec
	m.pluginOrder = append(m.pluginOrder, id)
	m.mu.Unlock()

	host := &sessionManagerHost{m: m, record: rec}
	if err := p.Install(ctx, host); err != nil {
		cleanupManagerPluginRecord(rec)
		m.mu.Lock()
		delete(m.plugins, id)
		m.pluginOrder = slices.DeleteFunc(m.pluginOrder, func(pid string) bool { return pid == id })
		m.mu.Unlock()
		return err
	}
	return nil
}

// RemovePlugin uninstalls a ManagerPlugin by ID and cleans up its registered factories and commands.
func (m *SessionManager) RemovePlugin(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	rec, ok := m.plugins[id]
	if !ok || rec.uninstalling {
		m.mu.Unlock()
		return false, nil
	}
	rec.uninstalling = true
	delete(m.plugins, id)
	m.pluginOrder = slices.DeleteFunc(m.pluginOrder, func(pid string) bool { return pid == id })
	m.mu.Unlock()

	err := rec.plugin.Uninstall(ctx)
	cleanupManagerPluginRecord(rec)
	return true, err
}

func cleanupManagerPluginRecord(rec *installedManagerPlugin) {
	rec.mu.Lock()
	cleanups := rec.cleanups
	rec.cleanups = nil
	rec.mu.Unlock()
	for _, fn := range slices.Backward(cleanups) {
		if fn != nil {
			fn()
		}
	}
}

func nodeMapFromTree(tree *types.SessionTreeState) map[string]*types.HistoryNode {
	if tree == nil {
		return map[string]*types.HistoryNode{}
	}
	out := make(map[string]*types.HistoryNode, len(tree.Nodes))
	for i := range tree.Nodes {
		n := tree.Nodes[i]
		out[n.ID] = &n
	}
	return out
}

// snapshotOrigin tells the snapshot lookup which node a copy was made from. Compaction copies the messages it
// keeps to new nodes, which remember the node they came from in OriginID; snapshots taken before the copy exist
// only under that id.
func snapshotOrigin(nodeMap map[string]*types.HistoryNode) func(string) string {
	return func(id string) string {
		if n, ok := nodeMap[id]; ok && n != nil {
			return n.OriginID
		}
		return ""
	}
}

// branchNodeIDs is the ids of the nodes of a branch, oldest first.
func branchNodeIDs(branch []*types.HistoryNode) []string {
	ids := make([]string, len(branch))
	for i, n := range branch {
		ids[i] = n.ID
	}
	return ids
}

// resolveForkWorkspace decides where a fork works: like its source, unless something else was asked for. The history of a
// session with several folders is full of paths that start with their names, so its fork has all of them as well.
func resolveForkWorkspace(base []types.WorkspaceRoot, baseMode types.WorkspaceMode, optCwd string, optMode types.WorkspaceMode) ([]types.WorkspaceRoot, types.WorkspaceMode, error) {
	asked := strings.TrimSpace(optCwd) != ""
	mode, err := askedMode(optMode, asked)
	if err != nil {
		return nil, "", err
	}
	if mode == "" {
		mode = baseMode
		if asked && mode == types.WorkspaceModeNone {
			mode = types.WorkspaceModeCoding
		}
	}
	switch {
	case len(base) > 1 && (asked || mode == types.WorkspaceModeNone):
		return nil, "", &ManagerError{
			Code:    ManagerErrInvalid,
			Message: fmt.Sprintf("This session works in several folders (%s), and so does every fork of it.", types.RootNames(base)),
		}
	case mode == types.WorkspaceModeNone:
		return nil, mode, nil
	case asked || len(base) == 0:
		roots, err := CheckWorkspaces([]string{optCwd})
		return roots, mode, err
	}
	return base, mode, checkRoots(base)
}

// Fork clones the active linear prefix of sourceID up to opts.TargetNodeID (or current head)
// into a brand-new independent ManagedSession with provenance recorded in ForkedFrom.
func (m *SessionManager) Fork(ctx context.Context, sourceID string, opts ForkSessionOptions) (*ManagedSession, error) {
	if strings.TrimSpace(sourceID) == "" {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: "Source session id is required."}
	}
	done, err := m.admit()
	if err != nil {
		return nil, err
	}
	defer done()

	sourceLive := m.Get(sourceID)

	var (
		treePrefix       types.SessionTreeState
		resolvedTargetID *string
		baseRoots        []types.WorkspaceRoot
		baseMode         types.WorkspaceMode
		baseProv         string
		baseModel        string
	)

	if sourceLive != nil {
		if err := sourceLive.Session.RunBeforeForkHooks(ctx, opts.TargetNodeID); err != nil {
			return nil, &ManagerError{Code: ManagerErrInvalid, Message: err.Error()}
		}
		treePrefix, resolvedTargetID, err = sourceLive.Session.ExportForkPrefix(opts.TargetNodeID)
		if err != nil {
			return nil, &ManagerError{Code: ManagerErrInvalid, Message: err.Error()}
		}
		baseRoots = sourceLive.Session.Roots()
		baseMode = sourceLive.Session.WorkspaceMode()
		baseProv = sourceLive.Session.ProviderID()
		baseModel = sourceLive.Session.Model()
	} else {
		if m.options.Store == nil {
			return nil, &ManagerError{Code: ManagerErrNotFound, Message: "No such session."}
		}
		loaded, lerr := m.options.Store.Load(sourceID)
		if lerr != nil {
			return nil, toManagerError(lerr)
		}
		nodeMap := nodeMapFromTree(loaded.Tree)
		if opts.TargetNodeID != nil && *opts.TargetNodeID != "" {
			if _, ok := nodeMap[*opts.TargetNodeID]; !ok {
				return nil, &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("Unknown checkpoint: %s", *opts.TargetNodeID)}
			}
			t := *opts.TargetNodeID
			resolvedTargetID = &t
		} else if loaded.Tree != nil && loaded.Tree.HeadID != nil {
			h := *loaded.Tree.HeadID
			resolvedTargetID = &h
		}
		if resolvedTargetID != nil {
			branch, _ := types.ReconstructBranchHistory(nodeMap, resolvedTargetID)
			treePrefix = core.CloneTreePrefix(branch)
		}
		baseRoots = loaded.Meta.Workspace()
		baseMode = loaded.Meta.WorkspaceMode
		baseProv = loaded.Meta.Provider
		baseModel = loaded.Meta.Model
	}

	roots, wsMode, err := resolveForkWorkspace(baseRoots, baseMode, opts.Cwd, opts.WorkspaceMode)
	if err != nil {
		return nil, err
	}

	provID := opts.Provider
	origProv := baseProv
	if provID == "" {
		if baseProv != "" && m.options.Registry != nil && m.options.Registry.Has(baseProv) {
			provID = baseProv
		} else {
			provID = m.defaultProvider()
		}
	}
	if provID != "" && (m.options.Registry == nil || !m.options.Registry.Has(provID)) {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("Unknown provider %q.", provID)}
	}
	if provID == "" && opts.Model != "" {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: "Model cannot be set without a provider."}
	}
	modelID := opts.Model
	if modelID == "" && provID != "" && provID == origProv {
		modelID = baseModel
	}

	origin := types.ForkOrigin{
		SessionID: sourceID,
		At:        time.Now().UnixMilli(),
	}
	if resolvedTargetID != nil {
		origin.NodeID = *resolvedTargetID
	}

	prefixNodeMap := nodeMapFromTree(&treePrefix)
	_, histMsgs := types.ReconstructBranchHistory(prefixNodeMap, treePrefix.HeadID)

	newID := store.NewSessionID()
	buildCtx, stopBuild := m.untilClosing(ctx)
	defer stopBuild()
	sess, snapMgr, err := m.build(buildCtx, buildSessionParams{
		sessionID:     newID,
		roots:         roots,
		workspaceMode: wsMode,
		provider:      provID,
		model:         modelID,
		history:       histMsgs,
		tree:          &treePrefix,
		forkedFrom:    &origin,
	})
	if err != nil {
		return nil, err
	}

	var rec *store.Recording
	if m.shouldSave() {
		rec, err = m.options.Store.CreateFork(sess.ProviderID(), sess.Model(), sess.Roots(), treePrefix, origin, store.RecordingOptions{
			ID:            newID,
			OnError:       m.options.OnSaveError,
			WorkspaceMode: wsMode,
			ForkedFrom:    &origin,
		})
		if err != nil {
			_ = sess.Dispose(context.Background())
			return nil, toManagerError(err)
		}
	}

	if p := m.projectOf(sourceID); p != "" {
		_ = m.assignProject(newID, p) // the fork is of use outside the project too
	}
	ms, err := m.add(&ManagedSession{
		ID:         newID,
		Session:    sess,
		CreatedAt:  origin.At,
		Recording:  rec,
		ForkedFrom: cloneForkOriginPtr(&origin),
		Snapshots:  snapMgr,
	})
	if err != nil {
		return nil, err
	}
	if sourceLive != nil {
		sourceLive.Session.RunAfterForkHooks(ctx, ms.ID, resolvedTargetID)
	}
	return ms, nil
}

// Checkpoints returns the session's conversation timeline enriched with workspace snapshot metadata.
func (m *SessionManager) Checkpoints(sessionID string) (CheckpointsResponse, error) {
	ms := m.Get(sessionID)
	if ms == nil {
		return CheckpointsResponse{}, &ManagerError{Code: ManagerErrNotFound, Message: "No such session."}
	}
	tree := ms.Session.TreeState()
	cps := ms.Session.Checkpoints()
	if cps == nil {
		cps = []types.CheckpointInfo{}
	}
	if ms.Snapshots != nil && strings.TrimSpace(ms.Session.Cwd()) != "" {
		nodeMap := nodeMapFromTree(&tree)
		for i := range cps {
			id := cps[i].ID
			branch, _ := types.ReconstructBranchHistory(nodeMap, &id)
			mode := types.RollbackAfter
			if cps[i].Role == "user" {
				mode = types.RollbackBefore
			}
			if meta, ok := ms.Snapshots.LookupForRollbackWith(branchNodeIDs(branch), id, mode, snapshotOrigin(nodeMap)); ok {
				cps[i].HasSnapshot = true
				cps[i].SnapshotBackend = meta.Backend()
				cps[i].SnapshotPartial = meta.Partial()
				cps[i].SnapshotWarnings = meta.Warnings()
			}
		}
	}
	return CheckpointsResponse{
		HeadID:      tree.HeadID,
		Checkpoints: cps,
	}, nil
}

type rollbackPlan struct {
	scope           types.RollbackScope
	mode            types.RollbackMode
	targetHeadID    *string
	droppedMessages int
	hasSnap         bool
	snap            snapshot.SnapshotMeta
}

func (m *SessionManager) resolveRollbackPlan(ms *ManagedSession, opts RollbackSessionOptions) (rollbackPlan, error) {
	tree := ms.Session.TreeState()
	nodeMap := nodeMapFromTree(&tree)

	var normTarget *string
	var targetNode *types.HistoryNode
	if opts.TargetID != nil && strings.TrimSpace(*opts.TargetID) != "" {
		id := *opts.TargetID
		n, ok := nodeMap[id]
		if !ok {
			return rollbackPlan{}, &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("Unknown checkpoint: %s", id)}
		}
		targetNode = n
		normTarget = &id
	}

	mode := opts.Mode
	if mode != "" {
		parsed, ok := types.ParseRollbackMode(string(mode))
		if !ok {
			return rollbackPlan{}, &ManagerError{Code: ManagerErrInvalid, Message: "Invalid rollback mode (expected before or after)."}
		}
		mode = parsed
	} else if targetNode != nil && targetNode.Message.Role == "user" {
		mode = types.RollbackBefore
	} else {
		mode = types.RollbackAfter
	}

	scope := opts.Scope
	if scope != "" {
		parsed, ok := types.ParseRollbackScope(string(scope))
		if !ok {
			return rollbackPlan{}, &ManagerError{Code: ManagerErrInvalid, Message: "Invalid rollback scope (expected conversation, workspace, or both)."}
		}
		scope = parsed
	} else if strings.TrimSpace(ms.Session.Cwd()) != "" && ms.Snapshots != nil {
		scope = types.RollbackBoth
	} else {
		scope = types.RollbackConversation
	}

	var targetHeadID *string
	if normTarget != nil {
		if mode == types.RollbackBefore {
			targetHeadID = cloneStrPtr(targetNode.ParentID)
		} else {
			targetHeadID = cloneStrPtr(normTarget)
		}
	}

	curBranch, _ := types.ReconstructBranchHistory(nodeMap, tree.HeadID)
	var nextBranch []*types.HistoryNode
	if scope == types.RollbackWorkspace {
		nextBranch = curBranch
		targetHeadID = cloneStrPtr(tree.HeadID)
	} else {
		nextBranch, _ = types.ReconstructBranchHistory(nodeMap, targetHeadID)
	}

	keepSet := make(map[string]struct{}, len(nextBranch))
	for _, n := range nextBranch {
		keepSet[n.ID] = struct{}{}
	}
	dropped := 0
	for _, n := range curBranch {
		if _, kept := keepSet[n.ID]; !kept {
			dropped++
		}
	}

	var snapLookupBranch []*types.HistoryNode
	targetIDStr := ""
	if normTarget != nil {
		targetIDStr = *normTarget
		snapLookupBranch, _ = types.ReconstructBranchHistory(nodeMap, normTarget)
	} else {
		snapLookupBranch = curBranch
	}
	var snapMeta snapshot.SnapshotMeta
	hasSnap := false
	if ms.Snapshots != nil && strings.TrimSpace(ms.Session.Cwd()) != "" {
		snapMeta, hasSnap = ms.Snapshots.LookupForRollbackWith(branchNodeIDs(snapLookupBranch), targetIDStr, mode, snapshotOrigin(nodeMap))
	}

	return rollbackPlan{
		scope:           scope,
		mode:            mode,
		targetHeadID:    targetHeadID,
		droppedMessages: dropped,
		hasSnap:         hasSnap,
		snap:            snapMeta,
	}, nil
}

func mergeUniqueWarnings(lists ...[]string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, list := range lists {
		for _, w := range list {
			if w == "" {
				continue
			}
			if _, ok := seen[w]; ok {
				continue
			}
			seen[w] = struct{}{}
			out = append(out, w)
		}
	}
	return out
}

// PreviewRollback computes the conversation and workspace file impact of a rollback without modifying state.
func (m *SessionManager) PreviewRollback(ctx context.Context, sessionID string, opts RollbackSessionOptions) (core.RollbackPreview, error) {
	ms := m.Get(sessionID)
	if ms == nil {
		return core.RollbackPreview{}, &ManagerError{Code: ManagerErrNotFound, Message: "No such session."}
	}
	plan, err := m.resolveRollbackPlan(ms, opts)
	if err != nil {
		return core.RollbackPreview{}, err
	}

	files := []core.RollbackFileChange{}
	var warnings []string
	var backend *types.SnapshotBackendKind
	workspaceAvailable := false
	partial := false

	if plan.hasSnap {
		be := plan.snap.Backend()
		backend = &be
		partial = plan.snap.Partial()
		warnings = mergeUniqueWarnings(plan.snap.Warnings())
		changes, derr := ms.Snapshots.PreviewRestore(ctx, ms.Session.Roots(), plan.snap)
		if derr != nil {
			warnings = mergeUniqueWarnings(warnings, []string{derr.Error()})
		} else {
			workspaceAvailable = true
			partial = partial || changes.Partial
			for _, e := range changes.Files {
				files = append(files, core.RollbackFileChange{
					Path:   e.Path,
					Action: string(e.Action),
				})
			}
			warnings = mergeUniqueWarnings(warnings, changes.Warnings)
		}
	} else if plan.scope != types.RollbackConversation {
		warnings = []string{"No workspace snapshot is available for this checkpoint."}
	}

	return core.RollbackPreview{
		TargetHeadID:       plan.targetHeadID,
		Scope:              plan.scope,
		Mode:               plan.mode,
		DroppedMessages:    plan.droppedMessages,
		WorkspaceAvailable: workspaceAvailable,
		Backend:            backend,
		Partial:            partial,
		Warnings:           warnings,
		Files:              files,
	}, nil
}

// Rollback atomically rewinds conversation history and/or workspace files to a checkpoint.
func (m *SessionManager) Rollback(ctx context.Context, sessionID string, opts RollbackSessionOptions) (core.RollbackResult, error) {
	ms := m.Get(sessionID)
	if ms == nil {
		return core.RollbackResult{}, &ManagerError{Code: ManagerErrNotFound, Message: "No such session."}
	}
	plan, err := m.resolveRollbackPlan(ms, opts)
	if err != nil {
		return core.RollbackResult{}, err
	}

	if plan.scope != types.RollbackConversation && !plan.hasSnap {
		msg := "No workspace snapshot is available for this checkpoint."
		if plan.scope == types.RollbackBoth {
			msg = "No workspace snapshot is available for this checkpoint; use conversation-only rollback instead."
		}
		return core.RollbackResult{}, &ManagerError{Code: ManagerErrInvalid, Message: msg}
	}

	if herr := ms.Session.RunBeforeRollbackHooks(ctx, opts.TargetID, plan.mode, plan.scope); herr != nil {
		return core.RollbackResult{}, &ManagerError{Code: ManagerErrInvalid, Message: herr.Error()}
	}

	restoredFiles := []core.RollbackFileChange{}
	var warnings []string
	var undoID string
	var applyWorkspace func() (string, error)

	if plan.scope != types.RollbackConversation {
		applyWorkspace = func() (string, error) {
			res, rerr := ms.Snapshots.Restore(ctx, ms.Session.Roots(), plan.snap)
			if rerr != nil {
				return "", rerr
			}
			undoID = res.UndoSnapshotID
			for _, f := range res.RestoredFiles {
				restoredFiles = append(restoredFiles, core.RollbackFileChange{
					Path:   f.Path,
					Action: string(f.Action),
				})
			}
			warnings = mergeUniqueWarnings(warnings, plan.snap.Warnings(), res.Warnings)
			if plan.scope == types.RollbackWorkspace {
				return fmt.Sprintf("Restored %d workspace file(s) from snapshot.", len(restoredFiles)), nil
			}
			return fmt.Sprintf("Rolled back conversation and restored %d workspace file(s).", len(restoredFiles)), nil
		}
	}

	if rerr := ms.Session.RollbackTimeline(ctx, plan.targetHeadID, plan.scope, applyWorkspace); rerr != nil {
		if errors.Is(rerr, core.ErrTurnRunning) {
			return core.RollbackResult{}, &ManagerError{Code: ManagerErrConflict, Message: rerr.Error()}
		}
		return core.RollbackResult{}, &ManagerError{Code: ManagerErrInvalid, Message: rerr.Error()}
	}

	finalHead := ms.Session.TreeState().HeadID
	ms.Session.RunAfterRollbackHooks(ctx, finalHead, plan.mode, plan.scope, len(restoredFiles))
	m.changed()

	undoNote := ""
	if undoID != "" {
		undoNote = fmt.Sprintf("Saved pre-rollback safety snapshot %s.", undoID)
	}
	return core.RollbackResult{
		HeadID:             finalHead,
		Scope:              plan.scope,
		Mode:               plan.mode,
		RestoredFiles:      restoredFiles,
		UndoSnapshotID:     undoID,
		UndoCheckpointNote: undoNote,
		Warnings:           warnings,
	}, nil
}
