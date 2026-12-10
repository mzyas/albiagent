package provider

import (
	"maps"
	"regexp"
	"strconv"
	"strings"
)

// Gemini 3 and later models attach a thought signature to the first function call of each step they take, and
// refuse (400) a later request that replays the step's function call without it. A conversation that a model of
// another kind wrote, or one rebuilt from neutral messages because the native parts could not be replayed, has
// no signature to give. Google documents a placeholder for exactly that case; it is a last resort that tells the
// model nothing about its earlier reasoning, which is better than failing the request.
const googleSkipThoughtSignature = "skip_thought_signature_validator"

var geminiMajorRe = regexp.MustCompile(`^gemini-(\d+)`)

// geminiNeedsThoughtSignatures reports whether model is Gemini 3 or later. The model may be a plain id, a
// "models/<id>" name, or an id behind a gateway's prefix ("group/gemini-3.8-flash"). A model whose name does not
// say which generation it is gets nothing added.
func geminiNeedsThoughtSignatures(model string) bool {
	id := cleanGoogleModelID(model)
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	m := geminiMajorRe.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	major, err := strconv.Atoi(m[1])
	return err == nil && major >= 3
}

// addPlaceholderThoughtSignatures gives the first function call of each model turn that lacks a signature the
// placeholder one. A parallel call after the first carries none by Google's own rule, and a call that already
// has a signature (one replayed natively) is left as it is.
func addPlaceholderThoughtSignatures(contents []GoogleContent) {
	for ci := range contents {
		if contents[ci].Role != "model" {
			continue
		}
		for pi, part := range contents[ci].Parts {
			if _, isCall := part["functionCall"]; !isCall {
				continue
			}
			if _, signed := part["thoughtSignature"]; !signed {
				signedPart := maps.Clone(part)
				signedPart["thoughtSignature"] = googleSkipThoughtSignature
				contents[ci].Parts[pi] = signedPart
			}
			break
		}
	}
}
