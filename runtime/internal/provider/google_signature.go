package provider

import (
	"regexp"
	"strconv"
	"strings"
)

var geminiMajorRe = regexp.MustCompile(`^gemini-(\d+)`)

// geminiNeedsThoughtSignatures reports whether model is Gemini 3 or later. The model may be a plain id, a
// "models/<id>" name, or an id behind a gateway's prefix ("group/gemini-3.8-flash"). A model whose name does not
// say which generation it is gets nothing added.
func geminiNeedsThoughtSignatures(model string) bool {
	id := cleanGoogleModelID(model)
	if _, after, ok := strings.CutLast(id, "/"); ok {
		id = after
	}
	m := geminiMajorRe.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	major, err := strconv.Atoi(m[1])
	return err == nil && major >= 3
}
