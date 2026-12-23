package core

import (
	"context"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// BeforeModelCallContext carries the outbound view of a model request (never mutates Session.history).
type BeforeModelCallContext struct {
	Provider string
	Model    string
	Step     int
	System   string
	Messages []types.Message
	Tools    []types.ToolSpec
	Cwd      string
	Roots    []types.WorkspaceRoot
}

// BeforeModelCallResult optionally overrides system, messages, or tools for a single step.
type BeforeModelCallResult struct {
	System   *string
	Messages []types.Message
	Tools    []types.ToolSpec
}

// BeforeToolCallContext exposes a validated tool call prior to policy gating and execution.
type BeforeToolCallContext struct {
	CallID       string
	Name         string
	Input        map[string]any
	Risk         Risk
	Capabilities []ToolCapability
	Cwd          string
	Roots        []types.WorkspaceRoot
}

// BeforeToolCallResult blocks a call or rewrites its input (re-validated against schema).
type BeforeToolCallResult struct {
	Block  bool
	Reason string
	Input  map[string]any
}

// AfterToolCallContext exposes tool output prior to event emission and history commit.
type AfterToolCallContext struct {
	CallID       string
	Name         string
	Input        map[string]any
	Risk         Risk
	Capabilities []ToolCapability
	Output       types.ToolOutput
	IsError      bool
	Cwd          string
	Roots        []types.WorkspaceRoot
}

// AfterToolCallResult rewrites tool output, sets error/stopTurn flags, or emits a notice.
type AfterToolCallResult struct {
	Output   *types.ToolOutput
	IsError  *bool
	StopTurn bool
	Notice   *string
}

// BeforeTurnContext describes an interactive turn about to enter model/tool execution.
type BeforeTurnContext struct {
	SessionID     string
	UserNodeID    string
	Text          string
	Cwd           string
	Roots         []types.WorkspaceRoot
	WorkspaceMode types.WorkspaceMode
}

// BeforeTurnResult optionally blocks a turn, emits a notice, or injects extra mid-turn context.
type BeforeTurnResult struct {
	Block       bool
	Reason      string
	Notice      string
	ExtraInsert string
}

// AfterTurnContext summarizes a completed turn after its final step finishes.
type AfterTurnContext struct {
	SessionID          string
	UserNodeID         string
	HeadNodeID         string
	Status             string // "completed" | "aborted" | "error"
	HadSideEffectTools bool
	Cwd                string
	Roots              []types.WorkspaceRoot
	WorkspaceMode      types.WorkspaceMode
}

// BeforeCompactContext exposes parameters before history compaction runs.
type BeforeCompactContext struct {
	SessionID    string
	MessageCount int
	Instructions string
	Cwd          string
	Roots        []types.WorkspaceRoot
}

// BeforeCompactResult optionally vetoes manual or automatic compaction.
type BeforeCompactResult struct {
	Block  bool
	Reason string
}

// BeforeForkContext identifies a fork source right before cloning its history prefix.
type BeforeForkContext struct {
	SourceSessionID string
	TargetNodeID    *string
	Cwd             string
	Roots           []types.WorkspaceRoot
	WorkspaceMode   types.WorkspaceMode
}

// BeforeForkResult optionally blocks creating a fork.
type BeforeForkResult struct {
	Block  bool
	Reason string
}

// AfterForkContext notifies plugins once a forked session is live and persisted.
type AfterForkContext struct {
	SourceSessionID string
	ForkedSessionID string
	TargetNodeID    *string
}

// BeforeRollbackContext describes a pending rollback right before modifying history or files.
type BeforeRollbackContext struct {
	SessionID     string
	TargetNodeID  *string
	Mode          types.RollbackMode
	Scope         types.RollbackScope
	Cwd           string
	Roots         []types.WorkspaceRoot
	WorkspaceMode types.WorkspaceMode
}

// BeforeRollbackResult optionally blocks rolling back.
type BeforeRollbackResult struct {
	Block  bool
	Reason string
}

// AfterRollbackContext reports the settled state after a rollback completes.
type AfterRollbackContext struct {
	SessionID     string
	HeadNodeID    *string
	Mode          types.RollbackMode
	Scope         types.RollbackScope
	RestoredFiles int
}

// SessionHooks holds optional lifecycle hooks around turns, model calls, tools, compact, fork, and rollback.
type SessionHooks struct {
	BeforeTurn      func(ctx context.Context, hctx BeforeTurnContext) (*BeforeTurnResult, error)
	AfterTurn       func(ctx context.Context, hctx AfterTurnContext) error
	BeforeModelCall func(ctx context.Context, hctx BeforeModelCallContext) (*BeforeModelCallResult, error)
	BeforeToolCall  func(ctx context.Context, hctx BeforeToolCallContext) (*BeforeToolCallResult, error)
	AfterToolCall   func(ctx context.Context, hctx AfterToolCallContext) (*AfterToolCallResult, error)
	BeforeCompact   func(ctx context.Context, hctx BeforeCompactContext) (*BeforeCompactResult, error)
	BeforeFork      func(ctx context.Context, hctx BeforeForkContext) (*BeforeForkResult, error)
	AfterFork       func(ctx context.Context, hctx AfterForkContext) error
	BeforeRollback  func(ctx context.Context, hctx BeforeRollbackContext) (*BeforeRollbackResult, error)
	AfterRollback   func(ctx context.Context, hctx AfterRollbackContext) error
}
