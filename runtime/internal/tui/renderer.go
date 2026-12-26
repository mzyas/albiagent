package tui

import (
	"strconv"
	"strings"
)

// CursorPos is a zero-based row and column.
type CursorPos struct {
	Row int
	Col int
}

// RenderFrame is what the whole screen should show: one line for each of its rows.
type RenderFrame struct {
	Lines   []string
	Columns int        // width the lines were laid out for; 0 falls back to terminal.Columns()
	Cursor  *CursorPos // nil hides it
}

// ScreenRenderer keeps the terminal's screen equal to the latest frame, writing only the rows that changed.
type ScreenRenderer struct {
	terminal TerminalIO
	prev     []string
	prevCols int
	cursor   *CursorPos
}

// NewScreenRenderer binds a ScreenRenderer to terminal.
func NewScreenRenderer(terminal TerminalIO) *ScreenRenderer {
	return &ScreenRenderer{terminal: terminal}
}

// Render writes what takes the screen from the last frame to this one, as one synchronized update.
func (r *ScreenRenderer) Render(frame RenderFrame) {
	var out strings.Builder
	out.WriteString(BSU + HIDE_CURSOR)
	cols := frame.Columns
	if cols <= 0 {
		cols = r.terminal.Columns()
	}
	if cols != r.prevCols || len(frame.Lines) != len(r.prev) {
		out.WriteString(RESET + "\x1b[2J")
		r.prev, r.prevCols = nil, cols
	}
	for i, line := range frame.Lines {
		if i < len(r.prev) && r.prev[i] == line {
			continue
		}
		out.WriteString("\x1b[" + strconv.Itoa(i+1) + ";1H" + line)
	}
	same := (r.cursor == nil) == (frame.Cursor == nil) && (r.cursor == nil || *r.cursor == *frame.Cursor)
	if same && out.Len() == len(BSU+HIDE_CURSOR) {
		return // so a tick that changes nothing does not make the cursor blink
	}
	if c := frame.Cursor; c != nil {
		out.WriteString("\x1b[" + strconv.Itoa(c.Row+1) + ";" + strconv.Itoa(c.Col+1) + "H" + SHOW_CURSOR)
	}
	out.WriteString(ESU)
	r.terminal.Write(out.String())
	r.prev, r.cursor = frame.Lines, frame.Cursor
}
