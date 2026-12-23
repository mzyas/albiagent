package snapshot

import (
	"context"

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
			_, _ = p.mgr.CaptureBeforeTurn(ctx, hctx.Roots, hctx.UserNodeID)
			return nil, nil
		},
		BeforeToolCall: func(ctx context.Context, hctx core.BeforeToolCallContext) (*core.BeforeToolCallResult, error) {
			if hctx.Name == "write_file" || hctx.Name == "edit_file" {
				if path, _ := hctx.Input["path"].(string); path != "" {
					_ = p.mgr.RecordWriteBefore(ctx, hctx.Roots, path)
				}
			}
			return nil, nil
		},
		AfterToolCall: func(ctx context.Context, hctx core.AfterToolCallContext) (*core.AfterToolCallResult, error) {
			switch hctx.Name {
			case "write_file", "edit_file":
				if path, _ := hctx.Input["path"].(string); path != "" {
					_ = p.mgr.RecordWriteAfter(ctx, hctx.Roots, path)
				}
			case "run_command":
				cmd, _ := hctx.Input["command"].(string)
				_ = p.mgr.MarkExecUntracked(ctx, hctx.Roots, cmd)
			}
			return nil, nil
		},
		AfterTurn: func(ctx context.Context, hctx core.AfterTurnContext) error {
			if hctx.HadSideEffectTools {
				_, _ = p.mgr.CaptureAfterTurn(ctx, hctx.Roots, hctx.HeadNodeID)
			}
			return nil
		},
	})
	return nil
}

func (p *snapshotPlugin) Uninstall(context.Context) error {
	return nil
}
