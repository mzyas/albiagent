package snapshot

import (
	"context"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/core"
)

// PluginID identifies Albiagent's built-in orchestration snapshot plugin.
const PluginID = "builtin.snapshot"

// NewPlugin constructs Albiagent's built-in orchestration plugin that tracks workspace snapshots
// across turns and side-effecting tool invocations without touching user .git state.
func NewPlugin(mgr *Manager) core.Plugin {
	return &snapshotPlugin{mgr: mgr}
}

type snapshotPlugin struct {
	mgr *Manager
}

func (p *snapshotPlugin) ID() string { return PluginID }

func (p *snapshotPlugin) Install(_ context.Context, host core.PluginHost) error {
	if p.mgr == nil {
		return nil
	}
	host.AddHooks(core.SessionHooks{
		BeforeTurn: func(ctx context.Context, hctx core.BeforeTurnContext) (*core.BeforeTurnResult, error) {
			if strings.TrimSpace(hctx.Cwd) == "" || strings.TrimSpace(hctx.UserNodeID) == "" {
				return nil, nil
			}
			_, _ = p.mgr.CaptureBeforeTurn(ctx, hctx.Cwd, hctx.UserNodeID)
			return nil, nil
		},
		BeforeToolCall: func(ctx context.Context, hctx core.BeforeToolCallContext) (*core.BeforeToolCallResult, error) {
			if strings.TrimSpace(hctx.Cwd) == "" {
				return nil, nil
			}
			if hctx.Name == "write_file" || hctx.Name == "edit_file" {
				if rel, _ := hctx.Input["path"].(string); rel != "" {
					_ = p.mgr.RecordWriteBefore(ctx, hctx.Cwd, rel)
				}
			}
			return nil, nil
		},
		AfterToolCall: func(ctx context.Context, hctx core.AfterToolCallContext) (*core.AfterToolCallResult, error) {
			if strings.TrimSpace(hctx.Cwd) == "" {
				return nil, nil
			}
			switch hctx.Name {
			case "write_file", "edit_file":
				if rel, _ := hctx.Input["path"].(string); rel != "" {
					_ = p.mgr.RecordWriteAfter(ctx, hctx.Cwd, rel)
				}
			case "run_command":
				cmd, _ := hctx.Input["command"].(string)
				_ = p.mgr.MarkExecUntracked(ctx, hctx.Cwd, cmd)
			}
			return nil, nil
		},
		AfterTurn: func(ctx context.Context, hctx core.AfterTurnContext) error {
			if !hctx.HadSideEffectTools || strings.TrimSpace(hctx.Cwd) == "" || strings.TrimSpace(hctx.HeadNodeID) == "" {
				return nil
			}
			_, _ = p.mgr.CaptureAfterTurn(ctx, hctx.Cwd, hctx.HeadNodeID)
			return nil
		},
	})
	return nil
}

func (p *snapshotPlugin) Uninstall(context.Context) error {
	return nil
}
