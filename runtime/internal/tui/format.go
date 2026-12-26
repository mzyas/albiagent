package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func sliceFirstRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// FormatTokens formats token counters concisely (e.g. 950, 1.4k, 128k, 1.2M).
func FormatTokens(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	if n < 1_000_000 {
		if n < 10_000 {
			return fmt.Sprintf("%.1fk", float64(n)/1000.0)
		}
		return fmt.Sprintf("%.0fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
}

// ActiveModelContextWindow resolves the configured context window for (providerID, modelID).
func ActiveModelContextWindow(status *vault.SecretsStatus, providerID, modelID string) int {
	if status == nil || providerID == "" || modelID == "" {
		return 0
	}
	prov, ok := status.Providers[providerID]
	if !ok {
		return 0
	}
	for _, m := range prov.Models {
		if m.ID == modelID && m.ContextWindow != nil && *m.ContextWindow > 0 {
			return *m.ContextWindow
		}
	}
	return 0
}

// FormatContextUsage formats context token usage and optional percentage against window size.
func FormatContextUsage(contextTokens, contextWindow int) string {
	if contextWindow <= 0 {
		return FormatTokens(contextTokens)
	}
	return fmt.Sprintf("%s/%s (%d%%)", FormatTokens(contextTokens), FormatTokens(contextWindow), contextPercent(contextTokens, contextWindow))
}

func contextPercent(tokens, window int) int {
	return min(999, int(math.Round(float64(tokens)/float64(window)*100.0)))
}

// plural is n with the word for that many.
func plural(n int, one, many string) string {
	if n == 1 {
		many = one
	}
	return strconv.Itoa(n) + " " + many
}

// ToolSummary extracts a safe single-line summary of tool invocation arguments.
func ToolSummary(input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(input, &obj); err == nil && obj != nil {
		if cmd, ok := obj["command"].(string); ok {
			firstLine, _, _ := strings.Cut(SanitizeTerminalText(cmd), "\n")
			return sliceFirstRunes(SanitizeInlineText(firstLine), 120)
		}
		p, hasPath := obj["path"].(string)
		if pattern, ok := obj["pattern"].(string); ok {
			if hasPath {
				pattern += " in " + p
			}
			return sliceFirstRunes(SanitizeInlineText(pattern), 120)
		}
		if hasPath {
			return SanitizeInlineText(p)
		}
	}
	raw := strings.TrimSpace(string(input))
	if raw == "" {
		raw = "null"
	}
	return sliceFirstRunes(SanitizeInlineText(raw), 120)
}

// RequestBody holds everything a request would run or write.
type RequestBody struct {
	Label        string
	Lines        []string
	Preformatted bool // a diff: every line starts with its "- " or "+ " marker
}

// ApprovalBody lays out run_command, write_file and edit_file in full, and any other input as indented JSON.
func ApprovalBody(name string, input json.RawMessage) RequestBody {
	var obj map[string]any
	_ = json.Unmarshal(input, &obj)
	text := func(label, raw string) RequestBody {
		return RequestBody{Label: label, Lines: splitCleanLines(raw)}
	}
	switch name {
	case "run_command":
		if cmd, ok := obj["command"].(string); ok {
			label := "Command"
			// Sent when the session has several folders: where the command would run.
			if cwd, ok := obj["cwd"].(string); ok {
				label += " in " + SanitizeInlineText(cwd)
			}
			return text(label, cmd)
		}
	case "write_file":
		p, pOK := obj["path"].(string)
		contents, cOK := obj["contents"].(string)
		if pOK && cOK {
			return text(SanitizeInlineText(p), contents)
		}
	case "edit_file":
		if p, ok := obj["path"].(string); ok {
			side := func(key, marker string) []string {
				raw, _ := obj[key].(string)
				lines := strings.Split(SanitizeTerminalText(raw), "\n")
				for i := range lines {
					lines[i] = marker + lines[i]
				}
				return lines
			}
			return RequestBody{
				Label:        SanitizeInlineText(p),
				Lines:        append(side("old_string", "- "), side("new_string", "+ ")...),
				Preformatted: true,
			}
		}
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, input, "", "  "); err != nil {
		return text("Input", string(input))
	}
	return text("Input", indented.String())
}

func splitCleanLines(raw string) []string {
	all := strings.Split(SanitizeTerminalText(raw), "\n")
	for len(all) > 0 && all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	return all
}

// tailLines returns the last lines of raw and how many come before them. Only the end is cleaned: raw can be long and
// this is done on every frame while it grows.
func tailLines(raw string, maxLines int) (lines []string, hidden int) {
	const spare = 8 // for empty lines at the end, which do not count
	head := len(raw)
	for range maxLines + spare {
		if head = strings.LastIndexByte(raw[:head], '\n'); head < 0 {
			break
		}
	}
	// An escape sequence can run over several lines, so such a text can only be cleaned as a whole.
	if head > 0 && !strings.Contains(raw, "\x1b") {
		lines = splitCleanLines(raw[head+1:])
		// "\r" alone ends a line as well.
		hidden = strings.Count(raw[:head+1], "\n") + strings.Count(raw[:head+1], "\r") - strings.Count(raw[:head+1], "\r\n")
	}
	if len(lines) < maxLines {
		lines, hidden = splitCleanLines(raw), 0
	}
	if cut := len(lines) - maxLines; cut > 0 {
		lines, hidden = lines[cut:], hidden+cut
	}
	return lines, hidden
}

// FormatQueuesStrip formats pending steer, insert, and follow-up user inputs.
func FormatQueuesStrip(queues core.QueuesSnapshot, style Style) []string {
	var out []string
	for _, item := range queues.Steer {
		out = append(out, style.AttentionText("↳ steer:")+" "+SanitizeInlineText(item.Text))
	}
	for _, item := range queues.Insert {
		out = append(out, style.Blue("↳ insert:")+" "+SanitizeInlineText(item.Text))
	}
	for _, item := range queues.FollowUp {
		out = append(out, style.Blue("↳ follow-up:")+" "+SanitizeInlineText(item.Text))
	}
	if len(out) > 0 {
		out[len(out)-1] += " " + style.Dim("[Ctrl+X cancel]")
	}
	return out
}

// CompletionDisplayItem holds one item displayed in the `@file` / `/command` menu.
type CompletionDisplayItem struct {
	Label       string
	Description string
	Replacement string
}

// formatCompletionMenu renders up to 6 completion choices around selectedIndex.
func formatCompletionMenu(items []CompletionDisplayItem, selectedIndex int, style Style) []row {
	if len(items) == 0 {
		return nil
	}
	const maxVisible = 6
	clamped := max(0, min(len(items)-1, selectedIndex))
	start := keepVisible(0, clamped, clamped+1, maxVisible, len(items))
	end := min(len(items), start+maxVisible)
	out := make([]row, 0, end-start)
	for i := start; i < end; i++ {
		item := items[i]
		active := i == clamped
		prefix, bg := "  ", style.bg(colComposer)
		label := SanitizeInlineText(item.Label)
		if active {
			prefix, bg = style.Blue("› "), style.bg(colActive)
			label = style.Bold(label)
		}
		desc := ""
		if item.Description != "" {
			desc = "  " + style.Dim(SanitizeInlineText(item.Description))
		}
		out = append(out, row{text: prefix + label + desc, bg: bg, pad: 1})
	}
	return out
}

// FormatProviderModel formats a provider/model pair or "No model" when unset.
func FormatProviderModel(provider, model string) string {
	if provider == "" {
		return "No model"
	}
	if model == "" {
		return provider
	}
	return provider + " · " + model
}

const vaultLockedNotice = "Vault is locked. Run `albiagent --web` or unlock keys via CLI (`albiagent keys`)."

// FormatVaultAttention returns an actionable warning when the active provider cannot run turns.
func FormatVaultAttention(status vault.SecretsStatus, currentProvider string) string {
	if currentProvider == "" {
		if status.ConfigError != "" {
			return status.ConfigError
		}
		if status.Error != "" {
			return status.Error
		}
		if status.State == vault.StateLocked {
			for _, id := range status.ProviderOrder {
				if p := status.Providers[id]; p.Auth == types.AuthModeNone && p.Configured {
					return fmt.Sprintf("%s %s needs no key: `/model %s` uses it now.", vaultLockedNotice, id, id)
				}
			}
			return vaultLockedNotice
		}
		return "No provider configured. Run `albiagent keys set <provider>` or use `--web`."
	}
	current, hasCurrent := status.Providers[currentProvider]
	needsVault := !hasCurrent || current.Auth != types.AuthModeNone
	needed := status.Error != "" ||
		status.ConfigError != "" ||
		(hasCurrent && current.Problem != "") ||
		(needsVault && (status.State != vault.StateUnlocked || !hasCurrent || !current.Configured))
	if !needed {
		return ""
	}
	if status.ConfigError != "" {
		return status.ConfigError
	}
	if hasCurrent && current.Problem != "" {
		return current.Problem
	}
	if status.Error != "" {
		return status.Error
	}
	if status.State == vault.StateLocked {
		return vaultLockedNotice
	}
	if status.State == vault.StateUninitialized {
		return fmt.Sprintf("No %s API key configured. Run `albiagent keys set %s` or use `--web`.", currentProvider, currentProvider)
	}
	return fmt.Sprintf("No %s API key saved. Run `albiagent keys set %s` or use `--web`.", currentProvider, currentProvider)
}

// workspaceLabel says where a session works: the mode and the paths of its folders, or "none".
func workspaceLabel(mode types.WorkspaceMode, roots []types.WorkspaceRoot) string {
	if len(roots) == 0 {
		return "none"
	}
	return fmt.Sprintf("%s · %s", mode, types.ListRoots(roots))
}

// FormatContextSummary formats the `/context` diagnostic notice.
func FormatContextSummary(state *TuiChatState, secretsStatus *vault.SecretsStatus) string {
	cw := ActiveModelContextWindow(secretsStatus, state.Provider, state.Model)
	instStr := "none"
	if len(state.Instructions) > 0 {
		parts := make([]string, len(state.Instructions))
		for i, f := range state.Instructions {
			trunc := ""
			if f.Truncated {
				trunc = ", truncated"
			}
			parts[i] = fmt.Sprintf("%s (%dB%s)", f.Path, f.Bytes, trunc)
		}
		instStr = strings.Join(parts, ", ")
	}

	skillStr := "none"
	if len(state.Skills) > 0 {
		parts := make([]string, len(state.Skills))
		for i, sk := range state.Skills {
			parts[i] = sk.Name
		}
		skillStr = strings.Join(parts, ", ")
	}

	lines := []string{
		fmt.Sprintf("Provider: %s", FormatProviderModel(state.Provider, state.Model)),
		"Workspace: " + workspaceLabel(state.WorkspaceMode, state.Roots),
		fmt.Sprintf(
			"Context: %s (total in %s, out %s, cached %s)",
			FormatContextUsage(state.Context, cw),
			FormatTokens(state.Usage.Input),
			FormatTokens(state.Usage.Output),
			FormatTokens(state.Usage.CacheRead),
		),
		fmt.Sprintf("Instructions: %s", instStr),
		fmt.Sprintf("Skills: %s", skillStr),
	}
	return strings.Join(lines, "\n")
}

// FormatCheckpointsSummary formats the `/checkpoints` tree inspection notice.
func FormatCheckpointsSummary(cps []types.CheckpointInfo) string {
	if len(cps) == 0 {
		return "No checkpoints yet."
	}
	lines := make([]string, 0, len(cps)+1)
	lines = append(lines, "Checkpoints:")
	for _, cp := range cps {
		mark := " "
		if cp.Active {
			mark = "*"
		}
		snapTag := ""
		if cp.HasSnapshot {
			if cp.SnapshotPartial {
				snapTag = fmt.Sprintf(" [snap:%s,partial]", cp.SnapshotBackend)
			} else {
				snapTag = fmt.Sprintf(" [snap:%s]", cp.SnapshotBackend)
			}
		}
		tipTag := ""
		if cp.IsBranchTip {
			tipTag = " [tip]"
		}
		lines = append(lines, fmt.Sprintf("  %s %s  %s/%s%s%s  %s", mark, cp.ID, cp.Role, cp.Kind, tipTag, snapTag, cp.Preview))
	}
	return strings.Join(lines, "\n")
}

// FormatHelpText formats the `/help` slash command and keyboard shortcut guide.
func FormatHelpText() string {
	const usageWidth = 28
	lines := []string{"Slash commands (run locally, never sent to the model):"}
	for _, c := range Commands {
		usage := c.Usage
		if usage == "" {
			usage = "/" + c.Name
		}
		// A usage too long for its column gets a line of its own.
		if len(usage) > usageWidth {
			lines = append(lines, "  "+usage)
			usage = ""
		}
		lines = append(lines, fmt.Sprintf("  %-*s %s", usageWidth, usage, c.Summary))
	}
	lines = append(lines,
		"",
		"Shortcuts:",
		"  Enter                  Send (idle) / Steer (running)",
		"  Shift+Enter / Ctrl+J   Insert newline",
		"  Alt+Enter              Newline (idle) / Follow-up (running)",
		"  Tab / Shift+Tab        Accept a completion, else move to the next / previous pane",
		"  Esc                    Close, deny a waiting request, or abort the running turn",
		"  Ctrl+C                 Abort (running) / Clear input / Press twice to exit",
		"  Ctrl+X                 Cancel newest queued steer, insert, or follow-up",
		"  Ctrl+P                 Switch the model",
		"  Ctrl+T                 Timeline: checkpoints to branch from or roll back to",
		"  Ctrl+K / Ctrl+W        Sessions / Workspace (while typing: delete to the end / a word)",
		"  Ctrl+D                 Review the diff (while typing: delete forward)",
		"  PgUp / PgDn, wheel     Scroll the conversation",
		"  ?                      This list (when the box is empty)",
		"",
		"A request that needs you:",
		"  a / s / d              Allow once / Allow for this session / Deny",
		"  v / r                  View all of it / Deny and say what to change",
		"  Ctrl+Y / Ctrl+N        Allow once / Deny, while you are typing a message",
		"",
		"Panes (the focused one has a blue edge):",
		"  j k, arrows, g G       Move or scroll, first and last",
		"  /                      Search the conversation (n, N: next, previous) / Filter sessions",
		"  n, Enter, x            Sessions: new, open, delete",
		"  1-4                    Workspace tabs",
		"",
		"Diff review:",
		"  j k, ]c [c             Next and previous line, hunk",
		"  Tab, u                 Files, side by side",
		"  c, r                   Comment on a line, send the comments",
		"",
		"The mouse scrolls and focuses panes. To select text, hold Shift while dragging.",
	)
	return strings.Join(lines, "\n")
}
