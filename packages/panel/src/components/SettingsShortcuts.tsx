import { For } from "solid-js";
import { COMMANDS } from "../lib/commands.ts";
import { Kbd } from "../ui/index.ts";

const COMPOSER_SHORTCUTS: readonly { keys: string; desc: string }[] = [
  { keys: "Enter", desc: "Send; while a turn runs, Queue or Insert as chosen beside the send button" },
  { keys: "Ctrl/Cmd + Enter", desc: "While a turn runs, send the other way once" },
  { keys: "Shift + Enter", desc: "Insert a new line" },
  { keys: "@", desc: "Search and reference workspace files" },
  { keys: "/", desc: "Open slash command menu" },
  { keys: "Esc", desc: "Close a menu or dialog; in the message box, stop the turn; elsewhere, deny the approval" },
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
