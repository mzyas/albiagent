package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func liveLines(items []*ChatItem, width int, style Style) []string {
	return itemBlock(items[0], width, frameInfo{style: style}).lines
}

func liveAnswer(text string) []*ChatItem {
	return []*ChatItem{{Kind: ItemAssistant, Live: true, Text: text}}
}

// Re-rendering the whole answer on every frame made a long one stall the terminal.
func TestLiveAnswerRendersTheFinishedLinesOnce(t *testing.T) {
	style := CreateStyle(true)
	items := liveAnswer(strings.Repeat("- item\n", 2000))
	liveLines(items, 80, style)

	items[0].Text += "- last"
	var lines []string
	// Rendering all 2000 lines again takes tens of thousands of allocations.
	if allocs := testing.AllocsPerRun(5, func() { lines = liveLines(items, 80, style) }); allocs > 200 {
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
		got := liveLines(items, width, style)
		want := liveLines(liveAnswer(items[0].Text), width, style)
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
		if got, want := liveLines(items, 17, CreateStyle(false)), liveLines(liveAnswer(items[0].Text), 17, CreateStyle(false)); !slices.Equal(got, want) {
			t.Fatalf("after a change of style:\n got %q\nwant %q", got, want)
		}
		items[0].Text = "something else\nentirely\n"
		check(items, 17, "after the text was replaced")
	}
}

// Only what is in sight may cost anything on each frame, however long the conversation is.
func TestDrawingALongConversationCostsWhatIsInSight(t *testing.T) {
	app := &TuiApp{state: NewChatState(), style: CreateStyle(true), follow: true}
	app.state.Items = liveAnswer(strings.Repeat("- item\n", 5000) + "the end")
	c := newCanvas(80, 24, app.style)
	draw := func() { app.drawConversation(c, rect{0, 0, 80, 24}) }
	draw()
	if allocs := testing.AllocsPerRun(5, draw); allocs > 1500 {
		t.Fatalf("a frame of a 5000 line answer on 24 rows made %.0f allocations", allocs)
	}
	if last := StripSGR(c.lines()[23]); !strings.HasPrefix(last, "the end") {
		t.Fatalf("last row = %q", last)
	}
}
