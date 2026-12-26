package tui

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	openFenceRe  = regexp.MustCompile("^(`{3,})(.*)$")
	closeFenceRe = regexp.MustCompile("^`+$")
	headingRe    = regexp.MustCompile(`^(#{1,6})\s+(.+)$`)
	quoteRe      = regexp.MustCompile(`^>\s?(.*)$`)
	ulRe         = regexp.MustCompile(`^(\s*)[-*]\s+(.+)$`)
	olRe         = regexp.MustCompile(`^(\s*)(\d+\.)\s+(.+)$`)
)

func isWordOrPathRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '/' || r == '\\'
}

func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 1; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func styleInline(text string, style Style) string {
	var out strings.Builder
	out.Grow(len(text))
	i := 0
	for i < len(text) {
		if text[i] == '`' {
			rel := strings.IndexByte(text[i+1:], '`')
			if rel > 0 {
				end := i + 1 + rel
				out.WriteString(style.Blue(text[i+1 : end]))
				i = end + 1
				continue
			}
		}
		if strings.HasPrefix(text[i:], "**") {
			rel := strings.Index(text[i+2:], "**")
			if rel > 0 {
				end := i + 2 + rel
				out.WriteString(style.Bold(text[i+2 : end]))
				i = end + 2
				continue
			}
		}
		if text[i] == '*' && (i+1 >= len(text) || (text[i+1] != '*' && text[i+1] != ' ')) {
			prevOK := true
			if i > 0 {
				prevR, _ := utf8.DecodeLastRuneInString(text[:i])
				prevOK = !isWordOrPathRune(prevR)
			}
			if prevOK && i+1 < len(text) {
				rel := strings.IndexByte(text[i+1:], '*')
				if rel > 0 {
					end := i + 1 + rel
					nextOK := true
					if end+1 < len(text) {
						if text[end+1] == '*' {
							nextOK = false
						} else {
							nextR, _ := utf8.DecodeRuneInString(text[end+1:])
							nextOK = !isWordOrPathRune(nextR)
						}
					}
					if text[end-1] != ' ' && nextOK {
						out.WriteString(style.Italic(text[i+1 : end]))
						i = end + 1
						continue
					}
				}
			}
		}
		_, w := utf8.DecodeRuneInString(text[i:])
		if w <= 0 {
			w = 1
		}
		out.WriteString(text[i : i+w])
		i += w
	}
	return out.String()
}

// renderLine appends one line of sanitized text to out. open is the length of the code fence open
// before the line; the second result is the length of the one open after it.
func renderLine(out []string, line string, open, maxW int, style Style) ([]string, int) {
	trimmed := strings.TrimSpace(line)
	if open == 0 {
		if m := openFenceRe.FindStringSubmatch(trimmed); len(m) > 0 {
			lang := strings.TrimSpace(m[2])
			label := "┌─ code"
			if lang != "" {
				label = "┌─ " + lang
			}
			return append(out, WrapStyledLine(style.Dim(label), maxW)...), len(m[1])
		}
	} else {
		if closeFenceRe.MatchString(trimmed) && len(trimmed) >= open {
			return append(out, WrapStyledLine(style.Dim("└─"), maxW)...), 0
		}
		return append(out, WrapStyledLine(style.Dim("│ ")+line, maxW)...), open
	}

	if trimmed == "" {
		return append(out, ""), 0
	}
	if isHorizontalRule(trimmed) {
		return append(out, style.Dim(strings.Repeat("─", min(40, maxW)))), 0
	}
	var styled, prefix string
	if m := headingRe.FindStringSubmatch(trimmed); len(m) > 0 {
		styled = style.Bold(styleInline(m[2], style))
	} else if m := quoteRe.FindStringSubmatch(line); len(m) > 0 {
		prefix, styled = style.Dim("│ "), style.Italic(styleInline(m[1], style))
	} else if m := ulRe.FindStringSubmatch(line); len(m) > 0 {
		prefix, styled = m[1]+style.Blue("•")+" ", styleInline(m[2], style)
	} else if m := olRe.FindStringSubmatch(line); len(m) > 0 {
		prefix, styled = m[1]+style.Blue(m[2])+" ", styleInline(m[3], style)
	} else {
		styled = styleInline(line, style)
	}
	return appendHanging(out, prefix, styled, maxW), 0
}

// appendHanging wraps text behind prefix, with the lines that follow the first one indented as far.
func appendHanging(out []string, prefix, text string, width int) []string {
	indent := VisibleWidth(prefix)
	if indent > width/2 {
		return append(out, WrapWords(prefix+text, width)...)
	}
	for i, line := range WrapWords(text, width-indent) {
		if i > 0 {
			prefix = strings.Repeat(" ", indent)
		}
		out = append(out, prefix+line)
	}
	return out
}

// RenderMarkdown formats sanitized Markdown blocks for terminal display,
// preserving globs and math while wrapping every physical line to width.
func RenderMarkdown(raw string, width int, style Style) []string {
	clean := SanitizeTerminalText(raw)
	if clean == "" {
		return nil
	}
	maxW := max(4, width)
	var out []string
	fenceLen := 0
	for line := range strings.SplitSeq(clean, "\n") {
		out, fenceLen = renderLine(out, line, fenceLen, maxW, style)
	}
	return out
}

// streamingMarkdown is RenderMarkdown for a text that is still growing, doing only the new part.
// Markdown here is rendered line by line and all a line passes on is the open code fence, so a
// finished line never needs rendering again. The unfinished last line is rendered on every call.
type streamingMarkdown struct {
	width    int
	style    Style
	finished string // the source of the rendered lines
	lines    []string
	fenceLen int
}

// render returns the lines RenderMarkdown would give for raw.
func (s *streamingMarkdown) render(raw string) []string {
	// An escape sequence can run over several lines, so such a text can only be cleaned as a whole.
	if strings.Contains(raw, "\x1b") {
		return RenderMarkdown(raw, s.width, s.style)
	}
	if !strings.HasPrefix(raw, s.finished) {
		s.finished, s.lines, s.fenceLen = "", nil, 0
	}
	maxW := max(4, s.width)
	end := strings.LastIndexByte(raw, '\n') + 1
	if end > len(s.finished) {
		// The part ends with a newline, which is dropped so that no line follows it.
		added := strings.TrimSuffix(SanitizeTerminalText(raw[len(s.finished):end]), "\n")
		for line := range strings.SplitSeq(added, "\n") {
			s.lines, s.fenceLen = renderLine(s.lines, line, s.fenceLen, maxW, s.style)
		}
		s.finished = raw[:end]
	}
	rest := SanitizeTerminalText(raw[end:])
	if end == 0 && rest == "" {
		return nil
	}
	out := slices.Clone(s.lines) // s.lines goes on from the finished lines
	fenceLen := s.fenceLen
	for line := range strings.SplitSeq(rest, "\n") {
		out, fenceLen = renderLine(out, line, fenceLen, maxW, s.style)
	}
	return out
}
