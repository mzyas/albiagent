package server

import (
	"context"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// SessionBuildInfo describes a session being constructed so ManagerPlugins can attach per-session plugins.
type SessionBuildInfo struct {
	SessionID     string
	Cwd           string // the first of Roots
	Roots         []types.WorkspaceRoot
	WorkspaceMode types.WorkspaceMode
	Provider      string
	Model         string
	ForkedFrom    *types.ForkOrigin
}

// SessionPluginFactory produces per-session core Plugins whenever SessionManager builds or resumes a session.
type SessionPluginFactory func(ctx context.Context, info SessionBuildInfo) ([]core.Plugin, error)

// CommandContext passes the resolved target session and JSON payload to a plugin-registered HTTP command.
type CommandContext struct {
	SessionID string
	Session   *core.Session
	Managed   *ManagedSession
	Payload   map[string]any
}

// CommandHandler executes a custom orchestration command dispatched through POST /command.
type CommandHandler func(ctx context.Context, cctx CommandContext) (map[string]any, error)

// ManagerHost exposes multi-session orchestration hooks and lifecycle controls to a ManagerPlugin.
type ManagerHost interface {
	RegisterSessionPluginFactory(factory SessionPluginFactory) func()
	RegisterCommand(name string, handler CommandHandler) func()
	Sessions() []*ManagedSession
	Get(id string) *ManagedSession
	Each(visit func(sess *core.Session, id string) func()) func()
	Create(ctx context.Context, opts CreateSessionOptions) (*ManagedSession, error)
	Fork(ctx context.Context, sourceID string, opts ForkSessionOptions) (*ManagedSession, error)
	PreviewRollback(ctx context.Context, sessionID string, opts RollbackSessionOptions) (core.RollbackPreview, error)
	Rollback(ctx context.Context, sessionID string, opts RollbackSessionOptions) (core.RollbackResult, error)
}

// ManagerPlugin extends SessionManager with session plugin factories and custom orchestration commands.
type ManagerPlugin interface {
	ID() string
	Install(ctx context.Context, host ManagerHost) error
	Uninstall(ctx context.Context) error
}

type managerOrchestratorBridge struct {
	m *SessionManager
}

func (b *managerOrchestratorBridge) ForkSession(ctx context.Context, req core.ForkRequest) (core.ForkResult, error) {
	ms, err := b.m.Fork(ctx, req.SourceSessionID, ForkSessionOptions{
		TargetNodeID:  req.TargetNodeID,
		Cwd:           req.Cwd,
		WorkspaceMode: req.WorkspaceMode,
		Provider:      req.Provider,
		Model:         req.Model,
	})
	if err != nil {
		return core.ForkResult{}, err
	}
	var origin types.ForkOrigin
	if ms.ForkedFrom != nil {
		origin = *ms.ForkedFrom
	}
	return core.ForkResult{
		SessionID:     ms.ID,
		Cwd:           ms.Session.Cwd(),
		WorkspaceMode: ms.Session.WorkspaceMode(),
		ForkedFrom:    origin,
	}, nil
}

func (b *managerOrchestratorBridge) PreviewRollback(ctx context.Context, req core.RollbackRequest) (core.RollbackPreview, error) {
	return b.m.PreviewRollback(ctx, req.SessionID, RollbackSessionOptions{
		TargetID: req.TargetID,
		Mode:     req.Mode,
		Scope:    req.Scope,
	})
}

func (b *managerOrchestratorBridge) RollbackSession(ctx context.Context, req core.RollbackRequest) (core.RollbackResult, error) {
	return b.m.Rollback(ctx, req.SessionID, RollbackSessionOptions{
		TargetID: req.TargetID,
		Mode:     req.Mode,
		Scope:    req.Scope,
	})
}
