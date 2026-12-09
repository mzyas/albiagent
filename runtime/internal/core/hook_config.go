package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ExternalHookEvent identifies a lifecycle hook point declared in hooks.json.
type ExternalHookEvent string

const (
	HookEventBeforeTurn     ExternalHookEvent = "before_turn"
	HookEventAfterTurn      ExternalHookEvent = "after_turn"
	HookEventBeforeToolCall ExternalHookEvent = "before_tool_call"
	HookEventAfterToolCall  ExternalHookEvent = "after_tool_call"
	HookEventBeforeFork     ExternalHookEvent = "before_fork"
	HookEventAfterFork      ExternalHookEvent = "after_fork"
	HookEventBeforeRollback ExternalHookEvent = "before_rollback"
	HookEventAfterRollback  ExternalHookEvent = "after_rollback"
)

func isValidExternalHookEvent(ev ExternalHookEvent) bool {
	switch ev {
	case HookEventBeforeTurn,
		HookEventAfterTurn,
		HookEventBeforeToolCall,
		HookEventAfterToolCall,
		HookEventBeforeFork,
		HookEventAfterFork,
		HookEventBeforeRollback,
		HookEventAfterRollback:
		return true
	default:
		return false
	}
}

// ExternalHookRule defines one declarative hook entry in hooks.json.
type ExternalHookRule struct {
	ID        string            `json:"id"`
	Event     ExternalHookEvent `json:"event"`
	MatchTool string            `json:"matchTool,omitempty"`
	Command   []string          `json:"command"`
	TimeoutMs int               `json:"timeoutMs,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
}

// IsEnabled reports whether the rule is active (defaults to true when omitted).
func (r ExternalHookRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// ExternalHooksConfig models `<configDir>/hooks.json` for external orchestration hook extensions.
type ExternalHooksConfig struct {
	Version int                `json:"version"`
	Hooks   []ExternalHookRule `json:"hooks"`
}

// ExternalHookAdapter compiles validated declarative hook rules into in-process Plugins.
// By default no adapter executes external shell commands unless explicitly wired by the host.
type ExternalHookAdapter interface {
	BuildPlugin(rule ExternalHookRule) (Plugin, error)
}

// ParseExternalHooksConfig decodes and validates a hooks.json payload.
func ParseExternalHooksConfig(data []byte) (ExternalHooksConfig, error) {
	var cfg ExternalHooksConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return ExternalHooksConfig{}, fmt.Errorf("invalid hooks config JSON: %w", err)
	}
	if cfg.Version != 1 {
		return ExternalHooksConfig{}, fmt.Errorf("unsupported hooks config version %d (expected 1)", cfg.Version)
	}
	seenID := make(map[string]struct{}, len(cfg.Hooks))
	for i, r := range cfg.Hooks {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			return ExternalHooksConfig{}, fmt.Errorf("hooks[%d]: id is required", i)
		}
		if _, dup := seenID[id]; dup {
			return ExternalHooksConfig{}, fmt.Errorf("duplicate hook id %q", id)
		}
		seenID[id] = struct{}{}
		if !isValidExternalHookEvent(r.Event) {
			return ExternalHooksConfig{}, fmt.Errorf("hooks[%d] (%s): unsupported event %q", i, id, r.Event)
		}
		if len(r.Command) == 0 || strings.TrimSpace(r.Command[0]) == "" {
			return ExternalHooksConfig{}, fmt.Errorf("hooks[%d] (%s): non-empty command is required", i, id)
		}
		if r.TimeoutMs < 0 {
			return ExternalHooksConfig{}, fmt.Errorf("hooks[%d] (%s): timeoutMs must be non-negative", i, id)
		}
	}
	return cfg, nil
}

// LoadExternalHooksConfig reads and validates a hooks.json file if present.
// Missing files return an empty v1 config and nil error.
func LoadExternalHooksConfig(path string) (ExternalHooksConfig, error) {
	if strings.TrimSpace(path) == "" {
		return ExternalHooksConfig{Version: 1}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ExternalHooksConfig{Version: 1}, nil
		}
		return ExternalHooksConfig{}, err
	}
	return ParseExternalHooksConfig(data)
}
