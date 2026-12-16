package provider

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var openAIGPTVersionRe = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:$|[-_])`)

func normalizeModelSlug(model string) string {
	id := strings.ToLower(strings.TrimSpace(cleanGoogleModelID(model)))
	if _, after, ok := strings.CutLast(id, "/"); ok {
		id = after
	}
	return id
}

// openAIGPTVersion reads the version out of a GPT model id: 5 and 4 for gpt-5.4-mini.
func openAIGPTVersion(id string) (major, minor int, ok bool) {
	m := openAIGPTVersionRe.FindStringSubmatch(id)
	if m == nil {
		return 0, 0, false
	}
	return parseModelVersion(m[1], m[2])
}

// parseModelVersion converts the digits that a model id pattern matched. No minor version counts as 0.
func parseModelVersion(majorDigits, minorDigits string) (major, minor int, ok bool) {
	major, majorErr := strconv.Atoi(majorDigits)
	minor, minorErr := strconv.Atoi(cmp.Or(minorDigits, "0"))
	return major, minor, majorErr == nil && minorErr == nil
}

// openAIGPTAtLeast reports whether id names a GPT model of this version or a later one.
func openAIGPTAtLeast(id string, wantMajor, wantMinor int) bool {
	major, minor, ok := openAIGPTVersion(id)
	return ok && (major > wantMajor || (major == wantMajor && minor >= wantMinor))
}

func isKnownNonReasoningOpenAIModel(id string) bool {
	return strings.HasPrefix(id, "gpt-3") || strings.HasPrefix(id, "gpt-4") || strings.HasPrefix(id, "chatgpt-4o") ||
		strings.HasPrefix(id, "gpt-5-chat")
}

// thinkingEffortOrder lists the shared effort levels from least to most effort.
var thinkingEffortOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

func thinkingEffortRank(level string) int {
	for i, l := range thinkingEffortOrder {
		if l == level {
			return i
		}
	}
	return -1
}

// clampThinkingEffort returns level when supported holds it. Otherwise "none"
// and "minimal" move up to the lowest supported level, and every other level
// moves down to the highest supported level below it.
func clampThinkingEffort(level string, supported []string) string {
	if slices.Contains(supported, level) {
		return level
	}
	rank := thinkingEffortRank(level)
	if rank < 0 {
		return level
	}
	if level == "none" || level == "minimal" {
		for _, l := range thinkingEffortOrder[rank+1:] {
			if slices.Contains(supported, l) {
				return l
			}
		}
		return level
	}
	for i := rank - 1; i >= 0; i-- {
		l := thinkingEffortOrder[i]
		if l == "none" || l == "minimal" {
			break
		}
		if slices.Contains(supported, l) {
			return l
		}
	}
	return level
}

// openAIModelEfforts holds the reasoning.effort values that OpenAI's model
// pages list for each model. complete is false where a page names only the
// values a model rejects; those models keep every other value as asked.
type openAIModelEfforts struct {
	supported []string
	rejects   []string
	complete  bool
}

var openAIKnownModelEfforts = map[string]openAIModelEfforts{
	"gpt-6-astra":   {supported: []string{"low", "medium", "high", "xhigh", "max"}, complete: true},
	"gpt-6.1-sol":   {supported: []string{"low", "medium", "high", "xhigh", "max"}, complete: true},
	"gpt-6.3-astra": {supported: []string{"low", "medium", "high", "xhigh", "max"}, complete: true},
	"gpt-6-luna":    {supported: []string{"none", "low", "medium", "high", "xhigh", "max"}, complete: true},
	"gpt-6.1-terra": {supported: []string{"none", "low", "medium", "high", "xhigh", "max"}, complete: true},
	"gpt-5.6-sol":   {supported: []string{"none", "low", "medium", "high", "xhigh", "max"}, complete: true},
	"gpt-6.2-astra": {rejects: []string{"none"}},
	"gpt-6.2-sol":   {rejects: []string{"none"}},
}

var datedSnapshotSuffixRe = regexp.MustCompile(`^-\d{4}-\d{2}-\d{2}$`)

// lookupOpenAIModelEfforts matches a model id, or a dated snapshot of it such
// as gpt-6-astra-2026-05-01, against openAIKnownModelEfforts.
func lookupOpenAIModelEfforts(id string) (openAIModelEfforts, bool) {
	if e, ok := openAIKnownModelEfforts[id]; ok {
		return e, true
	}
	for name, e := range openAIKnownModelEfforts {
		if rest, ok := strings.CutPrefix(id, name); ok && datedSnapshotSuffixRe.MatchString(rest) {
			return e, true
		}
	}
	return openAIModelEfforts{}, false
}

var openAIOSeriesRe = regexp.MustCompile(`^o\d(?:$|[-_])`)

// openAIFamilyEfforts returns the reasoning.effort values that the model pages list for the GPT-5 version or
// o-series an id belongs to. It serves models without a row in openAIKnownModelEfforts, and returns nil where
// it knows no limit: GPT-6 and later, and models of other vendors.
func openAIFamilyEfforts(id string) []string {
	if openAIOSeriesRe.MatchString(id) {
		return []string{"low", "medium", "high"}
	}
	major, minor, ok := openAIGPTVersion(id)
	if !ok || major != 5 {
		return nil
	}
	switch {
	case minor == 0:
		return []string{"minimal", "low", "medium", "high"}
	case minor == 1:
		return []string{"none", "low", "medium", "high"}
	case minor <= 5:
		return []string{"none", "low", "medium", "high", "xhigh"}
	default:
		return []string{"none", "low", "medium", "high", "xhigh", "max"}
	}
}

func resolveOpenAIThinkingEffort(baseEffort, vaultEffort, model string) string {
	if vaultEffort == "" || vaultEffort == "default" {
		return baseEffort
	}
	id := normalizeModelSlug(model)
	if isKnownNonReasoningOpenAIModel(id) {
		return ""
	}
	if known, ok := lookupOpenAIModelEfforts(id); ok {
		if known.complete {
			return clampThinkingEffort(vaultEffort, known.supported)
		}
		if slices.Contains(known.rejects, vaultEffort) {
			// The lowest level the page leaves open.
			return clampThinkingEffort(vaultEffort, []string{"low", "medium", "high", "xhigh", "max"})
		}
		return vaultEffort
	}
	if vaultEffort == "none" {
		if openAIGPTAtLeast(id, 5, 1) {
			return "none"
		}
		// Earlier models always reason, and other vendors may not know the value.
		return ""
	}
	if efforts := openAIFamilyEfforts(id); efforts != nil {
		return clampThinkingEffort(vaultEffort, efforts)
	}
	return vaultEffort
}

// Anthropic thinking modes used inside this package. Vault compat accepts only
// "adaptive" and "none"; the other two come from resolveAnthropicThinkingEffort.
const (
	anthropicThinkingAdaptive     = "adaptive"
	anthropicThinkingNone         = "none"          // omit thinking and output_config
	anthropicThinkingDisabled     = "disabled"      // thinking: {type: disabled}, no effort
	anthropicThinkingBetweenTools = "between_tools" // thinking: {type: between_tools}, no effort
	anthropicThinkingEnabled      = "enabled"       // thinking: {type: enabled, budget_tokens}, for models without adaptive
)

// anthropicThinkingBudgets maps an effort level to budget_tokens for models
// that only take extended thinking. The docs set 1024 as the smallest budget.
var anthropicThinkingBudgets = map[string]int{
	"minimal": 1024,
	"low":     4096,
	"medium":  8192,
	"high":    16384,
	"xhigh":   32000,
	"max":     32000,
}

// anthropicThinkingBudget returns budget_tokens for effort, kept below
// maxTokens as the docs require. It returns 0 when no budget fits.
func anthropicThinkingBudget(effort string, maxTokens int) int {
	b, ok := anthropicThinkingBudgets[effort]
	if !ok {
		b = anthropicThinkingBudgets["high"]
	}
	if b >= maxTokens {
		b = maxTokens - 1
	}
	if b < 1024 {
		return 0
	}
	return b
}

var anthropicModelRe = regexp.MustCompile(`claude-(opus|sonnet|haiku|fable|mythos)-(\d+)(?:-(\d{1,2}))?(?:$|[^\d])`)

// anthropicModelCaps records what Anthropic's effort and extended-thinking
// docs say about one model.
type anthropicModelCaps struct {
	known  bool
	effort bool // accepts output_config.effort
	xhigh  bool
	max    bool
	// noneMode says how "none" is sent: anthropicThinkingAdaptive for models
	// whose thinking is always on (sent as adaptive at the lowest effort),
	// anthropicThinkingBetweenTools, anthropicThinkingDisabled, or
	// anthropicThinkingNone where thinking is off unless asked for.
	noneMode string
	// legacyThinking marks models that reject adaptive thinking and take only
	// thinking: {type: enabled, budget_tokens}.
	legacyThinking bool
}

func parseAnthropicModel(id string) (family string, major, minor int, ok bool) {
	if strings.Contains(id, "claude-mythos-preview") {
		return "mythos-preview", 0, 0, true
	}
	m := anthropicModelRe.FindStringSubmatch(id)
	if m == nil {
		return "", 0, 0, false
	}
	major, minor, ok = parseModelVersion(m[2], m[3])
	return m[1], major, minor, ok
}

func anthropicCapsFor(model string) anthropicModelCaps {
	family, major, minor, ok := parseAnthropicModel(normalizeModelSlug(model))
	if !ok {
		return anthropicModelCaps{}
	}
	v := fmt.Sprintf("%d.%d", major, minor)
	full := anthropicModelCaps{known: true, effort: true, xhigh: true, max: true}
	switch family {
	case "mythos-preview":
		return anthropicModelCaps{known: true, effort: true, max: true, noneMode: anthropicThinkingAdaptive}
	case "fable", "mythos":
		if major == 5 {
			full.noneMode = anthropicThinkingAdaptive
			return full
		}
	case "opus":
		switch v {
		case "5.5":
			full.noneMode = anthropicThinkingAdaptive
			return full
		case "5.0":
			full.noneMode = anthropicThinkingDisabled
			return full
		case "4.8", "4.7":
			full.noneMode = anthropicThinkingNone
			return full
		case "4.6":
			return anthropicModelCaps{known: true, effort: true, max: true, noneMode: anthropicThinkingNone}
		case "4.5":
			return anthropicModelCaps{known: true, effort: true, noneMode: anthropicThinkingNone, legacyThinking: true}
		}
	case "sonnet":
		switch v {
		case "5.5":
			full.noneMode = anthropicThinkingBetweenTools
			return full
		case "5.0":
			full.noneMode = anthropicThinkingDisabled
			return full
		case "4.6":
			return anthropicModelCaps{known: true, effort: true, max: true, noneMode: anthropicThinkingNone}
		case "4.5":
			return anthropicModelCaps{known: true, noneMode: anthropicThinkingNone, legacyThinking: true}
		}
	case "haiku":
		switch v {
		case "5.5":
			full.noneMode = anthropicThinkingDisabled
			return full
		case "4.5":
			return anthropicModelCaps{known: true, noneMode: anthropicThinkingNone, legacyThinking: true}
		}
	}
	return anthropicModelCaps{}
}

func resolveAnthropicThinkingEffort(baseMode, baseEffort, vaultEffort, model string) (mode, effort string) {
	mode, effort = baseMode, baseEffort
	caps := anthropicCapsFor(model)
	if baseMode == anthropicThinkingNone && !caps.known {
		// The provider is configured as taking no thinking fields, and nothing says this model does.
		return mode, effort
	}
	switch vaultEffort {
	case "", "default":
		return mode, effort
	case "none":
		if !caps.known {
			return anthropicThinkingNone, effort
		}
		if caps.noneMode == anthropicThinkingAdaptive {
			return anthropicThinkingAdaptive, "low"
		}
		return caps.noneMode, effort
	case "minimal":
		return anthropicThinkingAdaptive, "low"
	case "low", "medium", "high":
		return anthropicThinkingAdaptive, vaultEffort
	case "xhigh":
		if !caps.known || caps.xhigh {
			return anthropicThinkingAdaptive, "xhigh"
		}
		return anthropicThinkingAdaptive, "high"
	case "max":
		switch {
		case !caps.known || caps.max:
			return anthropicThinkingAdaptive, "max"
		case caps.xhigh:
			return anthropicThinkingAdaptive, "xhigh"
		default:
			return anthropicThinkingAdaptive, "high"
		}
	default:
		return mode, effort
	}
}

func geminiMajorVersion(id string) (int, bool) {
	m := geminiMajorRe.FindStringSubmatch(id)
	if m == nil {
		return 0, false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return major, true
}

func googleDisallowsMinimalLevel(id string) bool {
	if strings.Contains(id, "pro") || strings.HasPrefix(id, "gemini-3.8") {
		return true
	}
	if strings.HasSuffix(id, "-latest") {
		// An alias moves to newer versions, which may not take MINIMAL; every Flash-Lite so far does.
		return !strings.Contains(id, "flash-lite")
	}
	major, ok := geminiMajorVersion(id)
	return ok && major >= 4
}

// googleSupportsXHighLevel follows the Vertex AI guide, which lists XHIGH only
// for gemini-4-neon. Other models clamp to HIGH until a doc lists XHIGH for them.
func googleSupportsXHighLevel(id string) bool {
	return strings.HasPrefix(id, "gemini-4-neon")
}

func applyGoogleThinkingEffortForModel(compat *GoogleCompat, vaultEffort, model string) {
	if vaultEffort == "" || vaultEffort == "default" {
		return
	}
	id := normalizeModelSlug(model)
	if vaultEffort == "max" {
		// Gemini has no level above xhigh.
		vaultEffort = "xhigh"
	}

	// Pre-2.5 Gemini models do not support thinking controls.
	if strings.HasPrefix(id, "gemini-1.") || strings.HasPrefix(id, "gemini-1-") || strings.HasPrefix(id, "gemini-2.0") {
		compat.IncludeThoughts = nil
		compat.ThinkingBudget = nil
		compat.ThinkingLevel = ""
		return
	}

	// Gemini 2.5 models use numeric thinkingBudget rather than thinkingLevel.
	if strings.HasPrefix(id, "gemini-2.5") {
		compat.ThinkingLevel = ""
		switch vaultEffort {
		case "none":
			off := false
			compat.IncludeThoughts = &off
			b := 0
			if strings.Contains(id, "pro") {
				// 2.5 Pro cannot turn thinking off; 128 is its smallest budget.
				b = 128
			}
			compat.ThinkingBudget = &b
		case "minimal":
			on := true
			b := 1024
			compat.IncludeThoughts = &on
			compat.ThinkingBudget = &b
		case "low":
			on := true
			b := 4096
			compat.IncludeThoughts = &on
			compat.ThinkingBudget = &b
		case "medium":
			on := true
			b := 8192
			compat.IncludeThoughts = &on
			compat.ThinkingBudget = &b
		case "high":
			on := true
			b := 24576
			compat.IncludeThoughts = &on
			compat.ThinkingBudget = &b
		case "xhigh":
			on := true
			b := 24576
			if strings.Contains(id, "pro") {
				b = 32768
			}
			compat.IncludeThoughts = &on
			compat.ThinkingBudget = &b
		}
		return
	}

	// Gemini 3+, Gemini 4+, "-latest" aliases, and unknown models use thinkingLevel.
	compat.ThinkingBudget = nil
	switch vaultEffort {
	case "none":
		// Gemini 3+ has no level that turns thinking off, and leaving the
		// level unset means the model's default (high). Send the lowest level.
		off := false
		compat.IncludeThoughts = &off
		if googleDisallowsMinimalLevel(id) {
			compat.ThinkingLevel = "low"
		} else {
			compat.ThinkingLevel = "minimal"
		}
	case "minimal":
		on := true
		compat.IncludeThoughts = &on
		if googleDisallowsMinimalLevel(id) {
			compat.ThinkingLevel = "low"
		} else {
			compat.ThinkingLevel = "minimal"
		}
	case "low":
		on := true
		compat.IncludeThoughts = &on
		compat.ThinkingLevel = "low"
	case "medium":
		on := true
		compat.IncludeThoughts = &on
		if strings.HasPrefix(id, "gemini-3-pro") {
			compat.ThinkingLevel = "high"
		} else {
			compat.ThinkingLevel = "medium"
		}
	case "high":
		on := true
		compat.IncludeThoughts = &on
		compat.ThinkingLevel = "high"
	case "xhigh":
		on := true
		compat.IncludeThoughts = &on
		if googleSupportsXHighLevel(id) {
			compat.ThinkingLevel = "xhigh"
		} else {
			compat.ThinkingLevel = "high"
		}
	}
}
