package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// InsertOptions customizes an orchestration or user mid-turn insertion.
type InsertOptions struct {
	Source string
}

// ForkRequest asks the host orchestrator to fork an independent session from a checkpoint.
type ForkRequest struct {
	SourceSessionID string
	TargetNodeID    *string
	Cwd             string
	WorkspaceMode   types.WorkspaceMode
	Provider        string
	Model           string
}

// ForkResult summarizes a newly created forked session returned via OrchestratorBridge.
type ForkResult struct {
	SessionID     string              `json:"sessionId"`
	Cwd           string              `json:"cwd"`
	WorkspaceMode types.WorkspaceMode `json:"workspaceMode"`
	ForkedFrom    types.ForkOrigin    `json:"forkedFrom"`
}

// RollbackRequest configures previewing or applying a timeline/workspace rollback.
type RollbackRequest struct {
	SessionID string
	TargetID  *string
	Mode      types.RollbackMode
	Scope     types.RollbackScope
}

// RollbackFileChange describes one disk file operation predicted or performed by rollback.
type RollbackFileChange struct {
	Path   string `json:"path"`
	Action string `json:"action"` // "restore" | "recreate" | "delete"
}

// RollbackPreview reports the effect of a rollback before modifying state.
type RollbackPreview struct {
	TargetHeadID       *string                    `json:"targetHeadId"`
	Scope              types.RollbackScope        `json:"scope"`
	Mode               types.RollbackMode         `json:"mode"`
	DroppedMessages    int                        `json:"droppedMessages"`
	WorkspaceAvailable bool                       `json:"workspaceAvailable"`
	Backend            *types.SnapshotBackendKind `json:"backend,omitempty"`
	Partial            bool                       `json:"partial,omitempty"`
	Warnings           []string                   `json:"warnings,omitempty"`
	Files              []RollbackFileChange       `json:"files"`
}

// RollbackResult summarizes what rollback changed plus an undo snapshot identifier when files moved.
type RollbackResult struct {
	HeadID             *string              `json:"headId"`
	Scope              types.RollbackScope  `json:"scope"`
	Mode               types.RollbackMode   `json:"mode"`
	RestoredFiles      []RollbackFileChange `json:"restoredFiles"`
	UndoSnapshotID     string               `json:"undoSnapshotId,omitempty"`
	UndoCheckpointNote string               `json:"undoCheckpointNote,omitempty"`
	Warnings           []string             `json:"warnings,omitempty"`
}

// OrchestratorBridge lets session-level plugins invoke multi-session Fork and Rollback operations
// owned by a host SessionManager without coupling core to server.
type OrchestratorBridge interface {
	ForkSession(ctx context.Context, req ForkRequest) (ForkResult, error)
	PreviewRollback(ctx context.Context, req RollbackRequest) (RollbackPreview, error)
	RollbackSession(ctx context.Context, req RollbackRequest) (RollbackResult, error)
}

// Plugin is an orchestration plugin mounted onto a Session.
type Plugin interface {
	ID() string
	Install(ctx context.Context, host PluginHost) error
	Uninstall(ctx context.Context) error
}

// PluginInfo summarizes an installed plugin on a Session.
type PluginInfo struct {
	ID    string   `json:"id"`
	Packs []string `json:"packs,omitempty"`
}

// PluginHost exposes controlled orchestration primitives to a Plugin during Install/Uninstall.
type PluginHost interface {
	SessionID() string
	Cwd() string
	Roots() []types.WorkspaceRoot
	WorkspaceMode() types.WorkspaceMode
	MountPack(pack *CapabilityPack) error
	UnmountPack(ctx context.Context, packID string) error
	AddHooks(hooks SessionHooks) func()
	AddContextTransform(transform ContextTransform) func()
	AddPolicy(policy ApprovalPolicy) func()
	OnEvent(listener func(LoggedEvent)) func()
	Insert(text string, opts ...InsertOptions) (types.QueuedInput, error)
	Steer(text string) (types.QueuedInput, error)
	FollowUp(text string) (types.QueuedInput, error)
	EmitNotice(text string)
	SpawnSubagent(opts SubagentOptions) (types.BackgroundTaskState, error)
	Snapshot() Snapshot
	Checkpoints() []types.CheckpointInfo
	TreeState() types.SessionTreeState
	Orchestrator() OrchestratorBridge
}

type hookEntry struct {
	id   int
	hook SessionHooks
}

type transformEntry struct {
	id int
	fn ContextTransform
}

type policyEntry struct {
	id     int
	policy ApprovalPolicy
}

type installedPlugin struct {
	mu           sync.Mutex
	plugin       Plugin
	packIDs      []string
	cleanups     []func()
	uninstalling bool
}

type sessionPluginHost struct {
	s      *Session
	record *installedPlugin
}

func (h *sessionPluginHost) SessionID() string {
	return h.s.SessionID()
}

func (h *sessionPluginHost) Cwd() string {
	return h.s.Cwd()
}

func (h *sessionPluginHost) Roots() []types.WorkspaceRoot {
	return h.s.Roots()
}

func (h *sessionPluginHost) WorkspaceMode() types.WorkspaceMode {
	return h.s.WorkspaceMode()
}

func (h *sessionPluginHost) MountPack(pack *CapabilityPack) error {
	if err := h.s.MountPack(pack); err != nil {
		return err
	}
	h.record.mu.Lock()
	h.record.packIDs = append(h.record.packIDs, pack.ID)
	h.record.mu.Unlock()
	return nil
}

func (h *sessionPluginHost) UnmountPack(ctx context.Context, packID string) error {
	_, err := h.s.UnmountPack(ctx, packID)
	if err == nil {
		h.record.mu.Lock()
		h.record.packIDs = slices.DeleteFunc(h.record.packIDs, func(id string) bool { return id == packID })
		h.record.mu.Unlock()
	}
	return err
}

func (h *sessionPluginHost) AddHooks(hooks SessionHooks) func() {
	off := h.s.addHook(hooks)
	h.record.mu.Lock()
	h.record.cleanups = append(h.record.cleanups, off)
	h.record.mu.Unlock()
	return off
}

func (h *sessionPluginHost) AddContextTransform(transform ContextTransform) func() {
	off := h.s.addContextTransform(transform)
	h.record.mu.Lock()
	h.record.cleanups = append(h.record.cleanups, off)
	h.record.mu.Unlock()
	return off
}

func (h *sessionPluginHost) AddPolicy(policy ApprovalPolicy) func() {
	off := h.s.addPolicy(policy)
	h.record.mu.Lock()
	h.record.cleanups = append(h.record.cleanups, off)
	h.record.mu.Unlock()
	return off
}

func (h *sessionPluginHost) OnEvent(listener func(LoggedEvent)) func() {
	off := h.s.On(listener)
	h.record.mu.Lock()
	h.record.cleanups = append(h.record.cleanups, off)
	h.record.mu.Unlock()
	return off
}

func (h *sessionPluginHost) Insert(text string, opts ...InsertOptions) (types.QueuedInput, error) {
	if len(opts) == 0 {
		return h.s.Insert(text, InsertOptions{Source: "plugin:" + h.record.plugin.ID()})
	}
	return h.s.Insert(text, opts...)
}

func (h *sessionPluginHost) Steer(text string) (types.QueuedInput, error) {
	return h.s.Steer(text)
}

func (h *sessionPluginHost) FollowUp(text string) (types.QueuedInput, error) {
	return h.s.FollowUp(text)
}

func (h *sessionPluginHost) EmitNotice(text string) {
	h.s.EmitNotice(text)
}

func (h *sessionPluginHost) SpawnSubagent(opts SubagentOptions) (types.BackgroundTaskState, error) {
	return h.s.SpawnSubagent(opts)
}

func (h *sessionPluginHost) Snapshot() Snapshot {
	return h.s.Snapshot()
}

func (h *sessionPluginHost) Checkpoints() []types.CheckpointInfo {
	return h.s.Checkpoints()
}

func (h *sessionPluginHost) TreeState() types.SessionTreeState {
	return h.s.TreeState()
}

func (h *sessionPluginHost) Orchestrator() OrchestratorBridge {
	return h.s.Orchestrator()
}

// UsePlugin dynamically installs an orchestration Plugin onto an idle Session,
// rolling back any mounted packs, hooks, transforms, policies, or listeners if Install fails.
func (s *Session) UsePlugin(ctx context.Context, p Plugin) error {
	if p == nil || strings.TrimSpace(p.ID()) == "" {
		return errors.New("Plugin id must not be empty.")
	}
	id := p.ID()

	s.mu.Lock()
	if err := s.idleErrLocked("install plugin"); err != nil {
		s.mu.Unlock()
		return err
	}
	if _, exists := s.plugins[id]; exists {
		s.mu.Unlock()
		return fmt.Errorf("Plugin %q is already installed.", id)
	}
	rec := &installedPlugin{plugin: p}
	s.plugins[id] = rec
	s.pluginOrder = append(s.pluginOrder, id)
	s.mu.Unlock()

	host := &sessionPluginHost{s: s, record: rec}
	if err := p.Install(ctx, host); err != nil {
		s.cleanupPluginRecord(context.Background(), rec)
		s.mu.Lock()
		delete(s.plugins, id)
		s.pluginOrder = slices.DeleteFunc(s.pluginOrder, func(pid string) bool { return pid == id })
		s.mu.Unlock()
		return err
	}
	return nil
}

// RemovePlugin uninstalls a plugin by ID on an idle Session and releases its registered resources.
func (s *Session) RemovePlugin(ctx context.Context, id string) (bool, error) {
	s.mu.Lock()
	if err := s.idleErrLocked("remove plugin"); err != nil {
		s.mu.Unlock()
		return false, err
	}
	rec, ok := s.plugins[id]
	if !ok || rec.uninstalling {
		s.mu.Unlock()
		return false, nil
	}
	rec.uninstalling = true
	delete(s.plugins, id)
	s.pluginOrder = slices.DeleteFunc(s.pluginOrder, func(pid string) bool { return pid == id })
	s.mu.Unlock()

	err := rec.plugin.Uninstall(ctx)
	s.cleanupPluginRecord(ctx, rec)
	return true, err
}

// Plugins returns snapshots of currently installed plugins in installation order.
func (s *Session) Plugins() []PluginInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PluginInfo, 0, len(s.pluginOrder))
	for _, id := range s.pluginOrder {
		if rec, ok := s.plugins[id]; ok {
			rec.mu.Lock()
			packs := slices.Clone(rec.packIDs)
			rec.mu.Unlock()
			out = append(out, PluginInfo{
				ID:    id,
				Packs: packs,
			})
		}
	}
	return out
}

func (s *Session) cleanupPluginRecord(ctx context.Context, rec *installedPlugin) {
	rec.mu.Lock()
	cleanups := rec.cleanups
	packIDs := rec.packIDs
	rec.cleanups = nil
	rec.packIDs = nil
	rec.mu.Unlock()

	for _, fn := range slices.Backward(cleanups) {
		if fn != nil {
			fn()
		}
	}
	for _, packID := range slices.Backward(packIDs) {
		_, _ = s.toolRegistry.Unmount(ctx, packID)
	}
}
