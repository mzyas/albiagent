package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestParseOrchestrationCommands(t *testing.T) {
	for _, tc := range []struct {
		input   string
		want    string
		rawArgs string
		args    []string
	}{
		{input: "/insert check edge cases", want: "insert", rawArgs: "check edge cases", args: []string{"check", "edge", "cases"}},
		{input: "/checkpoints", want: "checkpoints", rawArgs: ""},
		{input: "/fork cp_123", want: "fork", rawArgs: "cp_123", args: []string{"cp_123"}},
		{input: "/branch root", want: "branch", rawArgs: "root", args: []string{"root"}},
		{input: "/rollback cp_42 --files --before", want: "rollback", rawArgs: "cp_42 --files --before", args: []string{"cp_42", "--files", "--before"}},
	} {
		cmd := ParseCommand(tc.input)
		if cmd == nil {
			t.Fatalf("ParseCommand(%q) returned nil", tc.input)
		}
		if cmd.Name != tc.want || cmd.RawArgs != tc.rawArgs || !slices.Equal(cmd.Args, tc.args) {
			t.Fatalf("ParseCommand(%q) = %+v, want name=%q raw=%q args=%v", tc.input, cmd, tc.want, tc.rawArgs, tc.args)
		}
	}

	rb := ResolveRollbackArgs([]string{"--files", "cp_9", "--before"})
	if rb.Error != "" || rb.Scope != types.RollbackWorkspace || rb.Mode != types.RollbackBefore || rb.TargetID == nil || *rb.TargetID != "cp_9" {
		t.Fatalf("unexpected ResolveRollbackArgs result: %+v", rb)
	}
	rbRoot := ResolveRollbackArgs([]string{"root", "--conversation"})
	if rbRoot.Error != "" || !rbRoot.ToRoot || rbRoot.Scope != types.RollbackConversation || rbRoot.TargetID != nil {
		t.Fatalf("unexpected root ResolveRollbackArgs result: %+v", rbRoot)
	}
	rbBad := ResolveRollbackArgs([]string{"cp1", "cp2"})
	if rbBad.Error == "" {
		t.Fatalf("expected usage error for multiple positional targets")
	}
}

func TestTuiInsertQueueAndCommittedFormat(t *testing.T) {
	s := NewChatState()
	ApplySnapshot(s, core.Snapshot{
		Provider: "p",
		Model:    "m",
		Status:   "running",
		Queues: &core.QueuesSnapshot{
			Insert: []types.QueuedInput{{ID: "q_ins", Kind: types.QueueInsert, Text: "extra constraint"}},
		},
	})
	if len(s.Queues.Insert) != 1 || s.Queues.Insert[0].Text != "extra constraint" {
		t.Fatalf("expected Snapshot to restore Insert queue, got %+v", s.Queues)
	}

	strip := strings.Join(FormatQueuesStrip(s.Queues, 80, CreateStyle(false)), "\n")
	if !strings.Contains(strip, "insert:") || !strings.Contains(strip, "extra constraint") {
		t.Fatalf("expected FormatQueuesStrip to render insert queue, got %q", strip)
	}

	ApplyEvent(s, core.KernelEvent{
		Type:     core.EventQueueChanged,
		Steer:    []types.QueuedInput{{ID: "q_st", Kind: types.QueueSteer, Text: "steer"}},
		Insert:   []types.QueuedInput{{ID: "q_in2", Kind: types.QueueInsert, Text: "mid turn"}},
		FollowUp: []types.QueuedInput{},
	})
	if len(s.Queues.Insert) != 1 || s.Queues.Insert[0].Text != "mid turn" {
		t.Fatalf("expected EventQueueChanged to update Insert queue, got %+v", s.Queues)
	}

	ApplyEvent(s, core.KernelEvent{
		Type:   core.EventUser,
		NodeID: "n_ins",
		Kind:   "insert",
		Source: "user",
		Text:   "inserted mid-turn",
	})
	if len(s.Items) != 1 || s.Items[0].MsgKind != "insert" {
		t.Fatalf("expected ItemUser with MsgKind=insert, got %+v", s.Items)
	}
	rendered := strings.Join(FormatCommittedItem(s.Items[0], 80, CreateStyle(false)), "\n")
	if !strings.Contains(rendered, "[inserted]") || !strings.Contains(rendered, "inserted mid-turn") {
		t.Fatalf("expected inserted label in committed item output, got %q", rendered)
	}
}
