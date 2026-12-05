package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func liveAnswer(text string) []*ChatItem {
	return []*ChatItem{{Kind: ItemAssistant, Live: true, Text: text}}
}

// Re-rendering the whole answer on every frame made a long one stall the terminal.
func TestFormatLiveItemsRendersTheFinishedLinesOnce(t *testing.T) {
	style := CreateStyle(true)
	items := liveAnswer(strings.Repeat("- item\n", 2000))
	FormatLiveItems(items, 80, style)

	items[0].Text += "- last"
	var lines []string
	// Rendering all 2000 lines again takes tens of thousands of allocations.
	if allocs := testing.AllocsPerRun(5, func() { lines = FormatLiveItems(items, 80, style) }); allocs > 200 {
		t.Fatalf("a frame with one unfinished line made %.0f allocations", allocs)
	}
	want := []string{style.Blue("•") + " item", style.Blue("•") + " last"}
	if got := lines[len(lines)-2:]; !slices.Equal(got, want) {
		t.Fatalf("last lines = %q, want %q", got, want)
	}
}

func TestStreamingAnswerLooksLikeOneRenderedInOneGo(t *testing.T) {
	style := CreateStyle(true)
	document := []rune("# Title\r\n\r\n- **bold** and `code`\n```js\nconst a = 1;\n\n```\n> quoted *text*\n---\n1. one\rtwo\n" +
		"wide 汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字汉字\n\x1b]0;a title\nover two lines\x07after\n" +
		"````\n```\nstill fenced\n````\n\n")
	check := func(items []*ChatItem, width int, when string) {
		t.Helper()
		got := FormatLiveItems(items, width, style)
		want := FormatLiveItems(liveAnswer(items[0].Text), width, style)
		if !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", when, got, want)
		}
	}
	for _, c := range []struct{ step, width int }{{1, 40}, {3, 24}, {11, 40}} {
		items := liveAnswer("")
		for end := c.step; end < len(document)+c.step; end += c.step {
			items[0].Text = string(document[:min(end, len(document))])
			check(items, c.width, fmt.Sprintf("after %d characters, %d at a time", end, c.step))
		}
		// The terminal is resized, the colors are turned off, and later the item is given other text.
		check(items, 17, "after a resize")
		if got, want := FormatLiveItems(items, 17, CreateStyle(false)), FormatLiveItems(liveAnswer(items[0].Text), 17, CreateStyle(false)); !slices.Equal(got, want) {
			t.Fatalf("after a change of style:\n got %q\nwant %q", got, want)
		}
		items[0].Text = "something else\nentirely\n"
		check(items, 17, "after the text was replaced")
	}
}

// The renderer measured every live line before dropping those above the screen.
func TestRenderMeasuresOnlyTheRowsItShows(t *testing.T) {
	term := NewMemoryTerminalIO(MemoryTerminalOptions{Columns: 80, Rows: 24})
	renderer := NewScreenRenderer(term)
	live := make([]string, 5000)
	for i := range live {
		live[i] = fmt.Sprintf("line %d", i)
	}
	frame := RenderFrame{LiveLines: live, Cursor: &CursorPos{Row: len(live) - 1}}
	renderer.Render(frame)
	if allocs := testing.AllocsPerRun(5, func() { renderer.Render(frame) }); allocs > 500 {
		t.Fatalf("a frame of %d lines on a 24 row screen made %.0f allocations", len(live), allocs)
	}
	if got, want := renderer.prevLines[0], "… (4978 lines above)"; got != want {
		t.Fatalf("first row = %q, want %q", got, want)
	}
}
