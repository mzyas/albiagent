package tui

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

// rgb is one color of the theme.
type rgb struct{ r, g, b uint8 }

// The Smoked Acrylic theme, as in the panel's design tokens. A terminal cell cannot be translucent, so the tokens that
// are have been laid over the canvas (or the surface they sit on) once, here.
var (
	colCanvas        = rgb{0x0d, 0x10, 0x17}
	colSurface       = rgb{0x17, 0x1b, 0x26} // header, footer, code in the approval card
	colSunken        = rgb{0x1e, 0x21, 0x27} // buttons, a row that is chosen but not focused
	colComposer      = rgb{0x19, 0x1e, 0x2a} // the message box, menus
	colActive        = rgb{0x1d, 0x27, 0x3c} // the selected row or tab
	colUserBubble    = rgb{0x1c, 0x28, 0x40}
	colInsertBubble  = rgb{0x12, 0x2a, 0x37}
	colStop          = rgb{0x37, 0x17, 0x1f}
	colKey           = rgb{0x2e, 0x32, 0x3c} // a key's name in the footer
	colBorder        = rgb{0x28, 0x2a, 0x31}
	colBarEmpty      = rgb{0x39, 0x3b, 0x41}
	colText          = rgb{0xf1, 0xf5, 0xf9}
	colMuted         = rgb{0x94, 0xa3, 0xb8}
	colWorking       = rgb{0x60, 0xa5, 0xfa} // links, focus, running, write and exec tools
	colWorkingDim    = rgb{0x36, 0x5a, 0x88} // the dark half of a mark's pulse
	colWorkingSoft   = rgb{0x1e, 0x3a, 0x5f}
	colAttention     = rgb{0xc4, 0xb5, 0xfd} // "needs you"
	colAttentionDim  = rgb{0x68, 0x62, 0x8a}
	colAttentionText = rgb{0xdd, 0xd6, 0xfe}
	colAttentionSoft = rgb{0x20, 0x18, 0x33}
	colAttentionEdge = rgb{0x48, 0x3f, 0x6d}
	colDanger        = rgb{0xfc, 0xa5, 0xa5}
	colSuccess       = rgb{0x34, 0xd3, 0x99}
	colAdded         = rgb{0x11, 0x24, 0x24} // ground of an added line
	colRemoved       = rgb{0x25, 0x1f, 0x25}
	colHunk          = rgb{0x17, 0x1a, 0x20}
)

// sgr is the parameter list that selects the color: 24 bit, or the closest of the 256 color palette.
func (c rgb) sgr(ground bool, trueColor bool) string {
	lead := "38;"
	if ground {
		lead = "48;"
	}
	if trueColor {
		return lead + "2;" + strconv.Itoa(int(c.r)) + ";" + strconv.Itoa(int(c.g)) + ";" + strconv.Itoa(int(c.b))
	}
	return lead + "5;" + strconv.Itoa(c.palette())
}

// palette returns the closest color of the 256 color palette's 6x6x6 cube and gray ramp.
func (c rgb) palette() int {
	level := func(i int) int {
		if i == 0 {
			return 0
		}
		return 55 + 40*i
	}
	nearest := func(v uint8) int {
		best := 0
		for i := 1; i < 6; i++ {
			if abs(level(i)-int(v)) < abs(level(best)-int(v)) {
				best = i
			}
		}
		return best
	}
	distance := func(r, g, b int) int {
		dr, dg, db := r-int(c.r), g-int(c.g), b-int(c.b)
		return dr*dr + dg*dg + db*db
	}
	r, g, b := nearest(c.r), nearest(c.g), nearest(c.b)
	index, best := 16+36*r+6*g+b, distance(level(r), level(g), level(b))
	for i := range 24 {
		if v := 8 + 10*i; distance(v, v, v) < best {
			index, best = 232+i, distance(v, v, v)
		}
	}
	return index
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// DetectTrueColor says whether the terminal takes 24 bit colors. Every Windows console that has escape sequences does.
func DetectTrueColor() bool {
	switch strings.ToLower(os.Getenv("COLORTERM")) {
	case "truecolor", "24bit":
		return true
	}
	return runtime.GOOS == "windows" || strings.HasSuffix(os.Getenv("TERM"), "-direct")
}

// Style wraps strings with SGR escapes in the theme's colors when color output is enabled.
type Style struct {
	enabled   bool
	trueColor bool
}

// CreateStyle builds a Style with 24 bit colors.
func CreateStyle(enabled bool) Style {
	return Style{enabled: enabled, trueColor: true}
}

func (s Style) wrap(open, closeCode, text string) string {
	if !s.enabled || text == "" {
		return text
	}
	return "\x1b[" + open + "m" + text + "\x1b[" + closeCode + "m"
}

func (s Style) fg(c rgb, text string) string { return s.wrap(c.sgr(false, s.trueColor), "39", text) }

// fgParams is the SGR parameter list of a text color, or "" without colors.
func (s Style) fgParams(c rgb) string {
	if !s.enabled {
		return ""
	}
	return c.sgr(false, s.trueColor)
}

// bg is the SGR parameter list of a ground, or "" without colors: what the canvas and its rows take.
func (s Style) bg(c rgb) string {
	if !s.enabled {
		return ""
	}
	return c.sgr(true, s.trueColor)
}

// on puts text on a ground of its own, as a button or a key's name.
func (s Style) on(c rgb, text string) string { return s.wrap(c.sgr(true, s.trueColor), "49", text) }

func (s Style) Bold(text string) string   { return s.wrap("1", "22", text) }
func (s Style) Italic(text string) string { return s.wrap("3", "23", text) }

func (s Style) Dim(text string) string       { return s.fg(colMuted, text) }
func (s Style) Blue(text string) string      { return s.fg(colWorking, text) }
func (s Style) Green(text string) string     { return s.fg(colSuccess, text) }
func (s Style) Red(text string) string       { return s.fg(colDanger, text) }
func (s Style) Attention(text string) string { return s.fg(colAttention, text) }

// AttentionText is for words in the "needs you" color; Attention is for its marks.
func (s Style) AttentionText(text string) string { return s.fg(colAttentionText, text) }

// field is a line that is being typed into, behind its "/".
func (s Style) field(text string) row {
	line := s.Blue("/") + " " + text
	return row{text: line, caret: VisibleWidth(line) + 1}
}

// key draws a key's name with what it does, as in the footer.
func (s Style) key(name, what string) string {
	if !s.enabled {
		return name + " " + what
	}
	return s.on(colKey, " "+name+" ") + " " + s.Dim(what)
}
