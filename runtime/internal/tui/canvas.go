package tui

import (
	"strconv"
	"strings"
)

// rect is a part of the screen, in cells.
type rect struct{ x, y, w, h int }

func (r rect) contains(x, y int) bool {
	return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h
}

// inset takes dx columns off both sides and dy rows off the top and the bottom.
func (r rect) inset(dx, dy int) rect {
	return rect{r.x + dx, r.y + dy, max(0, r.w-2*dx), max(0, r.h-2*dy)}
}

// cell is one column of one row. The second column of a wide character has no text and follows is set.
type cell struct {
	text    string
	style   sgrState
	follows bool
}

// canvas is one frame of the full screen. Panes draw SGR-styled lines into it, side by side and over each other; what
// does not fit where it is put is cut off, so no pane can push another one around.
type canvas struct {
	w, h  int
	cells []cell
	// fg and bg are the SGR parameters of the text and the ground where nothing else was asked for.
	fg, bg string
	// cursor is where the row that is being typed in has it, if one is.
	cursor *CursorPos
}

func newCanvas(w, h int, style Style) *canvas {
	c := &canvas{}
	c.reset(w, h, style)
	return c
}

// reset empties the canvas for the next frame. It keeps the cells: a new set for every frame is over a megabyte.
func (c *canvas) reset(w, h int, style Style) {
	if cap(c.cells) < w*h {
		c.cells = make([]cell, w*h)
	}
	*c = canvas{w: w, h: h, cells: c.cells[:w*h], fg: style.fgParams(colText), bg: style.bg(colCanvas)}
	for i := range c.cells {
		c.cells[i] = cell{text: " "}
	}
}

// set writes one character of the given width, which has to fit in the row.
func (c *canvas) set(x, y int, text string, width int, style sgrState) {
	at := y*c.w + x
	// Half of a wide character that is drawn over does not stay behind.
	if c.cells[at].follows {
		c.cells[at-1].text = " "
	}
	if end := at + width; end < (y+1)*c.w && c.cells[end].follows {
		c.cells[end].text, c.cells[end].follows = " ", false
	}
	c.cells[at] = cell{text: text, style: style}
	if width == 2 {
		c.cells[at+1] = cell{style: style, follows: true}
	}
}

// fill clears r to the ground bg.
func (c *canvas) fill(r rect, bg string) {
	for y := max(0, r.y); y < min(c.h, r.y+r.h); y++ {
		for x := max(0, r.x); x < min(c.w, r.x+r.w); x++ {
			c.set(x, y, " ", 1, sgrState{bg: bg})
		}
	}
}

// put draws an SGR-styled line in at most w columns from x, ending it with "…" if it is longer, and returns the columns
// it took. Text without a ground of its own keeps the one that is there.
func (c *canvas) put(x, y, w int, line string) int {
	w = min(w, c.w-x)
	if y < 0 || y >= c.h || x < 0 || w <= 0 {
		return 0
	}
	line = TruncateWidth(line, w)
	var style sgrState
	col, last := 0, 0
	draw := func(plain string) {
		for _, g := range SegmentGraphemes(plain) {
			width := GraphemeWidth(g)
			if width == 0 || col+width > w {
				continue
			}
			s := style
			if s.bg == "" {
				s.bg = c.cells[y*c.w+x+col].style.bg
			}
			c.set(x+col, y, g, width, s)
			col += width
		}
	}
	for _, at := range sgrRe.FindAllStringSubmatchIndex(line, -1) {
		draw(line[last:at[0]])
		style.applyParams(line[at[2]:at[3]])
		last = at[1]
	}
	draw(line[last:])
	return col
}

// row is one line of a pane: text from the left, a note at the right end, on a ground of its own if it has one.
type row struct {
	text  string
	right string
	bg    string
	pad   int // columns left free on both sides
	caret int // where the cursor is in text, counted from 1; 0 for a row nothing is typed in
}

func (c *canvas) row(x, y, w int, r row) {
	if r.bg != "" {
		c.fill(rect{x, y, w, 1}, r.bg)
	}
	x, w = x+r.pad, w-2*r.pad
	if r.right != "" {
		width := min(VisibleWidth(r.right), w)
		c.put(x+w-width, y, width, r.right)
		w -= width + 1
	}
	c.put(x, y, w, r.text)
	if r.caret > 0 && y >= 0 && y < c.h {
		c.cursor = &CursorPos{Row: y, Col: min(x+r.caret-1, c.w-1)}
	}
}

// rows draws as many of rows as fit in r, from the one at top on.
func (c *canvas) rows(r rect, rows []row, top int) {
	for i := range r.h {
		if at := top + i; at >= 0 && at < len(rows) {
			c.row(r.x, r.y+i, r.w, rows[at])
		}
	}
}

// keepVisible moves top as little as possible so that rows from..to (without to) are in a view of h rows out of total.
func keepVisible(top, from, to, h, total int) int {
	if to > top+h {
		top = to - h
	}
	if from < top {
		top = from
	}
	return max(0, min(top, total-h))
}

// textRows makes a row like base of each line.
func textRows(lines []string, base row) []row {
	out := make([]row, len(lines))
	for i, line := range lines {
		out[i] = base
		out[i].text = line
	}
	return out
}

// box draws a frame with rounded corners around r and its title in the top edge.
func (c *canvas) box(r rect, style Style, color rgb, title string) {
	if r.w < 2 || r.h < 2 {
		return
	}
	across := strings.Repeat("─", r.w-2)
	c.put(r.x, r.y, r.w, style.fg(color, "╭"+across+"╮"))
	for y := r.y + 1; y < r.y+r.h-1; y++ {
		for _, x := range []int{r.x, r.x + r.w - 1} {
			if x >= 0 && x < c.w && y >= 0 && y < c.h {
				c.set(x, y, "│", 1, sgrState{fg: style.fgParams(color), bg: c.cells[y*c.w+x].style.bg})
			}
		}
	}
	c.put(r.x, r.y+r.h-1, r.w, style.fg(color, "╰"+across+"╯"))
	if title != "" && r.w > 6 {
		c.put(r.x+2, r.y, r.w-4, " "+title+" ")
	}
}

// lines returns the rows of the frame, each exactly as wide as the screen.
func (c *canvas) lines() []string {
	out := make([]string, c.h)
	var b strings.Builder
	for y := range out {
		b.Reset()
		open := ""
		var last *cell // whose style is the open one
		for x := range c.w {
			cl := &c.cells[y*c.w+x]
			if cl.follows {
				continue
			}
			if last == nil || cl.style != last.style {
				style := cl.style
				if style.fg == "" {
					style.fg = c.fg
				}
				if style.bg == "" {
					style.bg = c.bg
				}
				if next := style.format(); next != open {
					if open != "" {
						b.WriteString(RESET)
					}
					b.WriteString(next)
					open = next
				}
			}
			last = cl
			b.WriteString(cl.text)
			// Terminals disagree about the width of emoji: say where the next column is rather than shift the row.
			if len(cl.text) > 3 && x+GraphemeWidth(cl.text) < c.w {
				b.WriteString("\x1b[" + strconv.Itoa(x+GraphemeWidth(cl.text)+1) + "G")
			}
		}
		if open != "" {
			b.WriteString(RESET)
		}
		out[y] = b.String()
	}
	return out
}
