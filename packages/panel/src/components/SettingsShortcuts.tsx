import { For } from "solid-js";
import { COMMANDS } from "../lib/commands.ts";
import { Kbd } from "../ui/index.ts";

const COMPOSER_SHORTCUTS: readonly { keys: string; desc: string }[] = [
  { keys: "Enter", desc: "Send message (idle) or Steer at next step (running)" },
  { keys: "Ctrl/Cmd + Enter", desc: "Insert guidance mid-turn without skipping tools" },
  { keys: "Alt + Enter", desc: "Queue follow-up message after the current turn" },
  { keys: "Shift + Enter", desc: "Insert a new line" },
  { keys: "@", desc: "Search and reference workspace files" },
  { keys: "/", desc: "Open slash command menu" },
  { keys: "Esc", desc: "Close active dialog/popover or deny pending approval" },
];

export function SettingsShortcuts() {
  return (
    <div class="stack settings-stack">
      <div class="stack">
        <div class="field-label">Composer & Navigation</div>
        <div class="shortcut-list">
          <For each={COMPOSER_SHORTCUTS}>
            {(item) => (
              <div class="shortcut-row">
                <span class="muted">{item.desc}</span>
                <Kbd>{item.keys}</Kbd>
              </div>
            )}
          </For>
        </div>
      </div>

      <div class="stack">
        <div class="field-label">Slash Commands</div>
        <div class="shortcut-list">
          <For each={COMMANDS}>
            {(cmd) => (
              <div class="shortcut-row">
                <span class="shortcut-cmd">{cmd.usage ?? `/${cmd.name}`}</span>
                <span class="muted">{cmd.summary}</span>
              </div>
            )}
          </For>
        </div>
      </div>
    </div>
  );
}
