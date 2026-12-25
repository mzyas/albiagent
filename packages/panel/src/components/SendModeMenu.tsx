import { createSignal, For } from "solid-js";
import type { SendMode } from "../lib/send.ts";
import { sendMode, setSendMode } from "../state/ui.ts";
import { Button, Popover } from "../ui/index.ts";

export const SEND_MODES: Record<SendMode, { label: string; desc: string; placeholder: string }> = {
  follow_up: { label: "Queue", desc: "Send after this turn finishes", placeholder: "Queue a follow-up…" },
  insert: {
    label: "Insert",
    desc: "Add at the next step; running tools finish",
    placeholder: "Insert at the next step…",
  },
};

const MODES: readonly SendMode[] = ["follow_up", "insert"];

/** The preset next to the send button: what Enter does with a message typed while a turn runs. */
export function SendModeMenu(props: { onPick: () => void }) {
  const [open, setOpen] = createSignal(false);
  return (
    <Popover
      open={open()}
      onOpenChange={setOpen}
      side="top"
      align="end"
      label="How to send while a turn runs"
      class="send-mode-panel"
      trigger={(triggerProps) => (
        <Button
          {...triggerProps}
          variant="surface"
          size="sm"
          class="send-mode-chip"
          title="How Enter sends while a turn runs"
        >
          {SEND_MODES[sendMode()].label} ▾
        </Button>
      )}
    >
      <For each={MODES}>
        {(mode) => (
          <Button
            variant="ghost"
            class="send-mode-option"
            aria-pressed={sendMode() === mode}
            onClick={() => {
              setSendMode(mode);
              setOpen(false);
              props.onPick();
            }}
          >
            <span class="send-mode-name">{SEND_MODES[mode].label}</span>
            <span class="send-mode-desc">{SEND_MODES[mode].desc}</span>
            <span class="send-mode-check" aria-hidden="true">
              {sendMode() === mode ? "✓" : ""}
            </span>
          </Button>
        )}
      </For>
      <p class="send-mode-hint">Ctrl/Cmd+Enter sends the other way, once</p>
    </Popover>
  );
}
