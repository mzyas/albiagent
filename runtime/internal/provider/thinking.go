package provider

import (
	"regexp"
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

func openAISupportsReasoningNone(id string) bool {
	m := openAIGPTVersionRe.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return false
	}
	minor := 0
	if m[2] != "" {
		minor, err = strconv.Atoi(m[2])
		if err != nil {
			return false
		}
	}
	return major >= 6 || (major == 5 && minor >= 1)
}

func isKnownNonReasoningOpenAIModel(id string) bool {
	return strings.HasPrefix(id, "gpt-3") || strings.HasPrefix(id, "gpt-4") || strings.HasPrefix(id, "chatgpt-4o")
}

func resolveOpenAIThinkingEffort(baseEffort, vaultEffort, model string) string {
	if vaultEffort == "" || vaultEffort == "default" {
		return baseEffort
	}
	id := normalizeModelSlug(model)
	if isKnownNonReasoningOpenAIModel(id) {
		return ""
	}
	if vaultEffort == "none" {
		if openAISupportsReasoningNone(id) {
			return "none"
		}
		return ""
	}
	return vaultEffort
}

func resolveAnthropicThinkingEffort(baseMode, baseEffort, vaultEffort, model string) (mode, effort string) {
	mode, effort = baseMode, baseEffort
	switch vaultEffort {
	case "", "default":
		return mode, effort
	case "none":
		return "none", effort
	case "minimal":
		return "adaptive", "low"
	case "low", "medium", "high":
		return "adaptive", vaultEffort
	case "xhigh":
		id := normalizeModelSlug(model)
		if strings.Contains(id, "opus") || strings.Contains(id, "fable") {
			return "adaptive", "max"
		}
		return "adaptive", "high"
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
	major, ok := geminiMajorVersion(id)
	return ok && major >= 4
}

func googleSupportsXHighLevel(id string) bool {
	if strings.HasPrefix(id, "gemini-4-neon") || strings.HasPrefix(id, "gemini-4-hydrogen") {
		return true
	}
	major, ok := geminiMajorVersion(id)
	return ok && major >= 5
}

func applyGoogleThinkingEffortForModel(compat *GoogleCompat, vaultEffort, model string) {
	if vaultEffort == "" || vaultEffort == "default" {
		return
	}
	id := normalizeModelSlug(model)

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
			if strings.Contains(id, "pro") {
				compat.ThinkingBudget = nil
			} else {
				zero := 0
				compat.ThinkingBudget = &zero
			}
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
		off := false
		compat.IncludeThoughts = &off
		compat.ThinkingLevel = ""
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
