package tui

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

var screenToken = regexp.MustCompile(`\x1b\[[?>=<]?([0-9;]*)([a-zA-Z~])|[^\x1b]+`)

// screenOf returns what the terminal shows after everything written to it: it replays the sequences the renderer uses
// and ignores the rest.
func screenOf(output string) string {
	var lines [][]string
	row, col := 0, 0
	for _, m := range screenToken.FindAllStringSubmatch(output, -1) {
		token, params, command := m[0], m[1], m[2]
		switch command {
		case "H":
			r, c, _ := strings.Cut(params, ";")
			row, _ = strconv.Atoi(r)
			col, _ = strconv.Atoi(c)
			row, col = max(0, row-1), max(0, col-1)
		case "G":
			col, _ = strconv.Atoi(params)
			col--
		case "J":
			lines = nil
		case "":
			for _, g := range SegmentGraphemes(token) {
				for len(lines) <= row {
					lines = append(lines, nil)
				}
				for len(lines[row]) <= col+1 {
					lines[row] = append(lines[row], " ")
				}
				lines[row][col] = g
				if GraphemeWidth(g) == 2 {
					lines[row][col+1] = ""
				}
				col += GraphemeWidth(g)
			}
		}
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = strings.TrimRight(strings.Join(line, ""), " ")
	}
	return strings.Join(out, "\n")
}

func TestOwnMessagesLeaveAStreamingAnswerWhole(t *testing.T) {
	gate := make(chan struct{})
	pausing := &funcProvider{
		id:           "scripted",
		defaultModel: "m1",
		run: func(ctx context.Context, _ types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
			onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "The answer "})
			<-gate
			onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: "is forty-two."})
			<-gate
			return types.TurnResult{
				Message:    types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: "The answer is forty-two."}}},
				StopReason: types.StopReasonEndTurn,
				Usage:      types.Usage{InputTokens: 1, OutputTokens: 1},
			}, nil
		},
	}
	h := setupTuiHarness(t, nil, map[string]types.Provider{"scripted": pausing})
	defer close(gate) // frees the provider if the test fails early

	ready := make(chan TuiController, 1)
	done := make(chan error, 1)
	go func() {
		done <- RunTui(context.Background(), TuiOptions{
			Manager:          h.manager,
			Secrets:          h.secrets,
			InitialSessionID: h.managed.ID,
			Terminal:         h.terminal,
			OnReady:          func(c TuiController) { ready <- c },
		})
	}()
	controller := <-ready
	screen := func() string { return screenOf(h.terminal.Output()) }
	shows := func(text string) func() bool {
		return func() bool { return strings.Contains(screen(), text) }
	}

	h.terminal.EmitData("go\r")
	waitUntil(t, "first part of the answer", shows("The answer"))
	h.terminal.EmitData("/context\r")
	waitUntil(t, "/context output", shows("Instructions:"))
	gate <- struct{}{}
	waitUntil(t, "second part of the answer", shows("is forty-two."))

	// A host notice (a failed save, say) and a rejected command, with nothing more to stream after them.
	controller.PushNotice("disk is full")
	h.terminal.EmitData("/model nowhere m1\r")
	waitUntil(t, "/model error", shows("Unknown provider"))
	gate <- struct{}{}
	waitUntil(t, "turn finished", func() bool { return !strings.Contains(screen(), "Stop") })

	shown := screen()
	if n := strings.Count(shown, "is forty-two."); n != 1 {
		t.Fatalf("the answer is printed %d times, want once:\n%s", n, shown)
	}
	if !strings.Contains(shown, "The answer is forty-two.") {
		t.Fatalf("the answer is not in one piece:\n%s", shown)
	}
	for _, message := range []string{"Instructions:", "disk is full", "Unknown provider"} {
		if strings.Index(shown, message) > strings.Index(shown, "The answer") {
			t.Fatalf("%q should be above the answer:\n%s", message, shown)
		}
	}

	h.terminal.EmitData("/exit\r")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
