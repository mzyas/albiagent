package tui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	maxLiveToolRunes     = 30_000
	maxTaskProgressRunes = 500
)

// ApprovalRequest represents one tool call that waits for approval.
type ApprovalRequest struct {
	ID       string
	Name     string
	Input    json.RawMessage
	Risk     core.Risk
	Reason   string
	ScopeKey string

	body *RequestBody // laid out on first use
	// diff is what a write or an edit would change, once that has been worked out (see TuiApp.loadProposal).
	diff   *fileDiff
	status server.ChangeStatus // of the file, with diff
}

// ToolLiveState holds streaming progress for an in-flight tool execution.
type ToolLiveState struct {
	Text     string
	Status   string
	Progress *float64
}

// ToolResultState stores the terminal result of an executed tool call.
type ToolResultState struct {
	Content string
	IsError bool
}

// ToolCall represents one tool invocation tracked in chat history/live output.
type ToolCall struct {
	ID     string
	Name   string
	Input  json.RawMessage
	Risk   core.Risk
	Live   *ToolLiveState
	Result *ToolResultState

	startedAt time.Time // zero when the call was not seen to start
	target    *string   // ToolSummary of Input, kept: a write holds a whole file and a running call is drawn on every frame
}

// ChatItemKind discriminates the items of the conversation.
type ChatItemKind string

const (
	ItemUser      ChatItemKind = "user"
	ItemAssistant ChatItemKind = "assistant"
	ItemTools     ChatItemKind = "tools"
	ItemNotice    ChatItemKind = "notice"
	ItemError     ChatItemKind = "error"
)

// ChatItem is one logical block in the TUI conversation view.
type ChatItem struct {
	Kind      ChatItemKind
	MsgKind   string
	NodeID    string // of a user message
	At        time.Time
	Text      string
	Reasoning string
	Live      bool
	Merge     bool
	Calls     []*ToolCall

	// Buffers behind Text and Reasoning while a live assistant item streams (see appendStreamed).
	textBuf, reasoningBuf *strings.Builder
	// The rendered part of Text while it streams (see itemBlock).
	stream *streamingMarkdown
	// The rows of an item that will not change any more (see itemRows).
	settled *settledRows
}

// appendStreamed appends a streamed delta to *dst in amortized constant time. `*dst += delta`
// would copy the whole draft on every delta, which is quadratic in the length of the answer.
// *dst is re-pointed at buf's bytes after each write (String never copies, and a Builder never
// changes bytes it has handed out). If *dst no longer holds those bytes, because something set it
// directly, buf restarts from its current value. When it does hold them the comparison is cheap:
// equal pointers and lengths short-circuit.
func appendStreamed(buf **strings.Builder, dst *string, delta string) {
	if *buf == nil || (*buf).String() != *dst {
		b := &strings.Builder{}
		b.WriteString(*dst)
		*buf = b
	}
	(*buf).WriteString(delta)
	*dst = (*buf).String()
}

// UsageTotals accumulates token usage for the active session view.
type UsageTotals struct {
	Input     int
	Output    int
	CacheRead int
}

// TuiChatState holds the reduced UI view derived from Snapshot and KernelEvents.
type TuiChatState struct {
	Status        string // "idle" | "running"
	Provider      string
	Model         string
	Providers     []string
	Roots         []types.WorkspaceRoot
	WorkspaceMode types.WorkspaceMode
	Instructions  []types.InstructionInfo
	Skills        []types.SkillInfo
	CanRetry      bool
	Items         []*ChatItem
	Pending       []ApprovalRequest
	Queues        core.QueuesSnapshot
	Tasks         []types.BackgroundTaskState
	Usage         UsageTotals
	Context       int
	Requests      []SentRequest // the latest ones, oldest first
	Totals        *core.RequestTotals
}

// SentRequest is one request the session sent the model, for the Activity tab.
type SentRequest struct {
	ID         string
	Purpose    core.RequestPurpose
	Step       int
	At         int64 // Unix milliseconds
	DurationMs int64
	Outcome    core.RequestOutcome // "" while it is in flight
	Usage      types.Usage
}

const maxListedRequests = 200

func applyRequestEvent(s *TuiChatState, ev core.KernelEvent) {
	switch ev.Type {
	case core.EventRequestStart:
		s.Requests = append(s.Requests, SentRequest{ID: ev.ID, Purpose: ev.Purpose, Step: ev.Step, At: ev.At})
		if extra := len(s.Requests) - maxListedRequests; extra > 0 {
			s.Requests = slices.Delete(s.Requests, 0, extra)
		}
	case core.EventRequestEnd:
		if ev.Totals != nil {
			s.Totals = ev.Totals
		}
		if i := slices.IndexFunc(s.Requests, func(r SentRequest) bool { return r.ID == ev.ID }); i >= 0 {
			s.Requests[i].DurationMs, s.Requests[i].Outcome, s.Requests[i].Usage = ev.DurationMs, ev.Outcome, ev.Usage
		}
	}
}

// NewChatState creates an initialized idle TuiChatState.
func NewChatState() *TuiChatState {
	return &TuiChatState{
		Status: "idle",
	}
}

func lastChatItem(s *TuiChatState) *ChatItem {
	if len(s.Items) == 0 {
		return nil
	}
	return s.Items[len(s.Items)-1]
}

func liveAssistant(s *TuiChatState) *ChatItem {
	last := lastChatItem(s)
	if last != nil && last.Kind == ItemAssistant && last.Live {
		return last
	}
	item := &ChatItem{Kind: ItemAssistant, Live: true}
	s.Items = append(s.Items, item)
	return item
}

func closeLive(s *TuiChatState) {
	last := lastChatItem(s)
	if last == nil || last.Kind != ItemAssistant || !last.Live {
		return
	}
	if last.Text == "" && last.Reasoning == "" {
		s.Items = s.Items[:len(s.Items)-1]
	} else {
		last.Live = false
		last.textBuf, last.reasoningBuf, last.stream = nil, nil, nil
	}
}

func findToolCall(s *TuiChatState, id string) *ToolCall {
	for _, it := range slices.Backward(s.Items) {
		if it.Kind != ItemTools {
			continue
		}
		for _, c := range it.Calls {
			if c.ID == id {
				return c
			}
		}
	}
	return nil
}

func addPending(s *TuiChatState, req ApprovalRequest) {
	for _, existing := range s.Pending {
		if existing.ID == req.ID {
			return
		}
	}
	s.Pending = append(s.Pending, req)
}

func upsertTask(s *TuiChatState, task types.BackgroundTaskState) {
	for i := range s.Tasks {
		if s.Tasks[i].ID == task.ID {
			s.Tasks[i] = task
			return
		}
	}
	s.Tasks = append(s.Tasks, task)
}

func capTrailingRunes(text string, limit int, prefix string) string {
	tail, cut := core.LastRunes(text, limit)
	if !cut {
		return text
	}
	return prefix + tail
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp
}

// ApplySnapshot replaces TuiChatState from an atomic Session Snapshot.
func ApplySnapshot(s *TuiChatState, snap core.Snapshot) {
	s.Items = nil
	s.Pending = nil
	s.Queues = core.QueuesSnapshot{}
	s.Tasks = nil
	s.Usage = UsageTotals{}
	s.Context = 0
	s.Requests, s.Totals = nil, nil

	for _, logged := range snap.Log {
		ApplyEvent(s, logged.KernelEvent)
	}
	for _, logged := range snap.Requests {
		applyRequestEvent(s, logged.KernelEvent)
	}
	if snap.Live != nil {
		a := liveAssistant(s)
		a.Reasoning = snap.Live.Reasoning
		a.Text = snap.Live.Text
	}
	for _, lt := range snap.LiveTools {
		call := findToolCall(s, lt.ID)
		if call != nil && call.Result == nil {
			var prog *float64
			if lt.Progress != nil {
				v := *lt.Progress
				prog = &v
			}
			call.Live = &ToolLiveState{
				Text:     lt.Text,
				Status:   lt.Status,
				Progress: prog,
			}
		}
	}
	if snap.Queues != nil {
		s.Queues.Steer = append([]types.QueuedInput(nil), snap.Queues.Steer...)
		s.Queues.Insert = append([]types.QueuedInput(nil), snap.Queues.Insert...)
		s.Queues.FollowUp = append([]types.QueuedInput(nil), snap.Queues.FollowUp...)
	}
	if len(snap.Tasks) > 0 {
		s.Tasks = append([]types.BackgroundTaskState(nil), snap.Tasks...)
	}
	for _, p := range snap.Pending {
		addPending(s, ApprovalRequest{
			ID:       p.ID,
			Name:     p.Name,
			Input:    cloneRaw(p.Input),
			Risk:     p.Risk,
			Reason:   p.Reason,
			ScopeKey: p.ScopeKey,
		})
	}
	s.Status = snap.Status
	if s.Status == "" {
		s.Status = "idle"
	}
	s.Provider = snap.Provider
	s.Model = snap.Model
	s.Providers = append([]string(nil), snap.Providers...)
	s.Roots = slices.Clone(snap.Roots)
	s.WorkspaceMode = snap.WorkspaceMode
	if s.WorkspaceMode == "" {
		if len(s.Roots) == 0 {
			s.WorkspaceMode = types.WorkspaceModeNone
		} else {
			s.WorkspaceMode = types.WorkspaceModeCoding
		}
	}
	s.Instructions = append([]types.InstructionInfo(nil), snap.Instructions...)
	s.Skills = append([]types.SkillInfo(nil), snap.Skills...)
	s.CanRetry = snap.CanRetry
}

// ApplyEvent updates TuiChatState for one emitted KernelEvent.
func ApplyEvent(s *TuiChatState, ev core.KernelEvent) {
	if core.IsRequestEvent(ev.Type) {
		// Bookkeeping about model requests. request_end comes before the step's assistant_end, so it must not
		// settle the answer that is streaming: assistant_end would then print it a second time.
		applyRequestEvent(s, ev)
		return
	}
	switch ev.Type {
	case core.EventTextDelta:
		item := liveAssistant(s)
		appendStreamed(&item.textBuf, &item.Text, ev.Text)
		return
	case core.EventReasoningDelta:
		item := liveAssistant(s)
		appendStreamed(&item.reasoningBuf, &item.Reasoning, ev.Text)
		return
	case core.EventToolUpdate:
		call := findToolCall(s, ev.ID)
		if call == nil || call.Result != nil {
			return
		}
		if call.Live == nil {
			call.Live = &ToolLiveState{}
		}
		if ev.Text != "" {
			call.Live.Text = capTrailingRunes(call.Live.Text+ev.Text, maxLiveToolRunes, "")
		}
		if ev.Status != nil {
			call.Live.Status = *ev.Status
		}
		if ev.Progress != nil {
			v := *ev.Progress
			call.Live.Progress = &v
		}
		return
	case core.EventQueueChanged:
		s.Queues = core.QueuesSnapshot{
			Steer:    append([]types.QueuedInput(nil), ev.Steer...),
			Insert:   append([]types.QueuedInput(nil), ev.Insert...),
			FollowUp: append([]types.QueuedInput(nil), ev.FollowUp...),
		}
		return
	case core.EventTaskStart:
		if ev.Task != nil {
			upsertTask(s, *ev.Task)
		}
		return
	case core.EventTaskUpdate:
		for i := range s.Tasks {
			if s.Tasks[i].ID == ev.ID && s.Tasks[i].Status == types.TaskStatusRunning {
				if ev.TaskProgressStr != nil {
					s.Tasks[i].Progress = *ev.TaskProgressStr
				} else if ev.Text != "" {
					s.Tasks[i].Progress = capTrailingRunes(s.Tasks[i].Progress+ev.Text, maxTaskProgressRunes, "…")
				}
				return
			}
		}
		return
	case core.EventTaskEnd:
		if ev.Task != nil {
			upsertTask(s, *ev.Task)
		}
		return
	case core.EventHistoryReset:
		if ev.Snapshot != nil {
			ApplySnapshot(s, *ev.Snapshot)
		}
		// The messages a compaction keeps still carry the usage of the replies that were sent with the whole
		// conversation before it. The size of the next request is not that, so the meter waits for the next reply.
		if ev.ResetReason == "compacted" {
			s.Context = 0
		}
		return
	case core.EventAssistantEnd:
		last := lastChatItem(s)
		if last != nil && last.Kind == ItemAssistant && last.Live {
			closeLive(s)
		} else if ev.Text != "" {
			s.Items = append(s.Items, &ChatItem{
				Kind: ItemAssistant,
				Text: ev.Text,
			})
		}
		cacheRead := 0
		if ev.Usage.CacheReadTokens != nil {
			cacheRead = *ev.Usage.CacheReadTokens
		}
		s.Usage.Input += ev.Usage.InputTokens
		s.Usage.Output += ev.Usage.OutputTokens
		s.Usage.CacheRead += cacheRead
		s.Context = ev.Usage.InputTokens + cacheRead
		return
	}

	closeLive(s)
	switch ev.Type {
	case core.EventUser:
		s.Items = append(s.Items, &ChatItem{Kind: ItemUser, MsgKind: ev.Kind, NodeID: ev.NodeID, Text: ev.Text})
	case core.EventToolCall:
		call := &ToolCall{
			ID:    ev.ID,
			Name:  ev.Name,
			Input: cloneRaw(ev.Input),
			Risk:  ev.Risk,
		}
		merge := ev.Risk == core.RiskRead
		last := lastChatItem(s)
		if merge && last != nil && last.Kind == ItemTools && last.Merge {
			last.Calls = append(last.Calls, call)
		} else {
			s.Items = append(s.Items, &ChatItem{
				Kind:  ItemTools,
				Merge: merge,
				Calls: []*ToolCall{call},
			})
		}
	case core.EventToolResult:
		if call := findToolCall(s, ev.ID); call != nil {
			call.Live = nil
			call.Result = &ToolResultState{Content: ev.Content, IsError: ev.IsError}
		}
	case core.EventApprovalRequest:
		addPending(s, ApprovalRequest{
			ID:       ev.ID,
			Name:     ev.Name,
			Input:    cloneRaw(ev.Input),
			Risk:     ev.Risk,
			Reason:   ev.Reason,
			ScopeKey: ev.ScopeKey,
		})
	case core.EventApprovalResolved:
		for i, p := range s.Pending {
			if p.ID == ev.ID {
				s.Pending = slices.Delete(s.Pending, i, i+1)
				break
			}
		}
	case core.EventProviderChanged:
		s.Provider = ev.Provider
		s.Model = ev.Model
		s.Items = append(s.Items, &ChatItem{
			Kind: ItemNotice,
			Text: fmt.Sprintf("Switched to %s", FormatProviderModel(ev.Provider, ev.Model)),
		})
	case core.EventWorkspaceChanged:
		prevMode, prevRoots := s.WorkspaceMode, s.Roots
		s.Roots = slices.Clone(ev.Roots)
		s.WorkspaceMode = ev.WorkspaceMode
		s.Instructions = append([]types.InstructionInfo(nil), ev.Instructions...)
		s.Skills = append([]types.SkillInfo(nil), ev.Skills...)
		noticeText := fmt.Sprintf("Attached workspace: %s (%s)", types.ListRoots(ev.Roots), ev.WorkspaceMode)
		if types.AddsRoots(prevRoots, ev.Roots) {
			added := strings.Join(types.RootPaths(ev.Roots[len(prevRoots):]), ", ")
			noticeText = fmt.Sprintf("Added to the workspace: %s (%s). Paths now start with %s.", added, ev.WorkspaceMode, types.RootNames(ev.Roots))
		} else if prevMode == types.WorkspaceModeGeneral && ev.WorkspaceMode == types.WorkspaceModeCoding {
			noticeText = "Upgraded workspace to coding mode: " + types.ListRoots(ev.Roots)
		}
		s.Items = append(s.Items, &ChatItem{
			Kind: ItemNotice,
			Text: noticeText,
		})
	case core.EventStatus:
		s.Status = ev.State
		s.CanRetry = ev.State == "idle" && ev.CanRetry != nil && *ev.CanRetry
	case core.EventNotice:
		s.Items = append(s.Items, &ChatItem{Kind: ItemNotice, Text: ev.Text})
	case core.EventError:
		s.Items = append(s.Items, &ChatItem{Kind: ItemError, Text: ev.Message})
	}
}

// AddLocalMessage adds one of the TUI's own messages: command output, a rejected command, a notice
// from the host. Unlike the kernel's notice and error events, which ApplyEvent takes as the end of
// the answer, these can arrive while it is still streaming, so they go above it and leave it open.
func AddLocalMessage(s *TuiChatState, kind ChatItemKind, text string) {
	at := len(s.Items)
	if last := lastChatItem(s); last != nil && last.Kind == ItemAssistant && last.Live {
		at--
	}
	s.Items = slices.Insert(s.Items, at, &ChatItem{Kind: kind, Text: text})
}
