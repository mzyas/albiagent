package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// keepRecent 0 summarizes the whole conversation.
func TestCompactKeepingNoRecentMessages(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ss := store.NewSessionStore(filepath.Join(root, "sessions"))
	mgr := NewSessionManager(ManagerOptions{
		Registry:       makeServerScriptedRegistry(provider.NewScriptedProvider([]provider.ScriptStep{{Text: "reply"}, {Text: "summary"}}, "mock")),
		Store:          ss,
		Provider:       "mock",
		DefaultFolders: []string{root},
	})
	defer func() { _ = mgr.Dispose(ctx) }()
	managed, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := managed.Session.Send(ctx, "hi"); err != nil {
		t.Fatal(err)
	}

	keep := 0
	res, err := managed.Session.Compact(ctx, core.CompactOptions{KeepRecent: &keep})
	if err != nil || !res.Compacted || res.KeptCount != 0 || res.DroppedCount != 2 {
		t.Fatalf("expected both messages to be summarized, got %+v err=%v", res, err)
	}
	if h := managed.Session.History(); len(h) != 1 || h[0].Kind != "compaction" {
		t.Fatalf("expected only the summary to remain, got %+v", h)
	}

	mgr.Flush()
	loaded, err := ss.Load(managed.ID)
	if err != nil || len(loaded.Messages) != 1 || loaded.Messages[0].Kind != "compaction" {
		t.Fatalf("expected the saved session to hold only the summary, got %+v err=%v", loaded.Messages, err)
	}
}

// Compaction copies the messages it keeps to new nodes. The workspace snapshots were taken against the old ones,
// so the checkpoints and the rollback plan must still find them.
func TestCompactionKeepsWorkspaceSnapshotsReachable(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "note.txt"), []byte("initial"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{ID: "w1", Name: "write_file", Input: map[string]any{"path": "note.txt", "contents": "changed"}}}},
		{Text: "Wrote it."},
		{Text: "Nothing more to do."},
		{Text: "summary"},
	}, "mock")
	mgr := NewSessionManager(ManagerOptions{
		Registry:             makeServerScriptedRegistry(sp),
		AutoApprove:          []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec},
		Store:                store.NewSessionStore(filepath.Join(t.TempDir(), "sessions")),
		Provider:             "mock",
		DefaultFolders:       []string{wsDir},
		DefaultWorkspaceMode: types.WorkspaceModeCoding,
		SnapshotsDir:         filepath.Join(t.TempDir(), "snapshots"),
	})
	defer func() { _ = mgr.Dispose(ctx) }()
	managed, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"change the note", "anything else?"} {
		if err := managed.Session.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}

	userCheckpoint := func() (types.CheckpointInfo, int) {
		t.Helper()
		resp, err := mgr.Checkpoints(managed.ID)
		if err != nil {
			t.Fatal(err)
		}
		var users []types.CheckpointInfo
		for _, cp := range resp.Checkpoints {
			if cp.Role == "user" && cp.Preview == "anything else?" {
				users = append(users, cp)
			}
		}
		if len(users) == 0 {
			t.Fatalf("no checkpoint for the second request in %+v", resp.Checkpoints)
		}
		return users[len(users)-1], len(users)
	}
	before, _ := userCheckpoint()
	if !before.HasSnapshot {
		t.Fatalf("the second request has no snapshot before compaction: %+v", before)
	}

	keep := 2
	res, err := managed.Session.Compact(ctx, core.CompactOptions{KeepRecent: &keep})
	if err != nil || !res.Compacted || res.KeptCount != 2 {
		t.Fatalf("unexpected compaction %+v err=%v", res, err)
	}

	after, _ := userCheckpoint()
	if after.ID == before.ID {
		t.Fatal("the kept request kept its node id, so this test does not exercise the copy")
	}
	if !after.HasSnapshot {
		t.Fatalf("the copy of the kept request lost its snapshot: %+v", after)
	}

	plan, err := mgr.resolveRollbackPlan(managed, RollbackSessionOptions{TargetID: &after.ID, Mode: types.RollbackBefore, Scope: types.RollbackBoth})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.hasSnap {
		t.Fatalf("a rollback to the copy finds no snapshot: %+v", plan)
	}
}
