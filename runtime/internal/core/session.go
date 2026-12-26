package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	maxEventLog    = 5000
	maxRequestLog  = 300 // request_* events, three for each request
	maxToolOutput  = 30000
	defaultMaxStep = 30
)

var previewWSRe = regexp.MustCompile(`\s+`)

// SessionOptions configures NewSession.
type SessionOptions struct {
	SessionID    string
	Providers    types.ProviderLookup
	Provider     string
	Model        string
	Tools        []*Tool
	Packs        []*CapabilityPack
	Plugins      []Plugin
	Orchestrator OrchestratorBridge
	// Roots are the folders the session works in, none in `none` mode.
	Roots              []types.WorkspaceRoot
	WorkspaceMode      types.WorkspaceMode
	System             string
	Instructions       []InstructionFile
	AutoApprove        []Risk
	Policy             ApprovalPolicy
	Hooks              []SessionHooks
	TransformContext   []ContextTransform
	ConvertToLlm       ConvertToLlm
	AutoCompact        *AutoCompactOptions
	Artifacts          types.ArtifactStore
	ArtifactThreshold  int
	Resources          map[string]any
	Skills             []SkillEntry
	Secrets            types.SecretResolver
	MaxSteps           int
	SubagentDepth      int
	MaxSubagentDepth   *int
	MaxConcurrentTasks int
	History            []types.Message
	Tree               *types.SessionTreeState
}

// Session is the provider-neutral headless Agent microkernel.
type Session struct {
	mu sync.Mutex

	history           []types.Message
	nodes             map[string]*types.HistoryNode
	nodeOrder         []string
	headID            *string
	log               []LoggedEvent
	requestLog        []LoggedEvent // request_* events; unlike log, it outlives a rewrite of the history
	requestTotals     RequestTotals
	turnStep          *int // the step of the latest request since the last user message; nil before it and between turns
	seq               int64
	running           bool
	turnCancel        context.CancelFunc
	idleCh            chan struct{}
	live              *liveBuffer
	liveTools         map[string]types.LiveToolState
	liveToolOrder     []string
	steerQueue        []types.QueuedInput
	insertQueue       []types.QueuedInput
	followUpQueue     []types.QueuedInput
	queueSeq          int64
	pending           map[string]chan ApprovalResponse
	pendingEvents     map[string]KernelEvent
	pendingOrder      []string
	rememberedApprove map[string]struct{}

	// rewrite is closed once the Clear or Branch under way is done; nil when none is. No turn starts
	// meanwhile.
	rewrite chan struct{}

	outbox     []delivery // events with their Seq that still have to reach the listeners
	delivering bool       // a goroutine is handing the outbox to the listeners

	eventListeners   map[int]func(LoggedEvent)
	messageListeners map[int]func(types.Message)
	historyListeners map[int]func(types.HistoryEvent)
	nextSubID        int

	sessionID         string
	orchestrator      OrchestratorBridge
	toolRegistry      *ToolRegistry
	policy            ApprovalPolicy
	hooks             []hookEntry
	contextTransforms []transformEntry
	policies          []policyEntry
	nextExtID         int
	plugins           map[string]*installedPlugin
	pluginOrder       []string
	convertToLlm      ConvertToLlm
	autoCompact       *AutoCompactOptions
	clearedCalls      map[string]struct{} // tool calls whose results requests to the model show as placeholders
	artifacts         types.ArtifactStore
	artifactThreshold int
	lastContextTokens int
	baseResources     map[string]any
	secrets           types.SecretResolver
	taskManager       *TaskManager
	subagentDepth     int
	maxSubagentDepth  int
	disposed          bool
	maxSteps          int
	baseSystem        string
	customSystem      bool
	rawInstructions   []InstructionFile
	instructions      []types.InstructionInfo
	rawSkills         []SkillEntry
	skills            []types.SkillInfo

	registry      types.ProviderLookup
	provider      types.Provider
	model         string
	modelPinned   bool
	roots         []types.WorkspaceRoot // replaced as a whole, never changed in place
	workspaceMode types.WorkspaceMode
}

// unsetProvider is used when a session starts with no configured provider/model.
type unsetProvider struct{}

func (unsetProvider) ID() string           { return "" }
func (unsetProvider) DefaultModel() string { return "" }
func (unsetProvider) RunTurn(context.Context, types.TurnRequest, func(types.StreamEvent)) (types.TurnResult, error) {
	return types.TurnResult{}, errors.New("No model configured. Unlock the vault if it is locked, or configure a provider in Settings or with `albiagent keys set <provider>`.")
}

// NewSession constructs and initializes a Session, optionally restoring history/tree without emitting HistoryEvents.
func NewSession(opts SessionOptions) (*Session, error) {
	if opts.Policy != nil && opts.AutoApprove != nil {
		return nil, errors.New("Pass either policy or autoApprove, not both.")
	}
	if opts.Providers == nil {
		return nil, errors.New("Providers registry is required.")
	}
	wsMode, err := types.ResolveWorkspaceMode(opts.WorkspaceMode, types.RootsCwd(opts.Roots))
	if err != nil {
		return nil, err
	}
	if err := types.CheckRoots(opts.Roots); err != nil {
		return nil, err
	}
	var prov types.Provider
	var model string
	var modelPinned bool
	if opts.Provider == "" {
		if opts.Model != "" {
			return nil, errors.New("Model cannot be set without a provider.")
		}
		prov = unsetProvider{}
	} else {
		var getErr error
		prov, getErr = opts.Providers.Get(opts.Provider)
		if getErr != nil {
			return nil, getErr
		}
		model = opts.Model
		modelPinned = opts.Model != ""
		if model == "" {
			model = prov.DefaultModel()
		}
	}

	toolReg, err := NewToolRegistry(opts.Tools, opts.Packs)
	if err != nil {
		return nil, err
	}

	policy := opts.Policy
	if policy == nil {
		auto := opts.AutoApprove
		if auto == nil {
			auto = []Risk{RiskRead}
		}
		policy = CreateRiskPolicy(auto...)
	}

	convertFn := opts.ConvertToLlm
	if convertFn == nil {
		convertFn = DefaultConvertToLlm
	}

	artThresh := opts.ArtifactThreshold
	if artThresh <= 0 {
		artThresh = maxToolOutput
	}
	maxSteps := opts.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxStep
	}
	maxSubagentDepth := DefaultMaxSubagentDepth
	if opts.MaxSubagentDepth != nil {
		maxSubagentDepth = *opts.MaxSubagentDepth
	}

	instInfos := make([]types.InstructionInfo, len(opts.Instructions))
	rawInst := make([]InstructionFile, len(opts.Instructions))
	for i, f := range opts.Instructions {
		rawInst[i] = f
		instInfos[i] = f.Info()
	}

	rawSkills := make([]SkillEntry, len(opts.Skills))
	copy(rawSkills, opts.Skills)
	skills := make([]types.SkillInfo, len(rawSkills))
	for i, sk := range rawSkills {
		skills[i] = sk.SkillInfo
	}
	if len(rawSkills) > 0 && !toolReg.Has("read_skill") && !slices.Contains(toolReg.PackIDs(), "skills") {
		if err := toolReg.Mount(CreateSkillsPack(rawSkills)); err != nil {
			return nil, err
		}
	}

	baseSystem := opts.System
	customSystem := baseSystem != ""
	if baseSystem == "" {
		baseSystem = fmt.Sprintf(
			"You are Albiagent, a careful general-purpose agent (platform: %s). Use the provided tools when helpful. Be concise.",
			runtime.GOOS,
		)
	}

	sessID := strings.TrimSpace(opts.SessionID)
	if sessID == "" {
		sessID = newHistoryID()
	}

	s := &Session{
		sessionID:         sessID,
		orchestrator:      opts.Orchestrator,
		nodes:             make(map[string]*types.HistoryNode),
		liveTools:         make(map[string]types.LiveToolState),
		pending:           make(map[string]chan ApprovalResponse),
		pendingEvents:     make(map[string]KernelEvent),
		rememberedApprove: make(map[string]struct{}),
		eventListeners:    make(map[int]func(LoggedEvent)),
		messageListeners:  make(map[int]func(types.Message)),
		historyListeners:  make(map[int]func(types.HistoryEvent)),
		plugins:           make(map[string]*installedPlugin),
		toolRegistry:      toolReg,
		policy:            policy,
		convertToLlm:      convertFn,
		autoCompact:       opts.AutoCompact,
		artifacts:         opts.Artifacts,
		artifactThreshold: artThresh,
		baseResources:     maps.Clone(opts.Resources),
		secrets:           opts.Secrets,
		maxSteps:          maxSteps,
		subagentDepth:     opts.SubagentDepth,
		maxSubagentDepth:  maxSubagentDepth,
		baseSystem:        baseSystem,
		customSystem:      customSystem,
		rawInstructions:   rawInst,
		instructions:      instInfos,
		rawSkills:         rawSkills,
		skills:            skills,
		registry:          opts.Providers,
		provider:          prov,
		model:             model,
		modelPinned:       modelPinned,
		roots:             slices.Clone(opts.Roots),
		workspaceMode:     wsMode,
	}
	for _, h := range opts.Hooks {
		s.addHook(h)
	}
	for _, t := range opts.TransformContext {
		s.addContextTransform(t)
	}

	s.taskManager = NewTaskManager(TaskManagerOptions{
		MaxConcurrent: opts.MaxConcurrentTasks,
		Callbacks: TaskManagerCallbacks{
			OnStart: func(task types.BackgroundTaskState) {
				cp := task
				s.emit(KernelEvent{Type: EventTaskStart, Task: &cp})
			},
			OnUpdate: func(id string, progress *string, text string) {
				s.emit(KernelEvent{
					Type:            EventTaskUpdate,
					ID:              id,
					TaskProgressStr: progress,
					Text:            text,
				})
			},
			OnEnd: func(task types.BackgroundTaskState) {
				cp := task
				s.emit(KernelEvent{Type: EventTaskEnd, Task: &cp})
			},
			OnDeliver: func(mode types.TaskDeliveryMode, message string) {
				s.mu.Lock()
				disposed := s.disposed
				s.mu.Unlock()
				if disposed {
					return
				}
				switch mode {
				case types.TaskDeliverSteer:
					_, _ = s.Steer(message)
				case types.TaskDeliverInsert:
					_, _ = s.Insert(message, InsertOptions{Source: "task"})
				default:
					_, _ = s.FollowUp(message)
				}
			},
			OffloadOutput: func(ctx context.Context, label, text string) (string, error) {
				if s.artifacts == nil {
					return text, nil
				}
				meta, err := s.artifacts.Put(ctx, types.ArtifactPutInput{
					Data:     []byte(text),
					MimeType: "text/plain",
					Summary:  "Task output: " + label,
				})
				if err != nil {
					return "", err
				}
				preview := sliceRunes(text, 4000)
				return fmt.Sprintf(
					"%s\n…[task output offloaded to artifact %s (%d bytes); use read_artifact(id=%q, offset=0) to inspect]",
					preview, meta.ID, meta.Bytes, meta.ID,
				), nil
			},
		},
	})

	if opts.Tree != nil {
		for _, node := range opts.Tree.Nodes {
			cp := node
			s.nodes[cp.ID] = &cp
			s.nodeOrder = append(s.nodeOrder, cp.ID)
		}
		if opts.Tree.HeadID != nil {
			h := *opts.Tree.HeadID
			s.headID = &h
		}
		_, msgs := types.ReconstructBranchHistory(s.nodes, s.headID)
		s.history = append(s.history, msgs...)
	} else if len(opts.History) > 0 {
		var prevID *string
		baseAt := time.Now().UnixMilli()
		for _, raw := range opts.History {
			cp := raw
			id := cp.ID
			if id == "" {
				id = newHistoryID()
			}
			at := baseAt
			if cp.Meta != nil && cp.Meta.At != 0 {
				at = cp.Meta.At
			}
			var parentCopy *string
			if prevID != nil {
				p := *prevID
				parentCopy = &p
			}
			node := &types.HistoryNode{
				ID:          id,
				ParentID:    parentCopy,
				At:          at,
				Message:     cp,
				ResetBranch: cp.Kind == "compaction",
			}
			s.nodes[id] = node
			s.nodeOrder = append(s.nodeOrder, id)
			s.history = append(s.history, cp)
			pNext := id
			prevID = &pNext
		}
		s.headID = prevID
	}

	if len(s.history) > 0 {
		rebuilt := EventsFromHistory(s.history, func(name string) Risk {
			if t, ok := s.toolRegistry.Get(name); ok {
				return t.Risk
			}
			return RiskUnknown
		})
		for _, ev := range rebuilt {
			s.appendEventLocked(ev)
		}
	}

	for _, p := range opts.Plugins {
		if err := s.UsePlugin(context.Background(), p); err != nil {
			_ = s.Dispose(context.Background())
			return nil, err
		}
	}

	return s, nil
}

func (s *Session) SessionID() string {
	return s.sessionID
}

func (s *Session) HeadID() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.headID == nil {
		return nil
	}
	h := *s.headID
	return &h
}

func (s *Session) Orchestrator() OrchestratorBridge {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orchestrator
}

func (s *Session) SetOrchestrator(bridge OrchestratorBridge) {
	s.mu.Lock()
	s.orchestrator = bridge
	s.mu.Unlock()
}

func (s *Session) EmitNotice(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	s.emit(KernelEvent{Type: EventNotice, Text: text})
}

func (s *Session) ProviderID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.provider.ID()
}

func (s *Session) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.model
}

func (s *Session) WorkspaceMode() types.WorkspaceMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspaceMode
}

func (s *Session) Status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return "running"
	}
	return "idle"
}

func (s *Session) History() []types.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]types.Message, len(s.history))
	copy(out, s.history)
	return out
}

func (s *Session) Tools() []*Tool {
	return s.toolRegistry.List()
}

func (s *Session) Packs() []string {
	return s.toolRegistry.PackIDs()
}

func (s *Session) PendingApprovals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pendingEvents)
}

func (s *Session) CanRetry() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canRetryLocked()
}

func (s *Session) canRetryLocked() bool {
	if s.running || len(s.history) == 0 {
		return false
	}
	last := s.history[len(s.history)-1]
	return last.Role == "user" && last.Kind != "compaction" && last.Kind != "notice"
}

// On subscribes listener to the session's events, under the same rules as SnapshotAndSubscribe.
func (s *Session) On(listener func(LoggedEvent)) func() {
	s.mu.Lock()
	id := s.nextSubID
	s.nextSubID++
	s.eventListeners[id] = listener
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.eventListeners, id)
		s.mu.Unlock()
	}
}

func (s *Session) OnMessage(listener func(types.Message)) func() {
	s.mu.Lock()
	id := s.nextSubID
	s.nextSubID++
	s.messageListeners[id] = listener
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.messageListeners, id)
		s.mu.Unlock()
	}
}

func (s *Session) OnHistoryEvent(listener func(types.HistoryEvent)) func() {
	s.mu.Lock()
	id := s.nextSubID
	s.nextSubID++
	s.historyListeners[id] = listener
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.historyListeners, id)
		s.mu.Unlock()
	}
}

func (s *Session) Queues() QueuesSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queuesLocked()
}

func (s *Session) queuesLocked() QueuesSnapshot {
	steer := make([]types.QueuedInput, len(s.steerQueue))
	copy(steer, s.steerQueue)
	insert := make([]types.QueuedInput, len(s.insertQueue))
	copy(insert, s.insertQueue)
	follow := make([]types.QueuedInput, len(s.followUpQueue))
	copy(follow, s.followUpQueue)
	return QueuesSnapshot{Steer: steer, Insert: insert, FollowUp: follow}
}

func (s *Session) Checkpoints() []types.CheckpointInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	activeNodes, _ := types.ReconstructBranchHistory(s.nodes, s.headID)
	activeSet := make(map[string]struct{}, len(activeNodes))
	for _, n := range activeNodes {
		activeSet[n.ID] = struct{}{}
	}
	hasChild := make(map[string]bool, len(s.nodeOrder))
	for _, id := range s.nodeOrder {
		if n := s.nodes[id]; n != nil && n.ParentID != nil && *n.ParentID != "" {
			hasChild[*n.ParentID] = true
		}
	}
	out := make([]types.CheckpointInfo, 0, len(s.nodeOrder))
	for _, id := range s.nodeOrder {
		n := s.nodes[id]
		if n == nil {
			continue
		}
		kind := n.Message.Kind
		if kind == "" {
			kind = "message"
		}
		_, isActive := activeSet[id]
		out = append(out, types.CheckpointInfo{
			ID:          n.ID,
			ParentID:    n.ParentID,
			At:          n.At,
			Role:        n.Message.Role,
			Kind:        kind,
			Preview:     messagePreview(n.Message),
			Active:      isActive,
			IsBranchTip: !hasChild[n.ID],
		})
	}
	return out
}

// ExportForkPrefix returns a deep-cloned linear branch prefix up to targetID (or the active head when nil).
func (s *Session) ExportForkPrefix(targetID *string) (types.SessionTreeState, *string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var resolvedID *string
	if targetID != nil {
		if _, ok := s.nodes[*targetID]; !ok {
			return types.SessionTreeState{}, nil, fmt.Errorf("Unknown checkpoint: %s", *targetID)
		}
		idCopy := *targetID
		resolvedID = &idCopy
	} else if s.headID != nil {
		idCopy := *s.headID
		resolvedID = &idCopy
	}
	if resolvedID == nil {
		return types.SessionTreeState{}, nil, nil
	}

	branch, _ := types.ReconstructBranchHistory(s.nodes, resolvedID)
	return CloneTreePrefix(branch), resolvedID, nil
}

// CloneTreePrefix deep-clones a reconstructed linear branch segment into a self-contained SessionTreeState.
func CloneTreePrefix(branch []*types.HistoryNode) types.SessionTreeState {
	if len(branch) == 0 {
		return types.SessionTreeState{}
	}
	clonedNodes := make([]types.HistoryNode, 0, len(branch))
	var prevID *string
	for i, n := range branch {
		cp := cloneHistoryNode(n)
		if i == 0 {
			cp.ParentID = nil
		} else {
			p := *prevID
			cp.ParentID = &p
		}
		clonedNodes = append(clonedNodes, cp)
		nextID := cp.ID
		prevID = &nextID
	}
	return types.SessionTreeState{HeadID: prevID, Nodes: clonedNodes}
}

func (s *Session) TreeState() types.SessionTreeState {
	s.mu.Lock()
	defer s.mu.Unlock()
	var headCopy *string
	if s.headID != nil {
		h := *s.headID
		headCopy = &h
	}
	nodes := make([]types.HistoryNode, 0, len(s.nodeOrder))
	for _, id := range s.nodeOrder {
		if n := s.nodes[id]; n != nil {
			nodes = append(nodes, *n)
		}
	}
	return types.SessionTreeState{HeadID: headCopy, Nodes: nodes}
}

func (s *Session) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

// SnapshotAndSubscribe atomically captures the current Session snapshot and subscribes listener
// under one lock so SSE clients neither miss nor duplicate events across attach. Listeners are called
// one event at a time in Seq order. One may call back into the session, but must not run a turn itself
// (Send, Retry, Compact): such a turn waits for its events to be delivered, which waits for the listener.
func (s *Session) SnapshotAndSubscribe(listener func(LoggedEvent)) (Snapshot, func()) {
	s.mu.Lock()
	snap := s.snapshotLocked()
	id := s.nextSubID
	s.nextSubID++
	s.eventListeners[id] = listener
	s.mu.Unlock()
	return snap, func() {
		s.mu.Lock()
		delete(s.eventListeners, id)
		s.mu.Unlock()
	}
}

func (s *Session) snapshotLocked() Snapshot {
	logCopy := make([]LoggedEvent, len(s.log))
	copy(logCopy, s.log)

	var liveCopy *LiveDraft
	if s.live != nil {
		liveCopy = s.live.draft()
	}

	liveTools := make([]types.LiveToolState, 0, len(s.liveToolOrder))
	for _, id := range s.liveToolOrder {
		if lt, ok := s.liveTools[id]; ok {
			liveTools = append(liveTools, lt)
		}
	}

	pending := make([]KernelEvent, 0, len(s.pendingOrder))
	for _, id := range s.pendingOrder {
		if ev, ok := s.pendingEvents[id]; ok {
			pending = append(pending, ev)
		}
	}

	q := s.queuesLocked()
	status := "idle"
	if s.running {
		status = "running"
	}

	return Snapshot{
		Log:           logCopy,
		Requests:      slices.Clone(s.requestLog),
		Step:          s.turnStep,
		Live:          liveCopy,
		LiveTools:     liveTools,
		Queues:        &q,
		Tasks:         s.taskManager.List(),
		Status:        status,
		Provider:      s.provider.ID(),
		Model:         s.model,
		Providers:     s.registry.IDs(),
		Pending:       pending,
		Cwd:           types.RootsCwd(s.roots),
		Roots:         append([]types.WorkspaceRoot{}, s.roots...),
		WorkspaceMode: s.workspaceMode,
		Instructions:  append([]types.InstructionInfo(nil), s.instructions...),
		Skills:        append([]types.SkillInfo(nil), s.skills...),
		CanRetry:      s.canRetryLocked(),
	}
}

func (s *Session) SetTools(tools []*Tool) error {
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running {
		return errors.New("Cannot change tools while a turn is running")
	}
	return s.toolRegistry.ReplaceStandalone(tools)
}

func (s *Session) MountPack(pack *CapabilityPack) error {
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running {
		return errors.New("Cannot mount a capability pack while a turn is running")
	}
	return s.toolRegistry.Mount(pack)
}

func (s *Session) UnmountPack(ctx context.Context, packID string) (bool, error) {
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running {
		return false, errors.New("Cannot unmount a capability pack while a turn is running")
	}
	return s.toolRegistry.Unmount(ctx, packID)
}

func (s *Session) ClearRememberedApprovals() {
	s.mu.Lock()
	s.rememberedApprove = make(map[string]struct{})
	s.mu.Unlock()
}

// ErrTurnRunning matches the errors for what a session refuses to do while a turn is running.
var ErrTurnRunning = errors.New("a turn is running")

// turnRunningError is such an error, naming what was refused.
type turnRunningError string

func (e turnRunningError) Error() string { return "Cannot " + string(e) + " while a turn is running" }

func (e turnRunningError) Is(target error) bool { return target == ErrTurnRunning }

// idleErrLocked says why the session cannot do action now: it is disposed, or a turn is running.
func (s *Session) idleErrLocked(action string) error {
	if s.disposed {
		return errors.New("Session has been disposed.")
	}
	if s.running {
		return turnRunningError(action)
	}
	return nil
}

func (s *Session) idleErr(action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idleErrLocked(action)
}

func (s *Session) SwitchProvider(id string, model ...string) error {
	const action = "switch provider"
	if err := s.idleErr(action); err != nil {
		return err
	}

	prov, err := s.registry.Get(id)
	if err != nil {
		return err
	}
	chosenModel := prov.DefaultModel()
	pinned := false
	if len(model) > 0 && model[0] != "" {
		chosenModel = model[0]
		pinned = true
	}

	s.mu.Lock()
	// The lookup ran unlocked: a turn may have started, or the session been disposed.
	if err := s.idleErrLocked(action); err != nil {
		s.mu.Unlock()
		return err
	}
	s.provider = prov
	s.model = chosenModel
	s.modelPinned = pinned
	s.publishLocked(KernelEvent{Type: EventProviderChanged, Provider: prov.ID(), Model: chosenModel}, nil)
	s.mu.Unlock()
	s.deliver()
	return nil
}

func (s *Session) RefreshProvider() error {
	const action = "refresh provider"
	for {
		s.mu.Lock()
		err := s.idleErrLocked(action)
		provID := s.provider.ID()
		s.mu.Unlock()
		if err != nil {
			return err
		}
		if provID == "" {
			return nil
		}

		prov, err := s.registry.Get(provID)
		if err != nil {
			return err
		}

		s.mu.Lock()
		// The lookup ran unlocked: look again before changing anything.
		if err := s.idleErrLocked(action); err != nil {
			s.mu.Unlock()
			return err
		}
		if s.provider.ID() != provID {
			s.mu.Unlock()
			continue // switched meanwhile: refresh the provider now in use
		}
		before := s.model
		s.provider = prov
		if !s.modelPinned {
			s.model = prov.DefaultModel()
		}
		if s.model != before {
			s.publishLocked(KernelEvent{Type: EventProviderChanged, Provider: prov.ID(), Model: s.model}, nil)
		}
		s.mu.Unlock()
		s.deliver()
		return nil
	}
}

func (s *Session) Approve(id string, resp ApprovalResponse) {
	s.mu.Lock()
	ch, ok := s.pending[id]
	s.mu.Unlock()
	if ok {
		select {
		case ch <- resp:
		default:
		}
	}
}

func (s *Session) Abort() {
	s.mu.Lock()
	queueCleared := len(s.steerQueue) > 0 || len(s.insertQueue) > 0 || len(s.followUpQueue) > 0
	if queueCleared {
		s.steerQueue = nil
		s.insertQueue = nil
		s.followUpQueue = nil
		s.publishQueuesLocked()
	}
	cancel := s.turnCancel
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.deliver()
}

// WaitForIdle returns once no turn is running and no Clear or Branch is under way.
func (s *Session) WaitForIdle(ctx context.Context) error {
	for {
		s.mu.Lock()
		running, idle, rewrite := s.running, s.idleCh, s.rewrite
		s.mu.Unlock()
		ch := rewrite
		if running {
			ch = idle
		}
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
		if running {
			return nil
		}
		// A rewrite is over; input queued during it may have started a turn.
	}
}

func (s *Session) Skills() []types.SkillInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]types.SkillInfo(nil), s.skills...)
}

func (s *Session) Tasks() []types.BackgroundTaskState {
	return s.taskManager.List()
}

func (s *Session) GetTask(id string) (types.BackgroundTaskState, bool) {
	return s.taskManager.Get(id)
}

func (s *Session) StartBackgroundTask(spec BackgroundTaskSpec) (types.BackgroundTaskState, error) {
	return s.taskManager.Start(spec)
}

// SpawnSubagent launches an isolated background subagent under non-interactive child policy.
func (s *Session) SpawnSubagent(opts SubagentOptions) (types.BackgroundTaskState, error) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return types.BackgroundTaskState{}, errors.New("Session has been disposed.")
	}
	if s.subagentDepth >= s.maxSubagentDepth {
		maxD := s.maxSubagentDepth
		s.mu.Unlock()
		return types.BackgroundTaskState{}, fmt.Errorf("Maximum subagent recursion depth (%d) reached.", maxD)
	}
	curProviderID := s.provider.ID()
	curModel := s.model
	maxDepth := s.maxSubagentDepth
	childDepth := s.subagentDepth + 1
	maxSteps := s.maxSteps
	roots := s.roots
	wsMode := s.workspaceMode
	policy := s.policy
	artifacts := s.artifacts
	secrets := s.secrets
	rawInstructions := append([]InstructionFile(nil), s.rawInstructions...)
	rawSkills := append([]SkillEntry(nil), s.rawSkills...)
	registry := s.registry
	toolRegistry := s.toolRegistry
	s.mu.Unlock()

	providerID := opts.Provider
	if providerID == "" {
		providerID = curProviderID
	}
	if providerID == "" {
		return types.BackgroundTaskState{}, errors.New("No model configured.")
	}
	resolvedProv, err := registry.Get(providerID)
	if err != nil {
		return types.BackgroundTaskState{}, err
	}
	model := opts.Model
	if model == "" {
		if providerID == curProviderID {
			model = curModel
		} else {
			model = resolvedProv.DefaultModel()
		}
	}

	inheritSkills := opts.Tools == nil && len(rawSkills) > 0
	var childTools []*Tool
	if opts.Tools != nil {
		childTools = append([]*Tool(nil), opts.Tools...)
	} else {
		childTools = filterAutoSubagentTools(toolRegistry.List(), opts.InheritSecrets, inheritSkills)
	}

	childPolicy := CreateNonInteractiveChildPolicy(policy)
	childSystem := opts.System
	if childSystem == "" {
		where := ""
		if len(roots) == 1 {
			where = " in " + roots[0].Path
		}
		childSystem = fmt.Sprintf(
			"You are an isolated Albiagent subagent handling %q%s (platform: %s). Be thorough, accurate, and return a clear final answer.",
			opts.Label, where, runtime.GOOS,
		)
		if len(roots) > 1 {
			childSystem += "\n\n" + describeFolders(roots)
		}
	}

	childMaxSteps := DefaultSubagentMaxSteps
	if opts.MaxSteps > 0 {
		childMaxSteps = opts.MaxSteps
	}
	if childMaxSteps > maxSteps {
		childMaxSteps = maxSteps
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTaskTimeout
	}
	deliver := opts.Deliver
	if deliver == "" {
		deliver = types.TaskDeliverFollowUp
	}

	var childSecrets types.SecretResolver
	if opts.InheritSecrets {
		childSecrets = secrets
	}
	var childSkills []SkillEntry
	if inheritSkills {
		childSkills = rawSkills
	}

	return s.taskManager.Start(BackgroundTaskSpec{
		Kind:     types.TaskKindSubagent,
		Label:    opts.Label,
		Deliver:  deliver,
		Timeout:  timeout,
		Provider: providerID,
		Model:    model,
		Run: func(ctx context.Context, rctx BackgroundTaskRunContext) (string, error) {
			if ctx.Err() != nil {
				return "", errors.New("Cancelled.")
			}
			child, err := NewSession(SessionOptions{
				Providers:        registry,
				Provider:         providerID,
				Model:            model,
				Tools:            childTools,
				Roots:            roots,
				WorkspaceMode:    wsMode,
				System:           childSystem,
				Instructions:     rawInstructions,
				Skills:           childSkills,
				Policy:           childPolicy,
				Artifacts:        artifacts,
				Secrets:          childSecrets,
				MaxSteps:         childMaxSteps,
				SubagentDepth:    childDepth,
				MaxSubagentDepth: &maxDepth,
			})
			if err != nil {
				return "", err
			}
			defer func() {
				_ = child.Dispose(context.Background())
			}()

			var errMu sync.Mutex
			var lastErr string
			var tail string // the end of what the child has streamed
			var cut bool
			off := child.On(func(ev LoggedEvent) {
				switch ev.Type {
				case EventToolCall:
					rctx.ReportProgress(fmt.Sprintf("Running %s…", ev.Name))
				case EventTextDelta:
					errMu.Lock()
					var dropped bool
					tail, dropped = LastRunes(tail+ev.Text, 240)
					cut = cut || dropped
					snippet := tail
					if cut {
						snippet = "…" + tail
					}
					errMu.Unlock()
					rctx.ReportProgress(snippet, ev.Text)
				case EventError:
					errMu.Lock()
					lastErr = ev.Message
					errMu.Unlock()
				}
			})
			defer off()

			_ = child.Send(ctx, opts.Prompt)

			if ctx.Err() != nil {
				return "", errors.New("Aborted.")
			}

			errMu.Lock()
			recordedErr := lastErr
			errMu.Unlock()

			hist := child.History()
			var lastAssistant *types.Message
			for _, h := range slices.Backward(hist) {
				if h.Role == "assistant" {
					msg := h
					lastAssistant = &msg
					break
				}
			}
			if lastAssistant == nil && recordedErr != "" {
				return "", errors.New(recordedErr)
			}
			var answerBuf strings.Builder
			if lastAssistant != nil {
				for _, p := range lastAssistant.Content {
					if p.Type == "text" && p.Text != "" {
						answerBuf.WriteString(p.Text)
					}
				}
			}
			answer := strings.TrimSpace(answerBuf.String())
			if answer == "" && recordedErr != "" {
				return "", errors.New(recordedErr)
			}
			if answer == "" {
				return "(Subagent completed with no text output.)", nil
			}
			return answer, nil
		},
	})
}

func (s *Session) CancelTask(id string) bool {
	return s.taskManager.Cancel(id)
}

func (s *Session) CancelAllTasks() int {
	return s.taskManager.CancelAll()
}

func (s *Session) WaitForTask(ctx context.Context, id string) (types.BackgroundTaskState, bool, error) {
	return s.taskManager.WaitFor(ctx, id)
}

func (s *Session) WaitForTasks(ctx context.Context) error {
	return s.taskManager.WaitForAll(ctx)
}

type sessionTaskHost struct {
	s *Session
}

func (h sessionTaskHost) SpawnSubagent(req SubagentRequest) (types.BackgroundTaskState, error) {
	return h.s.SpawnSubagent(SubagentOptions{SubagentRequest: req})
}

func (h sessionTaskHost) Tasks() []types.BackgroundTaskState {
	return h.s.Tasks()
}

func (h sessionTaskHost) GetTask(id string) (types.BackgroundTaskState, bool) {
	return h.s.GetTask(id)
}

func (h sessionTaskHost) CancelTask(id string) bool {
	return h.s.CancelTask(id)
}

func (s *Session) taskHost() TaskHost {
	return sessionTaskHost{s: s}
}

func (s *Session) Dispose(ctx context.Context) error {
	s.mu.Lock()
	s.disposed = true
	ch := s.rewrite
	if s.running {
		ch = s.idleCh
	}
	s.mu.Unlock()

	s.Abort()
	if ch != nil {
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
	_ = s.taskManager.Dispose(ctx)

	s.mu.Lock()
	order := slices.Clone(s.pluginOrder)
	pluginRecords := make([]*installedPlugin, 0, len(order))
	for _, id := range slices.Backward(order) {
		if rec, ok := s.plugins[id]; ok {
			pluginRecords = append(pluginRecords, rec)
		}
	}
	s.plugins = make(map[string]*installedPlugin)
	s.pluginOrder = nil
	s.mu.Unlock()

	for _, rec := range pluginRecords {
		_ = rec.plugin.Uninstall(ctx)
		s.cleanupPluginRecord(ctx, rec)
	}
	for _, packID := range s.toolRegistry.PackIDs() {
		_, _ = s.toolRegistry.Unmount(ctx, packID)
	}
	return nil
}

func (s *Session) Steer(text string) (types.QueuedInput, error) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return types.QueuedInput{}, errors.New("Session has been disposed.")
	}
	s.queueSeq++
	item := types.QueuedInput{
		ID:   fmt.Sprintf("q_%d", s.queueSeq),
		Kind: types.QueueSteer,
		Text: text,
		At:   time.Now().UnixMilli(),
	}
	s.steerQueue = append(s.steerQueue, item)
	s.publishQueuesLocked()
	start := s.drainLocked()
	s.mu.Unlock()

	s.deliver()
	start()
	return item, nil
}

func (s *Session) Insert(text string, opts ...InsertOptions) (types.QueuedInput, error) {
	source := ""
	if len(opts) > 0 {
		source = opts[0].Source
	}
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return types.QueuedInput{}, errors.New("Session has been disposed.")
	}
	s.queueSeq++
	item := types.QueuedInput{
		ID:     fmt.Sprintf("q_%d", s.queueSeq),
		Kind:   types.QueueInsert,
		Text:   text,
		At:     time.Now().UnixMilli(),
		Source: source,
	}
	s.insertQueue = append(s.insertQueue, item)
	s.publishQueuesLocked()
	start := s.drainLocked()
	s.mu.Unlock()

	s.deliver()
	start()
	return item, nil
}

func (s *Session) FollowUp(text string) (types.QueuedInput, error) {
	s.mu.Lock()
	if s.disposed {
		s.mu.Unlock()
		return types.QueuedInput{}, errors.New("Session has been disposed.")
	}
	s.queueSeq++
	item := types.QueuedInput{
		ID:   fmt.Sprintf("q_%d", s.queueSeq),
		Kind: types.QueueFollowUp,
		Text: text,
		At:   time.Now().UnixMilli(),
	}
	s.followUpQueue = append(s.followUpQueue, item)
	s.publishQueuesLocked()
	start := s.drainLocked()
	s.mu.Unlock()

	s.deliver()
	start()
	return item, nil
}

// drainLocked starts a turn for the queued input if the session is free to run one: while a turn runs
// it takes the input itself, and a Clear or Branch starts a turn when it is done. The caller holds
// s.mu, and after unlocking calls deliver and then the returned function.
func (s *Session) drainLocked() (start func()) {
	if s.running || s.rewrite != nil {
		return func() {}
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	s.startTurnLocked(cancel)
	return func() { go s.runLoopStarted(turnCtx, cancel, loopEntry{kind: "drain"}) }
}

// lockPastRewrite locks s.mu once no Clear or Branch is under way. If ctx ends first it returns
// ctx's error, without the lock.
func (s *Session) lockPastRewrite(ctx context.Context) error {
	for {
		s.mu.Lock()
		done := s.rewrite
		if done == nil {
			return nil
		}
		s.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// finishRewriteAndUnlock completes a Clear or Branch. The caller holds s.mu and has changed the
// history; this unlocks, tells the history listeners and rebuilds the log. No turn starts until both
// are done, so none records a message ahead of the change or loses its events to the rebuild. Input
// queued meanwhile then gets a turn.
func (s *Session) finishRewriteAndUnlock(change types.HistoryEvent, reason, noticeText string) {
	done := make(chan struct{})
	s.rewrite = done
	queuedBefore := s.queueSeq
	s.mu.Unlock()

	s.notifyHistory(change)

	s.mu.Lock()
	s.rebuildLogLocked(reason, noticeText)
	start := s.clearRewriteLocked(done, queuedBefore)
	s.mu.Unlock()
	s.deliver()
	start()
}

func (s *Session) clearRewriteLocked(done chan struct{}, queuedBefore int64) func() {
	s.rewrite = nil
	close(done)
	if !s.disposed && s.queueSeq != queuedBefore && len(s.steerQueue)+len(s.insertQueue)+len(s.followUpQueue) > 0 {
		return s.drainLocked()
	}
	return func() {}
}

func (s *Session) CancelQueued(id string) bool {
	s.mu.Lock()
	removed := false
	for i, q := range s.steerQueue {
		if q.ID == id {
			s.steerQueue = append(s.steerQueue[:i], s.steerQueue[i+1:]...)
			removed = true
			break
		}
	}
	if !removed {
		for i, q := range s.insertQueue {
			if q.ID == id {
				s.insertQueue = append(s.insertQueue[:i], s.insertQueue[i+1:]...)
				removed = true
				break
			}
		}
	}
	if !removed {
		for i, q := range s.followUpQueue {
			if q.ID == id {
				s.followUpQueue = append(s.followUpQueue[:i], s.followUpQueue[i+1:]...)
				removed = true
				break
			}
		}
	}
	if removed {
		s.publishQueuesLocked()
	}
	s.mu.Unlock()
	s.deliver()
	return removed
}

func (s *Session) Clear() error {
	_ = s.lockPastRewrite(context.Background()) // never ends
	if err := s.idleErrLocked("clear"); err != nil {
		s.mu.Unlock()
		return err
	}
	prevHead := s.headID
	at := time.Now().UnixMilli()
	id := newHistoryID()
	s.headID = nil
	s.history = nil
	s.lastContextTokens = 0
	s.clearedCalls = nil
	s.finishRewriteAndUnlock(types.HistoryEvent{
		Type:     types.HistoryEventClear,
		ID:       id,
		ParentID: prevHead,
		At:       at,
	}, "cleared", "Conversation cleared. External side effects from earlier turns are not undone.")
	return nil
}

func (s *Session) Branch(targetID *string) error {
	_ = s.lockPastRewrite(context.Background()) // never ends
	if err := s.idleErrLocked("branch"); err != nil {
		s.mu.Unlock()
		return err
	}
	if targetID != nil {
		if _, ok := s.nodes[*targetID]; !ok {
			s.mu.Unlock()
			return fmt.Errorf("Unknown checkpoint: %s", *targetID)
		}
	}
	at := time.Now().UnixMilli()
	if targetID == nil {
		s.headID = nil
	} else {
		h := *targetID
		s.headID = &h
	}
	_, msgs := types.ReconstructBranchHistory(s.nodes, s.headID)
	s.history = msgs
	s.lastContextTokens = 0
	s.clearedCalls = nil
	notice := "Branched to earlier checkpoint. External side effects from earlier turns are not undone."
	if targetID == nil {
		notice = "Branched to empty root. External side effects from earlier turns are not undone."
	}
	s.finishRewriteAndUnlock(types.HistoryEvent{
		Type:     types.HistoryEventBranch,
		TargetID: targetID,
		At:       at,
	}, "branched", notice)
	return nil
}

// RollbackTimeline atomically guards idle state across applyWorkspace and (unless scope is
// workspace-only) rewinds the active conversation branch to targetID.
func (s *Session) RollbackTimeline(
	ctx context.Context,
	targetID *string,
	scope types.RollbackScope,
	applyWorkspace func() (notice string, err error),
) error {
	if err := s.lockPastRewrite(ctx); err != nil {
		return err
	}
	if err := s.idleErrLocked("rollback"); err != nil {
		s.mu.Unlock()
		return err
	}
	if scope != types.RollbackWorkspace && targetID != nil {
		if _, ok := s.nodes[*targetID]; !ok {
			s.mu.Unlock()
			return fmt.Errorf("Unknown checkpoint: %s", *targetID)
		}
	}

	done := make(chan struct{})
	s.rewrite = done
	queuedBefore := s.queueSeq
	s.mu.Unlock()

	var notice string
	var wsErr error
	if applyWorkspace != nil {
		notice, wsErr = applyWorkspace()
	}
	if wsErr != nil {
		s.mu.Lock()
		start := s.clearRewriteLocked(done, queuedBefore)
		s.mu.Unlock()
		s.deliver()
		start()
		return wsErr
	}

	if scope == types.RollbackWorkspace {
		s.mu.Lock()
		start := s.clearRewriteLocked(done, queuedBefore)
		s.mu.Unlock()
		if notice != "" {
			s.emit(KernelEvent{Type: EventNotice, Text: notice})
		} else {
			s.deliver()
		}
		start()
		return nil
	}

	s.mu.Lock()
	at := time.Now().UnixMilli()
	if targetID == nil {
		s.headID = nil
	} else {
		h := *targetID
		s.headID = &h
	}
	_, msgs := types.ReconstructBranchHistory(s.nodes, s.headID)
	s.history = msgs
	s.lastContextTokens = 0
	s.clearedCalls = nil
	if notice == "" {
		notice = "Rolled back to earlier checkpoint. External side effects from earlier turns are not undone."
		if targetID == nil {
			notice = "Rolled back to empty root. External side effects from earlier turns are not undone."
		}
	}
	s.mu.Unlock()

	s.notifyHistory(types.HistoryEvent{
		Type:     types.HistoryEventBranch,
		TargetID: targetID,
		At:       at,
	})

	s.mu.Lock()
	s.rebuildLogLocked("branched", notice)
	start := s.clearRewriteLocked(done, queuedBefore)
	s.mu.Unlock()
	s.deliver()
	start()
	return nil
}

func (s *Session) Compact(ctx context.Context, opts CompactOptions) (result CompactResult, err error) {
	if err := s.lockPastRewrite(ctx); err != nil {
		return CompactResult{}, err
	}
	if err := s.idleErrLocked("compact"); err != nil {
		s.mu.Unlock()
		return CompactResult{}, err
	}
	turnCtx, cancel := context.WithCancel(ctx)
	s.startTurnLocked(cancel)
	s.mu.Unlock()
	s.deliver()

	compacted := false
	defer func() {
		aborted := turnCtx.Err() != nil
		cancel()
		s.mu.Lock()
		// Input queued meanwhile saw a running session and is waiting to be taken, so a turn starts for it,
		// still under this one's "running". After a failure or an abort it stays queued, as after a turn.
		if compacted && !aborted && !s.disposed && len(s.steerQueue)+len(s.insertQueue)+len(s.followUpQueue) > 0 {
			nextCtx, nextCancel := context.WithCancel(context.Background())
			s.turnCancel = nextCancel
			s.mu.Unlock()
			go s.runLoopStarted(nextCtx, nextCancel, loopEntry{kind: "drain"})
			return
		}
		end := s.endTurnLocked()
		s.mu.Unlock()
		s.announceTurnEnd(end)
	}()

	result, err = s.compactInternal(turnCtx, opts)
	compacted = err == nil
	return result, err
}

func (s *Session) Send(ctx context.Context, text string) error {
	return s.runLoop(ctx, loopEntry{kind: "send", text: text})
}

func (s *Session) Retry(ctx context.Context) error {
	return s.runLoop(ctx, loopEntry{kind: "retry"})
}

type loopEntry struct {
	kind string // "send" | "retry" | "drain"
	text string
}

func (s *Session) runLoop(ctx context.Context, entry loopEntry) error {
	if err := s.lockPastRewrite(ctx); err != nil {
		return err
	}
	// Checked and taken in one critical section, so nothing changes in between.
	var refusal string
	switch {
	case s.disposed:
		s.mu.Unlock()
		return errors.New("Session has been disposed.")
	case s.running:
		refusal = "A turn is already running"
	case entry.kind == "retry" && !s.canRetryLocked():
		refusal = "There is nothing to retry"
	}
	if refusal != "" {
		s.publishLocked(KernelEvent{Type: EventError, Message: refusal}, nil)
		s.mu.Unlock()
		s.deliver()
		return nil
	}
	turnCtx, cancel := context.WithCancel(ctx)
	s.startTurnLocked(cancel)
	s.mu.Unlock()
	s.deliver()

	s.runLoopStarted(turnCtx, cancel, entry)
	return nil
}

// startTurnLocked takes the session for a turn. The caller holds s.mu and calls deliver after unlocking.
func (s *Session) startTurnLocked(cancel context.CancelFunc) {
	s.running = true
	s.turnCancel = cancel
	s.idleCh = make(chan struct{})
	s.publishLocked(KernelEvent{Type: EventStatus, State: "running"}, nil)
}

// runLoopStarted runs the loop of a turn that startTurnLocked has begun.
func (s *Session) runLoopStarted(turnCtx context.Context, cancel context.CancelFunc, entry loopEntry) {
	// Set once the session has been released because both queues ran empty.
	var ended *turnEnd
	defer func() {
		if ended == nil {
			// Aborted, failed or panicking: whatever is still queued stays queued.
			cancel()
			s.mu.Lock()
			ended = s.endTurnLocked()
			s.mu.Unlock()
		}
		s.announceTurnEnd(ended)
		cancel()
	}()

	first := true
	for turnCtx.Err() == nil {
		var userNodeID, turnText string
		switch {
		case first && entry.kind == "send":
			userNodeID = s.commitUserText(entry.text)
			turnText = entry.text
		case !first || entry.kind == "drain":
			var item types.QueuedInput
			var ok bool
			item, userNodeID, ended, ok = s.dequeueNextUserTurn()
			if !ok {
				return
			}
			turnText = item.Text
		case first && entry.kind == "retry":
			userNodeID, turnText = s.retryTurnInfo()
		}
		first = false

		blocked, beforeNotice, extraInsert, beforeErr := s.runBeforeTurnHooks(turnCtx, userNodeID, turnText)
		if beforeErr != nil {
			s.emit(KernelEvent{Type: EventError, Message: beforeErr.Error()})
			s.runAfterTurnHooks(context.Background(), userNodeID, "error", false)
			return
		}
		if beforeNotice != "" {
			s.emit(KernelEvent{Type: EventNotice, Text: beforeNotice})
		}
		if blocked {
			s.runAfterTurnHooks(context.Background(), userNodeID, "aborted", false)
			continue
		}
		if strings.TrimSpace(extraInsert) != "" {
			s.commitInsertedText(extraInsert, "plugin")
		}

		hadSideEffect, err := s.runSteps(turnCtx)
		if err != nil {
			afterStatus := "error"
			if turnCtx.Err() != nil {
				afterStatus = "aborted"
				s.emit(KernelEvent{Type: EventNotice, Text: "Aborted."})
			} else {
				s.emit(KernelEvent{Type: EventError, Message: err.Error()})
			}
			s.runAfterTurnHooks(context.Background(), userNodeID, afterStatus, hadSideEffect)
			return
		}
		s.runAfterTurnHooks(turnCtx, userNodeID, "completed", hadSideEffect)
	}
}

// turnEnd is what remains to be done after a turn has released the session.
type turnEnd struct {
	pending []chan ApprovalResponse
	idle    chan struct{} // closed once the "idle" status has reached the listeners
}

func (s *Session) endTurnLocked() *turnEnd {
	s.live = nil
	s.liveTools = make(map[string]types.LiveToolState)
	s.liveToolOrder = nil
	end := &turnEnd{pending: make([]chan ApprovalResponse, 0, len(s.pending))}
	for _, ch := range s.pending {
		end.pending = append(end.pending, ch)
	}
	s.running = false
	s.turnCancel = nil
	s.turnStep = nil
	end.idle = s.idleCh
	canRetry := s.canRetryLocked()
	s.publishLocked(KernelEvent{Type: EventStatus, State: "idle", CanRetry: &canRetry}, end.idle)
	return end
}

func (s *Session) announceTurnEnd(end *turnEnd) {
	for _, ch := range end.pending {
		select {
		case ch <- ApprovalResponse{Allow: false}:
		default:
		}
	}
	s.deliver()
	// The caller sees the turn as over only once the listeners have all of it, which another goroutine
	// may still be seeing to.
	<-end.idle
}

func (s *Session) runSteps(ctx context.Context) (bool, error) {
	autoCompactPaused := false
	overflowRecovered := false
	hadSideEffect := false
	for step := range s.maxSteps {
		system := s.buildSystemPrompt()
		tools := s.toolRegistry.Specs()

		if !autoCompactPaused {
			pause, err := s.autoCompactStep(ctx, system, tools)
			if err != nil {
				return hadSideEffect, err
			}
			autoCompactPaused = pause
		}

		s.mu.Lock()
		prov := s.provider
		model := s.model
		lastTok := s.lastContextTokens
		messages := ApplyToolResultClearing(s.history, s.clearedCalls)
		s.mu.Unlock()
		cwd, roots := s.workspace()

		for _, transform := range s.transformsSnapshot() {
			nextMsgs, err := transform(ctx, messages, ContextTransformContext{
				Provider:          prov.ID(),
				Model:             model,
				Step:              step,
				Cwd:               cwd,
				Roots:             roots,
				LastContextTokens: lastTok,
			})
			if err != nil {
				return hadSideEffect, err
			}
			messages = nextMsgs
		}
		var err error
		messages, err = s.convertToLlm(messages)
		if err != nil {
			return hadSideEffect, err
		}

		for _, hook := range s.hooksSnapshot() {
			if hook.BeforeModelCall == nil {
				continue
			}
			res, err := hook.BeforeModelCall(ctx, BeforeModelCallContext{
				Provider: prov.ID(),
				Model:    model,
				Step:     step,
				System:   system,
				Messages: messages,
				Tools:    tools,
				Cwd:      cwd,
				Roots:    roots,
			})
			if err != nil {
				return hadSideEffect, err
			}
			if res != nil {
				if res.System != nil {
					system = *res.System
				}
				if res.Messages != nil {
					messages = append([]types.Message(nil), res.Messages...)
				}
				if res.Tools != nil {
					tools = append([]types.ToolSpec(nil), res.Tools...)
				}
			}
		}

		if ctx.Err() != nil {
			s.emit(KernelEvent{Type: EventNotice, Text: "Aborted."})
			return hadSideEffect, nil
		}

		s.mu.Lock()
		s.live = &liveBuffer{}
		s.mu.Unlock()

		res, turnErr := s.trackedRunTurn(ctx, prov, types.TurnRequest{
			Model:    model,
			System:   system,
			Messages: messages,
			Tools:    tools,
		}, RequestPurposeStep, step, func(ev types.StreamEvent) {
			switch ev.Type {
			case types.StreamTextDelta:
				s.emitApplying(func() {
					if s.live != nil {
						s.live.text.WriteString(ev.Text)
					}
				}, KernelEvent{Type: EventTextDelta, Text: ev.Text})
			case types.StreamReasoningDelta:
				s.emitApplying(func() {
					if s.live != nil {
						s.live.reasoning.WriteString(ev.Text)
					}
				}, KernelEvent{Type: EventReasoningDelta, Text: ev.Text})
			}
		})

		s.mu.Lock()
		s.live = nil
		s.mu.Unlock()
		if turnErr != nil {
			// A prompt the provider refused for its size is worth one more try after making room. Nothing was
			// committed for the failed step, so the retry is a plain repeat of it.
			if !overflowRecovered && s.autoCompact != nil && ctx.Err() == nil && errors.Is(turnErr, types.ErrContextOverflow) {
				overflowRecovered = true
				s.emit(KernelEvent{Type: EventNotice, Text: "The prompt did not fit the model's context window; making room and trying again."})
				changed, err := s.recoverFromOverflow(ctx, system, tools)
				if err != nil {
					return hadSideEffect, err
				}
				if changed {
					autoCompactPaused = false
					continue
				}
			}
			return hadSideEffect, turnErr
		}

		var textBuf strings.Builder
		var calls []types.ContentPart
		for _, p := range res.Message.Content {
			if p.Type == "text" {
				textBuf.WriteString(p.Text)
			} else if p.Type == "tool_call" {
				calls = append(calls, p)
			}
		}
		cacheRead := 0
		if res.Usage.CacheReadTokens != nil {
			cacheRead = *res.Usage.CacheReadTokens
		}
		s.mu.Lock()
		s.lastContextTokens = res.Usage.InputTokens + cacheRead
		s.mu.Unlock()

		msgID := res.Message.ID
		if msgID == "" {
			msgID = newHistoryID()
		}

		s.emit(KernelEvent{
			Type:       EventAssistantEnd,
			Text:       textBuf.String(),
			NodeID:     msgID,
			StopReason: res.StopReason,
			Usage:      res.Usage,
			Provider:   prov.ID(),
			Model:      model,
		})

		if res.StopReason == types.StopReasonRefusal {
			s.emit(KernelEvent{Type: EventNotice, Text: "The model refused this request."})
			return hadSideEffect, nil
		}

		msg := res.Message
		msg.ID = msgID
		msg.Meta = &types.MessageMeta{
			Provider:   prov.ID(),
			Model:      model,
			StopReason: res.StopReason,
			Usage:      res.Usage,
			At:         time.Now().UnixMilli(),
		}
		s.commit(msg)

		if len(calls) == 0 {
			if res.StopReason == types.StopReasonMaxTokens {
				s.emit(KernelEvent{Type: EventNotice, Text: "Output hit the token limit."})
			}
			if ctx.Err() == nil && (s.hasPendingSteer() || s.hasPendingInsert()) && step < s.maxSteps-1 {
				s.drainStepQueues()
				continue
			}
			return hadSideEffect, nil
		}

		batches := s.groupToolBatches(calls)
		results := make([]types.ContentPart, 0, len(calls))
		stopTurn := false
		var notices []string

		for _, batch := range batches {
			if res.StopReason == types.StopReasonMaxTokens {
				for _, call := range batch {
					results = append(results, s.failTool(call.ID, call.Name, "Output was truncated at the token limit; retry with a smaller call."))
				}
				continue
			}
			if ctx.Err() != nil {
				for _, call := range batch {
					results = append(results, s.failTool(call.ID, call.Name, "Aborted by user."))
				}
				continue
			}
			if stopTurn {
				for _, call := range batch {
					results = append(results, s.failTool(call.ID, call.Name, "Skipped because the turn was stopped."))
				}
				continue
			}
			if s.hasPendingSteer() {
				for _, call := range batch {
					results = append(results, s.failTool(call.ID, call.Name, "Skipped due to user steering message."))
				}
				continue
			}

			for _, call := range batch {
				if t, ok := s.toolRegistry.Get(call.Name); !ok || t.Risk != RiskRead {
					hadSideEffect = true
					break
				}
			}

			outcomes := make([]callOutcome, len(batch))
			if len(batch) == 1 {
				outcomes[0] = s.runCall(ctx, batch[0])
			} else {
				var wg sync.WaitGroup
				for idx, call := range batch {
					wg.Add(1)
					go func(i int, c types.ContentPart) {
						defer wg.Done()
						outcomes[i] = s.runCall(ctx, c)
					}(idx, call)
				}
				wg.Wait()
			}
			for _, o := range outcomes {
				results = append(results, o.part)
				if o.stopTurn {
					stopTurn = true
				}
				if o.notice != "" {
					notices = append(notices, o.notice)
				}
			}
		}

		s.commit(types.Message{Role: "user", Content: results})
		if ctx.Err() != nil {
			s.emit(KernelEvent{Type: EventNotice, Text: "Aborted."})
			return hadSideEffect, nil
		}
		for _, n := range notices {
			s.emit(KernelEvent{Type: EventNotice, Text: n})
		}
		if stopTurn {
			return hadSideEffect, nil
		}
		if (s.hasPendingSteer() || s.hasPendingInsert()) && step < s.maxSteps-1 {
			s.drainStepQueues()
			continue
		}
		if step == s.maxSteps-1 {
			s.emit(KernelEvent{Type: EventNotice, Text: fmt.Sprintf("Stopped after %d steps.", s.maxSteps)})
		}
	}
	return hadSideEffect, nil
}

type callOutcome struct {
	part     types.ContentPart
	stopTurn bool
	notice   string
}

func (s *Session) runCall(ctx context.Context, call types.ContentPart) callOutcome {
	tool, ok := s.toolRegistry.Get(call.Name)
	risk := RiskUnknown
	if ok {
		risk = tool.Risk
	}
	inRaw := call.Input
	if len(inRaw) == 0 {
		inRaw = json.RawMessage(`{}`)
	}
	s.emit(KernelEvent{
		Type:  EventToolCall,
		ID:    call.ID,
		Name:  call.Name,
		Input: inRaw,
		Risk:  risk,
	})
	if !ok {
		return callOutcome{part: s.failTool(call.ID, call.Name, "Unknown tool: "+call.Name)}
	}

	validated, err := ValidateToolInput(tool.InputSchema, inRaw)
	if err != nil {
		return callOutcome{part: s.failTool(call.ID, call.Name, "Invalid input: "+err.Error())}
	}

	caps := ToolCapabilities(tool)
	effectiveInput, reason, okBefore := s.runBeforeToolHooks(ctx, call.ID, tool, validated, caps)
	if !okBefore {
		return callOutcome{part: s.failTool(call.ID, call.Name, reason)}
	}

	allow, authReason := s.authorizeToolCall(ctx, call.ID, tool, effectiveInput, caps)
	if !allow {
		return callOutcome{part: s.failTool(call.ID, call.Name, authReason)}
	}

	execOut, execErr := s.executeToolCall(ctx, call.ID, tool, effectiveInput)
	finalOut, finalErr, stopTurn, notice := s.runAfterToolHooks(ctx, call.ID, tool, effectiveInput, caps, execOut, execErr)

	s.emit(KernelEvent{
		Type:    EventToolResult,
		ID:      call.ID,
		Name:    call.Name,
		Content: finalOut.Text,
		IsError: finalErr,
	})
	part := types.ContentPart{
		Type:    "tool_result",
		CallID:  call.ID,
		Content: finalOut.Text,
		Parts:   finalOut.Parts,
	}
	if finalErr {
		isErr := true
		part.IsError = &isErr
	}
	return callOutcome{part: part, stopTurn: stopTurn, notice: notice}
}

func (s *Session) runBeforeToolHooks(
	ctx context.Context,
	callID string,
	tool *Tool,
	initialInput map[string]any,
	caps []ToolCapability,
) (map[string]any, string, bool) {
	cwd, roots := s.workspace()
	effective := initialInput
	for _, h := range s.hooksSnapshot() {
		if h.BeforeToolCall == nil {
			continue
		}
		res, err := h.BeforeToolCall(ctx, BeforeToolCallContext{
			CallID:       callID,
			Name:         tool.Name,
			Input:        effective,
			Risk:         tool.Risk,
			Capabilities: caps,
			Cwd:          cwd,
			Roots:        roots,
		})
		if err != nil {
			return nil, "Blocked by beforeToolCall hook: " + err.Error(), false
		}
		if res == nil {
			continue
		}
		if res.Block {
			reason := res.Reason
			if reason == "" {
				reason = "Blocked by beforeToolCall hook."
			}
			return nil, reason, false
		}
		if res.Input != nil {
			revalidated, err := ValidateToolInputMap(tool.InputSchema, res.Input)
			if err != nil {
				return nil, "Invalid hook input: " + err.Error(), false
			}
			effective = revalidated
		}
	}
	return effective, "", true
}

func (s *Session) authorizeToolCall(
	ctx context.Context,
	callID string,
	tool *Tool,
	input map[string]any,
	caps []ToolCapability,
) (bool, string) {
	cwd, roots := s.workspace()
	dec, err := s.effectivePolicy().Evaluate(ctx, PolicyRequest{
		Tool:         tool.Name,
		Input:        input,
		Risk:         tool.Risk,
		Capabilities: caps,
		Cwd:          cwd,
		Roots:        roots,
	})
	if err != nil {
		return false, "Approval policy error: " + err.Error()
	}
	if dec.Action == PolicyDeny {
		reason := dec.Reason
		if reason == "" {
			reason = "Denied by approval policy."
		}
		return false, reason
	}
	if dec.Action == PolicyAsk {
		scopeKey := dec.ScopeKey
		if scopeKey == "" {
			scopeKey = "tool:" + tool.Name
		}
		s.mu.Lock()
		_, remembered := s.rememberedApprove[scopeKey]
		s.mu.Unlock()
		if !remembered {
			resp := s.waitForApproval(ctx, callID, tool, input, caps, dec)
			if !resp.Allow {
				reason := resp.Reason
				if reason == "" {
					reason = "The user denied this tool call."
				}
				return false, reason
			}
			if resp.Remember == "session" {
				s.mu.Lock()
				s.rememberedApprove[scopeKey] = struct{}{}
				s.mu.Unlock()
			}
		}
	}
	return true, ""
}

func (s *Session) waitForApproval(
	ctx context.Context,
	callID string,
	tool *Tool,
	input map[string]any,
	caps []ToolCapability,
	dec PolicyDecision,
) ApprovalResponse {
	inBytes, _ := fsutil.MarshalJSONNoEscape(input)
	ev := KernelEvent{
		Type:         EventApprovalRequest,
		ID:           callID,
		Name:         tool.Name,
		Input:        inBytes,
		Risk:         tool.Risk,
		Capabilities: append([]ToolCapability(nil), caps...),
		Reason:       dec.Reason,
		ScopeKey:     dec.ScopeKey,
	}
	ch := make(chan ApprovalResponse, 1)

	s.mu.Lock()
	s.pending[callID] = ch
	s.pendingEvents[callID] = ev
	s.pendingOrder = append(s.pendingOrder, callID)
	s.publishLocked(ev, nil)
	s.mu.Unlock()
	s.deliver()

	var resp ApprovalResponse
	select {
	case resp = <-ch:
	case <-ctx.Done():
		resp = ApprovalResponse{Allow: false}
	}

	s.mu.Lock()
	delete(s.pending, callID)
	delete(s.pendingEvents, callID)
	for i, oid := range s.pendingOrder {
		if oid == callID {
			s.pendingOrder = append(s.pendingOrder[:i], s.pendingOrder[i+1:]...)
			break
		}
	}
	s.publishLocked(KernelEvent{Type: EventApprovalResolved, ID: callID, Allow: resp.Allow}, nil)
	s.mu.Unlock()
	s.deliver()
	return resp
}

func (s *Session) executeToolCall(
	ctx context.Context,
	callID string,
	tool *Tool,
	input map[string]any,
) (types.ToolOutput, bool) {
	s.mu.Lock()
	s.liveTools[callID] = types.LiveToolState{ID: callID, Name: tool.Name, Text: ""}
	s.liveToolOrder = append(s.liveToolOrder, callID)
	s.mu.Unlock()

	// An update holds updateMu for reading until it has its Seq, so the call cannot end under it:
	// ending clears the tracker, which would leave the update unredacted, and lets the result be
	// published first.
	var updateMu sync.RWMutex
	toolDone := false
	tracker := newSecretTracker()

	defer func() {
		updateMu.Lock()
		toolDone = true
		updateMu.Unlock()
		tracker.Clear()
		s.mu.Lock()
		delete(s.liveTools, callID)
		for i, lid := range s.liveToolOrder {
			if lid == callID {
				s.liveToolOrder = append(s.liveToolOrder[:i], s.liveToolOrder[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
	}()

	var scopedSecrets types.ScopedSecretResolver
	if s.secrets != nil && tool.SecretScope != "" {
		inner, err := s.secrets.ForScope(tool.SecretScope)
		if err != nil {
			return clipOutput(types.ToolOutput{Text: err.Error()}), true
		}
		scopedSecrets = TrackScopedSecrets(inner, tracker)
	}

	baseRes := maps.Clone(s.baseResources)
	if baseRes == nil {
		baseRes = make(map[string]any)
	}
	if s.artifacts != nil {
		baseRes["artifacts"] = s.artifacts
	}
	mergedRes := s.toolRegistry.Resources(baseRes)

	publishUpdate := func(upd types.ToolUpdate) bool {
		updateMu.RLock()
		defer updateMu.RUnlock()
		if toolDone || ctx.Err() != nil {
			return false
		}
		accessed := tracker.Snapshot()
		var safeText *string
		if upd.Text != nil {
			t := RedactSecrets(*upd.Text, accessed)
			safeText = &t
		}
		var safeStatus *string
		if upd.Status != nil {
			st := RedactSecrets(*upd.Status, accessed)
			safeStatus = &st
		}
		ev := KernelEvent{
			Type:     EventToolUpdate,
			ID:       callID,
			Name:     tool.Name,
			Status:   safeStatus,
			Progress: upd.Progress,
		}
		if safeText != nil {
			ev.Text = *safeText
		}
		s.publishApplying(func() {
			lt, ok := s.liveTools[callID]
			if !ok {
				return
			}
			if safeText != nil {
				lt.Text = clipLiveTail(lt.Text + *safeText)
			}
			if safeStatus != nil {
				lt.Status = *safeStatus
			}
			if upd.Progress != nil {
				lt.Progress = upd.Progress
			}
			s.liveTools[callID] = lt
		}, ev)
		return true
	}
	// Delivered without updateMu: a slow listener must not keep the call from ending.
	onUpdate := func(upd types.ToolUpdate) {
		if publishUpdate(upd) {
			s.deliver()
		}
	}

	cwd, roots := s.workspace()
	rawOut, runErr := tool.Run(ctx, input, ToolContext{
		Cwd:       cwd,
		Roots:     roots,
		OnUpdate:  onUpdate,
		Resources: mergedRes,
		Secrets:   scopedSecrets,
		Tasks:     s.taskHost(),
	})
	accessed := tracker.Snapshot()
	if runErr != nil {
		return clipOutput(types.ToolOutput{Text: RedactSecrets(runErr.Error(), accessed)}), true
	}

	redacted := redactToolOutput(rawOut, accessed)
	if s.artifacts != nil && len([]rune(redacted.Text)) > s.artifactThreshold {
		return s.offloadArtifact(ctx, tool.Name, redacted), false
	}
	return clipOutput(redacted), false
}

func (s *Session) offloadArtifact(ctx context.Context, toolName string, normalized types.ToolOutput) types.ToolOutput {
	full := normalized.Text
	charCount := len([]rune(full))
	summary := fmt.Sprintf("%s output (%d chars)", toolName, charCount)
	meta, err := s.artifacts.Put(ctx, types.ArtifactPutInput{
		Data:     []byte(full),
		MimeType: "text/plain",
		Summary:  summary,
	})
	if err != nil {
		return clipOutput(normalized)
	}
	previewLen := min(2000, max(80, s.artifactThreshold/2))
	preview := sliceRunes(full, previewLen)
	text := fmt.Sprintf(
		"%s\n…[output offloaded to artifact %s (%d bytes, %d chars); use read_artifact(id=%q, offset=%d) to inspect the rest]",
		preview, meta.ID, meta.Bytes, charCount, meta.ID, previewLen,
	)
	parts := append([]types.ToolResultPart(nil), normalized.Parts...)
	bytesCopy := meta.Bytes
	parts = append(parts, types.ToolResultPart{
		Type:     "artifact_ref",
		ID:       meta.ID,
		MimeType: meta.MimeType,
		Summary:  meta.Summary,
		Bytes:    &bytesCopy,
	})
	out := normalized
	out.Text = text
	out.Parts = parts
	return clipOutput(out)
}

func (s *Session) runAfterToolHooks(
	ctx context.Context,
	callID string,
	tool *Tool,
	input map[string]any,
	caps []ToolCapability,
	initialOut types.ToolOutput,
	initialErr bool,
) (types.ToolOutput, bool, bool, string) {
	out := initialOut
	isErr := initialErr
	stopTurn := false
	notice := ""

	cwd, roots := s.workspace()
	for _, h := range s.hooksSnapshot() {
		if h.AfterToolCall == nil {
			continue
		}
		res, err := h.AfterToolCall(ctx, AfterToolCallContext{
			CallID:       callID,
			Name:         tool.Name,
			Input:        input,
			Risk:         tool.Risk,
			Capabilities: caps,
			Output:       out,
			IsError:      isErr,
			Cwd:          cwd,
			Roots:        roots,
		})
		if err != nil {
			return types.ToolOutput{Text: "afterToolCall hook failed: " + err.Error()}, true, stopTurn, notice
		}
		if res == nil {
			continue
		}
		if res.Output != nil {
			out = clipOutput(*res.Output)
		}
		if res.IsError != nil {
			isErr = *res.IsError
		}
		if res.StopTurn {
			stopTurn = true
		}
		if res.Notice != nil {
			notice = *res.Notice
		}
	}
	return out, isErr, stopTurn, notice
}

func (s *Session) compactInternal(ctx context.Context, opts CompactOptions) (CompactResult, error) {
	s.mu.Lock()
	histSnap := append([]types.Message(nil), s.history...)
	view := ApplyToolResultClearing(s.history, s.clearedCalls)
	prov := s.provider
	model := s.model
	s.mu.Unlock()

	// The summary is written from what the model has been shown, placeholders included; the messages that
	// stay keep their full text.
	cut := compactionCut(view, opts)
	if cut <= 0 {
		s.emit(KernelEvent{Type: EventNotice, Text: "Nothing to compact yet."})
		return CompactResult{Compacted: false, KeptCount: len(histSnap)}, nil
	}

	if blocked, reason, herr := s.runBeforeCompactHooks(ctx, len(histSnap), opts.Instructions); herr != nil {
		return CompactResult{}, herr
	} else if blocked {
		if reason == "" {
			reason = "Compaction blocked by hook."
		}
		s.emit(KernelEvent{Type: EventNotice, Text: reason})
		return CompactResult{Compacted: false, KeptCount: len(histSnap)}, nil
	}

	dropped := view[:cut]
	kept := histSnap[cut:]
	sum, err := s.summarizeMessages(ctx, prov, model, dropped, opts)
	if err != nil {
		return CompactResult{}, err
	}

	body := sum.Text
	if sum.Verbatim != "" {
		body += "\n\n" + sum.Verbatim
	}
	formatted := FormatCompactionSummary(body)
	at := time.Now().UnixMilli()
	nodeID := newHistoryID()
	compMsg := types.Message{
		ID:      nodeID,
		Role:    "user",
		Kind:    "compaction",
		Content: []types.ContentPart{{Type: "text", Text: formatted}},
	}

	s.mu.Lock()
	var prevHead *string
	if s.headID != nil {
		h := *s.headID
		prevHead = &h
	}
	// The branch nodes line up with the history, so each kept message can say which node it was copied from.
	branch, _ := types.ReconstructBranchHistory(s.nodes, s.headID)
	compNode := types.HistoryNode{
		ID:          nodeID,
		ParentID:    prevHead,
		At:          at,
		Message:     compMsg,
		ResetBranch: true,
	}
	s.nodes[compNode.ID] = &compNode
	s.nodeOrder = append(s.nodeOrder, compNode.ID)

	prevID := compNode.ID
	keptNodes := make([]types.HistoryNode, 0, len(kept))
	nextHistory := make([]types.Message, 0, 1+len(kept))
	nextHistory = append(nextHistory, compMsg)

	for i, msg := range kept {
		nid := newHistoryID()
		cloned := msg
		cloned.ID = nid
		p := prevID
		node := types.HistoryNode{ID: nid, ParentID: &p, At: at, Message: cloned}
		if len(branch) == len(histSnap) {
			if src := branch[cut+i]; src.OriginID != "" {
				node.OriginID = src.OriginID
			} else {
				node.OriginID = src.ID
			}
		}
		s.nodes[nid] = &node
		s.nodeOrder = append(s.nodeOrder, nid)
		keptNodes = append(keptNodes, node)
		nextHistory = append(nextHistory, cloned)
		prevID = nid
	}
	headCopy := prevID
	s.headID = &headCopy
	s.history = nextHistory
	s.lastContextTokens = 0
	s.mu.Unlock()

	s.notifyHistory(types.HistoryEvent{
		Type:    types.HistoryEventCompaction,
		Node:    &compNode,
		Summary: sum.Text,
		Kept:    keptNodes,
	})
	result := CompactResult{
		Compacted:    true,
		Summary:      sum.Text,
		DroppedCount: len(dropped),
		KeptCount:    len(kept),
		NodeID:       compNode.ID,
		Auto:         opts.auto,
		Degraded:     sum.Degraded,
		Reason:       sum.Reason,
	}
	s.rebuildLogAndReset("compacted", compactionNotice(result))
	return result, nil
}

func (s *Session) rebuildLogAndReset(reason, noticeText string) {
	s.mu.Lock()
	s.rebuildLogLocked(reason, noticeText)
	s.mu.Unlock()
	s.deliver()
}

// rebuildLogLocked replaces the event log with one made from the history and publishes the reset. The
// caller holds s.mu and calls deliver after unlocking.
func (s *Session) rebuildLogLocked(reason, noticeText string) {
	s.log = nil
	s.pending = make(map[string]chan ApprovalResponse)
	s.pendingEvents = make(map[string]KernelEvent)
	s.pendingOrder = nil

	rebuilt := EventsFromHistory(s.history, func(name string) Risk {
		if t, ok := s.toolRegistry.Get(name); ok {
			return t.Risk
		}
		return RiskUnknown
	})
	for _, ev := range rebuilt {
		s.appendEventLocked(ev)
	}
	if noticeText != "" {
		s.appendEventLocked(KernelEvent{Type: EventNotice, Text: noticeText})
	}
	snap := s.snapshotLocked()
	s.publishLocked(KernelEvent{Type: EventHistoryReset, ResetReason: reason, Snapshot: &snap}, nil)
}

func (s *Session) groupToolBatches(calls []types.ContentPart) [][]types.ContentPart {
	var batches [][]types.ContentPart
	var parallel []types.ContentPart
	flush := func() {
		if len(parallel) > 0 {
			batches = append(batches, parallel)
			parallel = nil
		}
	}
	for _, c := range calls {
		if t, ok := s.toolRegistry.Get(c.Name); ok && ToolConcurrencyOf(t) == ConcurrencyParallel {
			parallel = append(parallel, c)
		} else {
			flush()
			batches = append(batches, []types.ContentPart{c})
		}
	}
	flush()
	return batches
}

func (s *Session) hasPendingSteer() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.steerQueue) > 0
}

func (s *Session) hasPendingInsert() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.insertQueue) > 0
}

func (s *Session) drainStepQueues() {
	s.mu.Lock()
	if len(s.steerQueue) == 0 && len(s.insertQueue) == 0 {
		s.mu.Unlock()
		return
	}
	steers := s.steerQueue
	inserts := s.insertQueue
	s.steerQueue = nil
	s.insertQueue = nil
	s.publishQueuesLocked()
	s.mu.Unlock()

	s.deliver()
	for _, item := range steers {
		s.commitUserText(item.Text)
	}
	for _, item := range inserts {
		s.commitInsertedText(item.Text, item.Source)
	}
}

// dequeueNextUserTurn commits the next queued input and returns ok=true. With nothing queued it ends the
// turn under the same lock: releasing the session any later would let Steer, Insert, or FollowUp see a
// running turn and leave their input behind a loop that has already decided to stop.
func (s *Session) dequeueNextUserTurn() (item types.QueuedInput, nodeID string, ended *turnEnd, ok bool) {
	s.mu.Lock()
	switch {
	case len(s.steerQueue) > 0:
		item, s.steerQueue = s.steerQueue[0], s.steerQueue[1:]
	case len(s.insertQueue) > 0:
		item, s.insertQueue = s.insertQueue[0], s.insertQueue[1:]
	case len(s.followUpQueue) > 0:
		item, s.followUpQueue = s.followUpQueue[0], s.followUpQueue[1:]
	default:
		end := s.endTurnLocked()
		s.mu.Unlock()
		return types.QueuedInput{}, "", end, false
	}
	s.publishQueuesLocked()
	s.mu.Unlock()
	s.deliver()
	if item.Kind == types.QueueInsert {
		nodeID = s.commitInsertedText(item.Text, item.Source)
	} else {
		nodeID = s.commitUserText(item.Text)
	}
	return item, nodeID, nil, true
}

// publishQueuesLocked reports the queues as they are now. The caller holds s.mu and calls deliver after
// unlocking.
func (s *Session) publishQueuesLocked() {
	q := s.queuesLocked()
	s.publishLocked(KernelEvent{Type: EventQueueChanged, Steer: q.Steer, Insert: q.Insert, FollowUp: q.FollowUp}, nil)
}

func (s *Session) commitUserText(text string) string {
	return s.commitUserMessage(text, "", "")
}

func (s *Session) commitInsertedText(text, source string) string {
	return s.commitUserMessage(text, "insert", source)
}

func (s *Session) commitUserMessage(text, kind, source string) string {
	nodeID := s.commit(types.Message{Role: "user", Kind: kind, Content: []types.ContentPart{{Type: "text", Text: text}}})
	// A queued message starts another turn without a status event, so the message itself ends the last one's step.
	s.emitApplying(func() { s.turnStep = nil }, KernelEvent{Type: EventUser, Text: text, NodeID: nodeID, Kind: kind, Source: source})
	return nodeID
}

// systemPromptParts are the pieces the system prompt is made of, in order: the session's own prompt (and the
// workspace sentence), the capability packs' prompts, then the workspace's instruction files.
type systemPromptParts struct {
	base         []string
	packs        []PackPrompt
	instructions []InstructionFile
}

func (s *Session) systemPromptParts() systemPromptParts {
	s.mu.Lock()
	roots := s.roots
	wsMode := s.workspaceMode
	rawInst := append([]InstructionFile(nil), s.rawInstructions...)
	s.mu.Unlock()

	base := []string{s.baseSystem}
	if !s.customSystem {
		if wsMode == types.WorkspaceModeNone {
			base = append(base, "No workspace folder is attached to this session. Answer directly when no local files are needed; if the task requires reading or writing local files, or saving intermediate or final artifacts (such as Markdown, HTML, data, or code), ask the user to attach a workspace folder first.")
		} else if !s.toolRegistry.HasPack("workspace") && !s.toolRegistry.HasPack("coding") {
			base = append(base, DescribeWorkspace("Workspace", roots, "Use the provided workspace tools to inspect and change files inside %s."))
		}
	}
	return systemPromptParts{base: base, packs: s.toolRegistry.PackPrompts(), instructions: rawInst}
}

func (s *Session) buildSystemPrompt() string {
	p := s.systemPromptParts()
	parts := slices.Clone(p.base)
	for _, pp := range p.packs {
		parts = append(parts, pp.Prompt)
	}
	return WithInstructions(strings.Join(parts, "\n\n"), p.instructions)
}

// WorkspaceUpdate describes an atomic workspace attachment, addition of folders or one-way upgrade on an idle Session.
type WorkspaceUpdate struct {
	// Roots may be left out for an upgrade, which keeps the session's folders. To add folders, it is all of them.
	Roots []types.WorkspaceRoot
	Mode  types.WorkspaceMode
	// Packs are the ones to mount. When folders are added they replace those the session has, which are about the
	// folders it had.
	Packs         []*CapabilityPack
	Instructions  []InstructionFile
	Skills        []SkillEntry
	ReplaceSkills bool
}

// ConfigureWorkspace attaches a workspace to a `none` session, adds folders after those of another, or upgrades
// `general` -> `coding` while idle, updating tools, instructions, skills, and emitting EventWorkspaceChanged.
func (s *Session) ConfigureWorkspace(ctx context.Context, upd WorkspaceUpdate) error {
	if err := s.lockPastRewrite(ctx); err != nil {
		return err
	}
	if err := s.idleErrLocked("change workspace"); err != nil {
		s.mu.Unlock()
		return err
	}

	curMode := s.workspaceMode
	target := upd.Roots
	if len(target) == 0 && curMode != types.WorkspaceModeNone && upd.Mode == types.WorkspaceModeCoding {
		target = s.roots
	}
	targetMode, err := types.ResolveWorkspaceMode(upd.Mode, types.RootsCwd(target))
	if err == nil {
		err = types.CheckRoots(target)
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}

	// Judged here and not only by the caller, who may have looked before someone else added a folder.
	attaches := curMode == types.WorkspaceModeNone
	adds := types.AddsRoots(s.roots, target)
	keeps := !attaches && types.SameRoots(s.roots, target)
	upgrades := curMode == types.WorkspaceModeGeneral && targetMode == types.WorkspaceModeCoding
	switch {
	case curMode == targetMode && (attaches || keeps):
		s.mu.Unlock()
		return nil
	case curMode != targetMode && !attaches && !upgrades:
		s.mu.Unlock()
		return fmt.Errorf("Cannot change workspace mode from %s to %s.", curMode, targetMode)
	case !attaches && !adds && !keeps:
		s.mu.Unlock()
		return errors.New("Cannot change workspace directory on an active session; start a new session instead.")
	}

	var mountedIDs []string
	var replaced []*CapabilityPack
	rollback := func() {
		for _, id := range slices.Backward(mountedIDs) {
			_, _ = s.toolRegistry.Unmount(context.Background(), id)
		}
	}
	for _, p := range upd.Packs {
		if p == nil {
			continue
		}
		if adds && s.toolRegistry.HasPack(p.ID) {
			replaced = append(replaced, p)
			continue
		}
		if err := s.toolRegistry.Mount(p); err != nil {
			rollback()
			s.mu.Unlock()
			return err
		}
		mountedIDs = append(mountedIDs, p.ID)
	}

	if upd.ReplaceSkills {
		if len(upd.Skills) > 0 {
			if err := s.toolRegistry.ReplacePack(ctx, CreateSkillsPack(upd.Skills)); err != nil {
				rollback()
				s.mu.Unlock()
				return err
			}
		} else if s.toolRegistry.HasPack("skills") {
			if _, err := s.toolRegistry.Unmount(ctx, "skills"); err != nil {
				rollback()
				s.mu.Unlock()
				return err
			}
		}
		rawSkills := make([]SkillEntry, len(upd.Skills))
		copy(rawSkills, upd.Skills)
		skills := make([]types.SkillInfo, len(rawSkills))
		for i, sk := range rawSkills {
			skills[i] = sk.SkillInfo
		}
		s.rawSkills = rawSkills
		s.skills = skills
	}

	// Last, because it can't be undone. A pack that defines the same tools as before does not fail either.
	for _, p := range replaced {
		if err := s.toolRegistry.ReplacePack(ctx, p); err != nil {
			rollback()
			s.mu.Unlock()
			return err
		}
	}

	newRoots := attaches || adds
	if newRoots {
		s.roots = slices.Clone(target)
	}
	if adds {
		// What the user allowed for the rest of the session was about the folders it had.
		clear(s.rememberedApprove)
	}
	s.workspaceMode = targetMode
	if upd.Instructions != nil || newRoots {
		instInfos := make([]types.InstructionInfo, len(upd.Instructions))
		rawInst := make([]InstructionFile, len(upd.Instructions))
		for i, f := range upd.Instructions {
			rawInst[i] = f
			instInfos[i] = f.Info()
		}
		s.rawInstructions = rawInst
		s.instructions = instInfos
	}

	s.publishLocked(KernelEvent{
		Type:          EventWorkspaceChanged,
		Cwd:           types.RootsCwd(s.roots),
		Roots:         slices.Clone(s.roots),
		WorkspaceMode: s.workspaceMode,
		Instructions:  append([]types.InstructionInfo(nil), s.instructions...),
		Skills:        append([]types.SkillInfo(nil), s.skills...),
	}, nil)
	s.mu.Unlock()
	s.deliver()
	return nil
}

func (s *Session) failTool(id, name, message string) types.ContentPart {
	s.emit(KernelEvent{
		Type:    EventToolResult,
		ID:      id,
		Name:    name,
		Content: message,
		IsError: true,
	})
	isErr := true
	return types.ContentPart{
		Type:    "tool_result",
		CallID:  id,
		Content: message,
		IsError: &isErr,
	}
}

func (s *Session) commit(message types.Message) string {
	s.mu.Lock()
	id := message.ID
	if id == "" {
		id = newHistoryID()
	}
	committed := message
	committed.ID = id
	at := time.Now().UnixMilli()
	if committed.Meta != nil && committed.Meta.At != 0 {
		at = committed.Meta.At
	}
	var parentCopy *string
	if s.headID != nil {
		p := *s.headID
		parentCopy = &p
	}
	node := types.HistoryNode{
		ID:          id,
		ParentID:    parentCopy,
		At:          at,
		Message:     committed,
		ResetBranch: committed.Kind == "compaction",
	}
	s.nodes[id] = &node
	s.nodeOrder = append(s.nodeOrder, id)
	headCopy := id
	s.headID = &headCopy
	s.history = append(s.history, committed)

	msgListeners := make([]func(types.Message), 0, len(s.messageListeners))
	for _, fn := range s.messageListeners {
		msgListeners = append(msgListeners, fn)
	}
	s.mu.Unlock()

	for _, fn := range msgListeners {
		safeInvokeMsg(fn, committed)
	}
	s.notifyHistory(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &node})
	return id
}

func (s *Session) addHook(h SessionHooks) func() {
	s.mu.Lock()
	s.nextExtID++
	id := s.nextExtID
	s.hooks = append(s.hooks, hookEntry{id: id, hook: h})
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.hooks = slices.DeleteFunc(s.hooks, func(e hookEntry) bool { return e.id == id })
		s.mu.Unlock()
	}
}

func (s *Session) addContextTransform(fn ContextTransform) func() {
	s.mu.Lock()
	s.nextExtID++
	id := s.nextExtID
	s.contextTransforms = append(s.contextTransforms, transformEntry{id: id, fn: fn})
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.contextTransforms = slices.DeleteFunc(s.contextTransforms, func(e transformEntry) bool { return e.id == id })
		s.mu.Unlock()
	}
}

func (s *Session) addPolicy(p ApprovalPolicy) func() {
	if p == nil {
		return func() {}
	}
	s.mu.Lock()
	s.nextExtID++
	id := s.nextExtID
	s.policies = append(s.policies, policyEntry{id: id, policy: p})
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.policies = slices.DeleteFunc(s.policies, func(e policyEntry) bool { return e.id == id })
		s.mu.Unlock()
	}
}

func (s *Session) hooksSnapshot() []SessionHooks {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SessionHooks, len(s.hooks))
	for i, e := range s.hooks {
		out[i] = e.hook
	}
	return out
}

func (s *Session) transformsSnapshot() []ContextTransform {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ContextTransform, len(s.contextTransforms))
	for i, e := range s.contextTransforms {
		out[i] = e.fn
	}
	return out
}

func (s *Session) effectivePolicy() ApprovalPolicy {
	s.mu.Lock()
	base := s.policy
	extra := make([]ApprovalPolicy, 0, len(s.policies))
	for _, p := range s.policies {
		if p.policy != nil {
			extra = append(extra, p.policy)
		}
	}
	s.mu.Unlock()
	if len(extra) == 0 {
		return base
	}
	all := make([]ApprovalPolicy, 0, 1+len(extra))
	if base != nil {
		all = append(all, base)
	}
	all = append(all, extra...)
	return ComposePolicies(all...)
}

func (s *Session) retryTurnInfo() (nodeID, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.headID != nil {
		nodeID = *s.headID
	}
	if len(s.history) > 0 {
		last := s.history[len(s.history)-1]
		var parts []string
		for _, p := range last.Content {
			if p.Type == "text" {
				parts = append(parts, p.Text)
			}
		}
		text = strings.Join(parts, "\n")
	}
	return nodeID, text
}

func (s *Session) headIDString() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.headID == nil {
		return ""
	}
	return *s.headID
}

func (s *Session) runBeforeTurnHooks(ctx context.Context, userNodeID, text string) (blocked bool, notice, extraInsert string, err error) {
	cwd, roots := s.workspace()
	wsMode := s.WorkspaceMode()
	var noticeParts []string
	var insertParts []string
	for _, h := range s.hooksSnapshot() {
		if h.BeforeTurn == nil {
			continue
		}
		res, herr := h.BeforeTurn(ctx, BeforeTurnContext{
			SessionID:     s.sessionID,
			UserNodeID:    userNodeID,
			Text:          text,
			Cwd:           cwd,
			Roots:         roots,
			WorkspaceMode: wsMode,
		})
		if herr != nil {
			return false, "", "", herr
		}
		if res == nil {
			continue
		}
		if res.Notice != "" {
			noticeParts = append(noticeParts, res.Notice)
		}
		if strings.TrimSpace(res.ExtraInsert) != "" {
			insertParts = append(insertParts, res.ExtraInsert)
		}
		if res.Block {
			if res.Reason != "" {
				noticeParts = append(noticeParts, res.Reason)
			} else if len(noticeParts) == 0 {
				noticeParts = append(noticeParts, "Turn blocked by plugin hook.")
			}
			return true, strings.Join(noticeParts, "\n"), "", nil
		}
	}
	return false, strings.Join(noticeParts, "\n"), strings.Join(insertParts, "\n"), nil
}

func (s *Session) runAfterTurnHooks(ctx context.Context, userNodeID, status string, hadSideEffect bool) {
	cwd, roots := s.workspace()
	wsMode := s.WorkspaceMode()
	headID := s.headIDString()
	for _, h := range s.hooksSnapshot() {
		if h.AfterTurn == nil {
			continue
		}
		_ = h.AfterTurn(ctx, AfterTurnContext{
			SessionID:          s.sessionID,
			UserNodeID:         userNodeID,
			HeadNodeID:         headID,
			Status:             status,
			HadSideEffectTools: hadSideEffect,
			Cwd:                cwd,
			Roots:              roots,
			WorkspaceMode:      wsMode,
		})
	}
}

func (s *Session) runBeforeCompactHooks(ctx context.Context, msgCount int, instructions string) (bool, string, error) {
	cwd, roots := s.workspace()
	for _, h := range s.hooksSnapshot() {
		if h.BeforeCompact == nil {
			continue
		}
		res, err := h.BeforeCompact(ctx, BeforeCompactContext{
			SessionID:    s.sessionID,
			MessageCount: msgCount,
			Instructions: instructions,
			Cwd:          cwd,
			Roots:        roots,
		})
		if err != nil {
			return false, "", err
		}
		if res != nil && res.Block {
			return true, res.Reason, nil
		}
	}
	return false, "", nil
}

// RunBeforeForkHooks executes registered BeforeFork hooks before cloning history.
func (s *Session) RunBeforeForkHooks(ctx context.Context, targetNodeID *string) error {
	cwd, roots := s.workspace()
	wsMode := s.WorkspaceMode()
	for _, h := range s.hooksSnapshot() {
		if h.BeforeFork == nil {
			continue
		}
		res, err := h.BeforeFork(ctx, BeforeForkContext{
			SourceSessionID: s.sessionID,
			TargetNodeID:    targetNodeID,
			Cwd:             cwd,
			Roots:           roots,
			WorkspaceMode:   wsMode,
		})
		if err != nil {
			return err
		}
		if res != nil && res.Block {
			reason := res.Reason
			if reason == "" {
				reason = "Fork blocked by plugin hook."
			}
			return errors.New(reason)
		}
	}
	return nil
}

// RunAfterForkHooks notifies registered AfterFork hooks once a forked session is live.
func (s *Session) RunAfterForkHooks(ctx context.Context, forkedSessionID string, targetNodeID *string) {
	for _, h := range s.hooksSnapshot() {
		if h.AfterFork == nil {
			continue
		}
		_ = h.AfterFork(ctx, AfterForkContext{
			SourceSessionID: s.sessionID,
			ForkedSessionID: forkedSessionID,
			TargetNodeID:    targetNodeID,
		})
	}
}

// RunBeforeRollbackHooks executes registered BeforeRollback hooks prior to rewinding state.
func (s *Session) RunBeforeRollbackHooks(ctx context.Context, targetNodeID *string, mode types.RollbackMode, scope types.RollbackScope) error {
	cwd, roots := s.workspace()
	wsMode := s.WorkspaceMode()
	for _, h := range s.hooksSnapshot() {
		if h.BeforeRollback == nil {
			continue
		}
		res, err := h.BeforeRollback(ctx, BeforeRollbackContext{
			SessionID:     s.sessionID,
			TargetNodeID:  targetNodeID,
			Mode:          mode,
			Scope:         scope,
			Cwd:           cwd,
			Roots:         roots,
			WorkspaceMode: wsMode,
		})
		if err != nil {
			return err
		}
		if res != nil && res.Block {
			reason := res.Reason
			if reason == "" {
				reason = "Rollback blocked by plugin hook."
			}
			return errors.New(reason)
		}
	}
	return nil
}

// RunAfterRollbackHooks notifies registered AfterRollback hooks once rollback completes.
func (s *Session) RunAfterRollbackHooks(ctx context.Context, headNodeID *string, mode types.RollbackMode, scope types.RollbackScope, restoredFiles int) {
	for _, h := range s.hooksSnapshot() {
		if h.AfterRollback == nil {
			continue
		}
		_ = h.AfterRollback(ctx, AfterRollbackContext{
			SessionID:     s.sessionID,
			HeadNodeID:    headNodeID,
			Mode:          mode,
			Scope:         scope,
			RestoredFiles: restoredFiles,
		})
	}
}

func cloneHistoryNode(n *types.HistoryNode) types.HistoryNode {
	if n == nil {
		return types.HistoryNode{}
	}
	cp := *n
	if n.ParentID != nil {
		p := *n.ParentID
		cp.ParentID = &p
	}
	cp.Message = cloneMessage(n.Message)
	return cp
}

func cloneMessage(m types.Message) types.Message {
	cp := m
	if m.Content != nil {
		cp.Content = make([]types.ContentPart, len(m.Content))
		for i, p := range m.Content {
			cpPart := p
			if p.Input != nil {
				cpPart.Input = slices.Clone(p.Input)
			}
			if p.IsError != nil {
				b := *p.IsError
				cpPart.IsError = &b
			}
			if p.Parts != nil {
				cpPart.Parts = make([]types.ToolResultPart, len(p.Parts))
				for j, sub := range p.Parts {
					cpSub := sub
					if sub.Bytes != nil {
						v := *sub.Bytes
						cpSub.Bytes = &v
					}
					cpPart.Parts[j] = cpSub
				}
			}
			cp.Content[i] = cpPart
		}
	}
	if m.Native != nil {
		np := *m.Native
		if m.Native.Payload != nil {
			np.Payload = slices.Clone(m.Native.Payload)
		}
		cp.Native = &np
	}
	if m.Meta != nil {
		mp := *m.Meta
		if m.Meta.Usage.CacheReadTokens != nil {
			v := *m.Meta.Usage.CacheReadTokens
			mp.Usage.CacheReadTokens = &v
		}
		cp.Meta = &mp
	}
	return cp
}

func (s *Session) notifyHistory(ev types.HistoryEvent) {
	s.mu.Lock()
	listeners := make([]func(types.HistoryEvent), 0, len(s.historyListeners))
	for _, fn := range s.historyListeners {
		listeners = append(listeners, fn)
	}
	s.mu.Unlock()
	for _, fn := range listeners {
		safeInvokeHistory(fn, ev)
	}
}

func (s *Session) appendEventLocked(e KernelEvent) LoggedEvent {
	s.seq++
	logged := LoggedEvent{KernelEvent: e, Seq: s.seq}
	switch {
	case IsRequestEvent(e.Type):
		s.noteRequestLocked(&logged)
	case !IsTransient(e.Type):
		s.log = appendBounded(s.log, logged, maxEventLog)
	}
	return logged
}

// appendBounded appends ev to log and drops the oldest event once there are more than limit.
func appendBounded(log []LoggedEvent, ev LoggedEvent, limit int) []LoggedEvent {
	log = append(log, ev)
	if len(log) > limit {
		log = log[1:]
	}
	return log
}

func safeInvokeMsg(fn func(types.Message), m types.Message) {
	defer func() { _ = recover() }()
	fn(m)
}

func safeInvokeHistory(fn func(types.HistoryEvent), ev types.HistoryEvent) {
	defer func() { _ = recover() }()
	fn(ev)
}

func newHistoryID() string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return "e_" + strconv.FormatInt(time.Now().UnixMilli(), 36) + "_" + hex.EncodeToString(rnd[:])
}

func clipOutput(out types.ToolOutput) types.ToolOutput {
	if len([]rune(out.Text)) <= maxToolOutput {
		return out
	}
	cp := out
	cp.Text = sliceRunes(out.Text, maxToolOutput) + "\n…[truncated]"
	return cp
}

func clipLiveTail(text string) string {
	tail, _ := LastRunes(text, maxToolOutput)
	return tail
}

// LastRunes returns the last n characters of text and whether anything was cut off before them. It
// reads only that end, so keeping the tail of a stream costs the same however long the stream gets.
func LastRunes(text string, n int) (string, bool) {
	if len(text) <= n {
		return text, false
	}
	start := len(text)
	for ; n > 0 && start > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(text[:start])
		start -= size
	}
	return text[start:], start > 0
}

func redactToolOutput(out types.ToolOutput, secrets []string) types.ToolOutput {
	if len(secrets) == 0 {
		return out
	}
	redText := RedactSecrets(out.Text, secrets)
	var redParts []types.ToolResultPart
	if len(out.Parts) > 0 {
		redParts = make([]types.ToolResultPart, len(out.Parts))
		for i, p := range out.Parts {
			if p.Type == "text" {
				p.Text = RedactSecrets(p.Text, secrets)
			}
			redParts[i] = p
		}
	}
	out.Text = redText
	out.Parts = redParts
	return out
}

func messagePreview(m types.Message) string {
	var parts []string
	for _, p := range m.Content {
		switch p.Type {
		case "text":
			if t := strings.TrimSpace(p.Text); t != "" {
				parts = append(parts, t)
			}
		case "image":
			parts = append(parts, "[image: "+p.MimeType+"]")
		case "tool_call":
			parts = append(parts, "["+p.Name+"]")
		case "tool_result":
			if p.IsError != nil && *p.IsError {
				parts = append(parts, "[tool error]")
			} else {
				parts = append(parts, "[tool result]")
			}
		}
	}
	joined := strings.TrimSpace(previewWSRe.ReplaceAllString(strings.Join(parts, " "), " "))
	r := []rune(joined)
	if len(r) > 80 {
		return string(r[:79]) + "…"
	}
	return joined
}
