package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/tools"
)

// diffLine is one line of a hunk. Old and New are its line numbers, 0 on the side that does not have it.
type diffLine struct {
	Kind     byte // ' ', '+' or '-'
	Old, New int
	Text     string
}

type diffHunk struct {
	Header string // "@@ -1,6 +1,8 @@"
	Scope  string // what git shows after it: the line that opens the block the hunk is in
	Lines  []diffLine
}

func (h diffHunk) title() string {
	return strings.TrimSpace(h.Header + " " + SanitizeInlineText(h.Scope))
}

// fileDiff is what changed in one file.
type fileDiff struct {
	Path           string
	Hunks          []diffHunk
	Added, Removed int
	// Note says what the lines do not show: a binary file, an end of file without a newline, a diff that was cut.
	Note string
}

func (d *fileDiff) counts(style Style) string { return countsLabel(d.Added, d.Removed, style) }

func countsLabel(added, removed int, style Style) string {
	var parts []string
	if added > 0 || removed == 0 {
		parts = append(parts, style.Green("+"+strconv.Itoa(added)))
	}
	if removed > 0 {
		parts = append(parts, style.Red("−"+strconv.Itoa(removed)))
	}
	return strings.Join(parts, " ")
}

var hunkRe = regexp.MustCompile(`^(@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@) ?(.*)$`)

// parseDiff reads the unified diff of one file, as git writes it.
func parseDiff(path, text string, truncated bool) *fileDiff {
	d := &fileDiff{Path: path}
	oldLine, newLine := 0, 0
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if m := hunkRe.FindStringSubmatch(line); m != nil {
			oldLine, _ = strconv.Atoi(m[2])
			newLine, _ = strconv.Atoi(m[3])
			d.Hunks = append(d.Hunks, diffHunk{Header: m[1], Scope: strings.TrimSpace(m[4])})
			continue
		}
		if len(d.Hunks) == 0 {
			if strings.HasPrefix(line, "Binary files") {
				d.Note = noteBinary
			}
			continue // the file header
		}
		h := &d.Hunks[len(d.Hunks)-1]
		switch {
		case strings.HasPrefix(line, "+"):
			h.Lines = append(h.Lines, diffLine{Kind: '+', New: newLine, Text: line[1:]})
			newLine++
			d.Added++
		case strings.HasPrefix(line, "-"):
			h.Lines = append(h.Lines, diffLine{Kind: '-', Old: oldLine, Text: line[1:]})
			oldLine++
			d.Removed++
		case strings.HasPrefix(line, `\`):
			d.Note = "No newline at the end of the file"
		default:
			h.Lines = append(h.Lines, diffLine{Kind: ' ', Old: oldLine, New: newLine, Text: strings.TrimPrefix(line, " ")})
			oldLine++
			newLine++
		}
	}
	if truncated {
		d.Note = noteTooLong
	}
	return d
}

// newFileDiff is the diff of a file that was not there before.
func newFileDiff(path string, file server.FilePreview) *fileDiff {
	d := compareTexts(path, "", file.Content)
	switch {
	case file.Binary:
		d.Note = noteBinary
	case file.Truncated:
		d.Note = noteTooLong
	}
	return d
}

const (
	noteBinary  = "Binary file"
	noteTooLong = "The diff is too long: the rest of it is not shown"

	diffContext = 3
	// maxDiffCells bounds the table that lines up two texts. Past it what is between the common ends counts as replaced.
	maxDiffCells = 1_000_000
)

// lineUp returns the lines that turn before into after, all of them, in order.
func lineUp(before, after []string) []diffLine {
	start := 0
	for start < len(before) && start < len(after) && before[start] == after[start] {
		start++
	}
	oldEnd, newEnd := len(before), len(after)
	for oldEnd > start && newEnd > start && before[oldEnd-1] == after[newEnd-1] {
		oldEnd--
		newEnd--
	}
	out := make([]diffLine, 0, len(after)+oldEnd-start)
	same := func(i, j int) {
		out = append(out, diffLine{Kind: ' ', Old: i + 1, New: j + 1, Text: before[i]})
	}
	for i := range start {
		same(i, i)
	}

	n, m := oldEnd-start, newEnd-start
	// common[i][j] is how many lines before[start+i:oldEnd] and after[start+j:newEnd] share.
	var common [][]int32
	if n > 0 && m > 0 && n*m <= maxDiffCells {
		common = make([][]int32, n+1)
		cells := make([]int32, (n+1)*(m+1))
		for i := range common {
			common[i] = cells[i*(m+1) : (i+1)*(m+1)]
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if before[start+i] == after[start+j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case common != nil && i < n && j < m && before[start+i] == after[start+j]:
			same(start+i, start+j)
			i++
			j++
		case i < n && (j == m || common == nil || common[i+1][j] >= common[i][j+1]):
			out = append(out, diffLine{Kind: '-', Old: start + i + 1, Text: before[start+i]})
			i++
		default:
			out = append(out, diffLine{Kind: '+', New: start + j + 1, Text: after[start+j]})
			j++
		}
	}
	for k := oldEnd; k < len(before); k++ {
		same(k, k-oldEnd+newEnd)
	}
	return out
}

func textLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
}

var scopeRe = regexp.MustCompile(`^[\p{L}_$]`)

// compareTexts is the diff between two texts, with the lines around each change as in git's.
func compareTexts(path, before, after string) *fileDiff {
	d := &fileDiff{Path: path}
	old := textLines(before)
	all := lineUp(old, textLines(after))
	for at := 0; at < len(all); {
		if all[at].Kind == ' ' {
			at++
			continue
		}
		from, end := max(0, at-diffContext), at
		for next := at; next < len(all) && next-end <= 2*diffContext; next++ {
			if all[next].Kind != ' ' {
				end = next + 1
			}
		}
		lines := all[from:min(len(all), end+diffContext)]
		at = from + len(lines)

		h := diffHunk{Lines: lines}
		var firstOld, firstNew, olds, news int
		for _, l := range lines {
			if l.Old > 0 {
				olds++
				if firstOld == 0 {
					firstOld = l.Old
				}
			}
			if l.New > 0 {
				news++
				if firstNew == 0 {
					firstNew = l.New
				}
			}
			switch l.Kind {
			case '+':
				d.Added++
			case '-':
				d.Removed++
			}
		}
		h.Header = fmt.Sprintf("@@ -%d,%d +%d,%d @@", firstOld, olds, firstNew, news)
		for i := firstOld - 2; i >= 0 && i < len(old); i-- {
			if scopeRe.MatchString(old[i]) {
				h.Scope = old[i]
				break
			}
		}
		d.Hunks = append(d.Hunks, h)
	}

	var notes []string
	if before != "" && strings.Contains(before, "\r\n") != strings.Contains(after, "\r\n") {
		notes = append(notes, "The line endings change")
	}
	if before != "" && strings.HasSuffix(before, "\n") != strings.HasSuffix(after, "\n") {
		notes = append(notes, "The newline at the end of the file changes")
	}
	d.Note = strings.Join(notes, " · ")
	return d
}

// fileChange is the input of write_file or edit_file. Old is nil for a write.
type fileChange struct {
	Path       string  `json:"path"`
	Contents   *string `json:"contents"`
	Old        *string `json:"old_string"`
	New        *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

// parseFileChange is false for the input of any other tool, and for one that is incomplete.
func parseFileChange(tool string, input json.RawMessage) (c fileChange, ok bool) {
	if !changesFile(tool) || json.Unmarshal(input, &c) != nil {
		return c, false
	}
	if tool == "write_file" {
		c.Old = nil
		return c, c.Contents != nil
	}
	return c, c.Old != nil && c.New != nil
}

// apply is the text the change would leave in its file, given what is there now.
func (c fileChange) apply(current string) (string, error) {
	if c.Old == nil {
		return *c.Contents, nil
	}
	done, err := tools.ApplyEdit(current, *c.Old, *c.New, c.ReplaceAll)
	return done.Text, err
}

// counts is what the change added and removed, as far as the input says.
func (c fileChange) counts(style Style) string {
	switch {
	case c.Old == nil:
		return countsLabel(len(textLines(*c.Contents)), 0, style)
	case c.ReplaceAll:
		return "" // it does not say how often
	}
	return compareTexts("", *c.Old, *c.New).counts(style)
}

var keywords = func() map[string]bool {
	words := map[string]bool{}
	for w := range strings.FieldsSeq(`
		abstract and as async await break case catch chan class const continue def default defer del do elif else enum
		except export extends extern false False final finally fn for from func function go goto if impl implements
		import in instanceof interface is lambda let loop map match mod module mut namespace new nil None not null of
		or package pass private protected pub public raise range readonly return select self static struct super switch
		this throw trait true True try type typeof undefined union unsafe use using var void where while with yield`) {
		words[w] = true
	}
	return words
}()

var codeToken = regexp.MustCompile("//.*$|(?:^|\\s)#.*$|\"(?:[^\"\\\\]|\\\\.)*\"|'(?:[^'\\\\]|\\\\.)*'|`[^`]*`|[\\p{L}_$][\\p{L}\\p{N}_$]*")

// highlight colors the keywords of a line of code, whatever the language, and dims its comments.
func highlight(line string, style Style) string {
	if !style.enabled {
		return line
	}
	return codeToken.ReplaceAllStringFunc(line, func(token string) string {
		switch {
		case keywords[token]:
			return style.Attention(token)
		case strings.HasPrefix(token, "//"), strings.HasPrefix(strings.TrimSpace(token), "#"):
			return style.Dim(token)
		}
		return token
	})
}

// diffRow is one row of the screen in the diff review: a unified line, or an old and a new one next to each other.
type diffRow struct {
	row    row // instead of halves, for what spans the diff: hunk headers, comments, notes
	halves []diffHalf
	ends   []int // the lines what is said about goes below this row
}

type diffHalf struct {
	line    int // the index of the line in fileDiff.all, -1 for a side that has nothing here
	numbers string
	kind    byte
	text    string
	first   bool // not the continuation of a wrapped line
}

// all returns the lines of every hunk; where a hunk starts is in starts.
func (d *fileDiff) all() (lines []diffLine, starts []int) {
	for _, h := range d.Hunks {
		starts = append(starts, len(lines))
		lines = append(lines, h.Lines...)
	}
	return lines, starts
}

type diffLayout int

const (
	diffUnified diffLayout = iota
	diffSplit
	diffNarrow // unified, with one column of numbers
)

const numberWidth = 5

// laidDiff keeps the rows of the diff that was drawn last: a diff can be long, and is drawn on every frame.
type laidDiff struct {
	diff  *fileDiff
	width int
	how   diffLayout
	style Style
	rows  []diffRow
}

func (l *laidDiff) of(d *fileDiff, width int, how diffLayout, style Style) []diffRow {
	if l.diff != d || l.width != width || l.how != how || l.style != style {
		*l = laidDiff{d, width, how, style, d.layout(width, how, style)}
	}
	return l.rows
}

// withNotes puts what notes says about a line below it.
func withNotes(rows []diffRow, lines []diffLine, notes func(i int, l diffLine) []row) []diffRow {
	out := make([]diffRow, 0, len(rows)+8)
	for _, r := range rows {
		out = append(out, r)
		for _, i := range r.ends {
			for _, note := range notes(i, lines[i]) {
				out = append(out, diffRow{row: note})
			}
		}
	}
	return out
}

// layout lays the diff out in width columns.
func (d *fileDiff) layout(width int, how diffLayout, style Style) []diffRow {
	number := func(n int) string {
		if n == 0 {
			return strings.Repeat(" ", numberWidth)
		}
		return fmt.Sprintf("%*d", numberWidth, n)
	}
	half := func(i int, l diffLine, numbers string, w int) []diffHalf {
		code := highlight(SanitizeInlineText(l.Text), style)
		var out []diffHalf
		for j, part := range WrapStyledLine(code, max(8, w-VisibleWidth(numbers)-4)) {
			if j > 0 {
				numbers = strings.Repeat(" ", VisibleWidth(numbers))
			}
			out = append(out, diffHalf{line: i, numbers: numbers, kind: l.Kind, text: part, first: j == 0})
		}
		return out
	}
	var out []diffRow
	span := func(rows ...row) {
		for _, r := range rows {
			out = append(out, diffRow{row: r})
		}
	}
	at := 0
	for hi, h := range d.Hunks {
		if hi > 0 {
			span(row{})
		}
		span(row{text: style.Dim(h.title()), bg: style.bg(colHunk), pad: 1})
		if how != diffSplit {
			for i, l := range h.Lines {
				numbers := number(l.Old) + number(l.New)
				if how == diffNarrow {
					numbers = number(l.New)
					if l.Kind == '-' {
						numbers = number(l.Old)
					}
				}
				for _, part := range half(at+i, l, numbers, width) {
					out = append(out, diffRow{halves: []diffHalf{part}})
				}
				out[len(out)-1].ends = []int{at + i}
			}
			at += len(h.Lines)
			continue
		}
		w := width / 2
		beside := func(left, right []int) {
			var ends []int
			for k := range max(len(left), len(right)) {
				var sides [2][]diffHalf
				for side, lines := range [][]int{left, right} {
					if k >= len(lines) {
						continue
					}
					l := h.Lines[lines[k]]
					n := l.Old
					if side == 1 {
						n = l.New
					}
					sides[side] = half(at+lines[k], l, number(n), w)
					if side == 1 || l.Kind == '-' {
						ends = append(ends, at+lines[k])
					}
				}
				for r := range max(len(sides[0]), len(sides[1])) {
					halves := []diffHalf{{line: -1}, {line: -1}}
					for side := range sides {
						if r < len(sides[side]) {
							halves[side] = sides[side][r]
						}
					}
					out = append(out, diffRow{halves: halves})
				}
			}
			out[len(out)-1].ends = ends
		}
		for i := 0; i < len(h.Lines); {
			if h.Lines[i].Kind == ' ' {
				beside([]int{i}, []int{i})
				i++
				continue
			}
			var removed, added []int
			for ; i < len(h.Lines) && h.Lines[i].Kind != ' '; i++ {
				if h.Lines[i].Kind == '-' {
					removed = append(removed, i)
				} else {
					added = append(added, i)
				}
			}
			beside(removed, added)
		}
		at += len(h.Lines)
	}
	if d.Note != "" {
		span(row{}, row{text: style.Dim("· " + d.Note), pad: 1})
	} else if len(d.Hunks) == 0 {
		span(row{text: style.Dim("No lines changed"), pad: 1})
	}
	return out
}

func (r diffRow) has(line int) bool {
	return slices.ContainsFunc(r.halves, func(h diffHalf) bool { return h.line == line })
}

// diffRow draws one row of a diff. The line at cursor is marked; -1 marks none.
func (c *canvas) diffRow(x, y, w int, r diffRow, cursor int, style Style) {
	if r.halves == nil {
		c.row(x, y, w, r.row)
		return
	}
	each := w / len(r.halves)
	for i, h := range r.halves {
		at, width := x+i*each, each
		if i == len(r.halves)-1 {
			width = w - i*each
		}
		if h.line < 0 {
			c.row(at, y, width, row{bg: style.bg(colHunk)})
			continue
		}
		var ground string
		sign := " "
		switch h.kind {
		case '+':
			ground, sign = style.bg(colAdded), style.Green("+")
		case '-':
			ground, sign = style.bg(colRemoved), style.Red("−")
		}
		if !h.first {
			sign = " "
		}
		numbers := style.Dim(h.numbers)
		if h.line == cursor {
			ground = style.bg(colActive)
			numbers = style.Blue(h.numbers)
		}
		c.row(at, y, width, row{text: numbers + " " + sign + " " + h.text, bg: ground})
		if h.line == cursor && h.first {
			c.put(at, y, 1, style.Blue("▌"))
		}
	}
}
