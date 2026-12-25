// What the message box does with Enter, Escape and its one button. While a turn runs a message either waits
// for the turn to end or goes in at the next step: the user picks which is the usual way.
import type { QueueKind } from "../wire.ts";

export type SendMode = Extract<QueueKind, "insert" | "follow_up">;

/** `message` starts a turn; `none` is a key that is taken from the box and does nothing. */
export type ComposerAction = "message" | SendMode | "stop" | "none";

export interface KeyPress {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  shiftKey: boolean;
}

export function parseSendMode(raw: string | null): SendMode {
  return raw === "insert" ? "insert" : "follow_up";
}

export function otherMode(mode: SendMode): SendMode {
  return mode === "insert" ? "follow_up" : "insert";
}

export function mainButton(running: boolean, hasText: boolean): "send" | "stop" {
  return running && !hasText ? "stop" : "send";
}

/** What a key pressed in the message box does, or null to leave it to the box. */
export function keyAction(e: KeyPress, running: boolean, hasText: boolean, usual: SendMode): ComposerAction | null {
  if (e.key === "Escape") return running ? "stop" : null;
  if (e.key !== "Enter" || e.shiftKey) return null;
  // Enter never stops: stopping clears the queue, and a second press would lose the message just queued.
  if (!hasText) return "none";
  if (!running) return "message";
  return e.ctrlKey || e.metaKey ? otherMode(usual) : usual;
}

/**
 * Moves a queued follow-up to the next step. It is inserted only if the kernel really removed the queued one:
 * the kernel may have started it already, and sending it again would run it twice.
 */
export async function insertNow(
  item: { id: string; text: string },
  kernel: {
    cancel: (id: string) => Promise<boolean>;
    insert: (text: string) => Promise<boolean>;
    restore: (text: string) => void;
  },
): Promise<void> {
  if (!(await kernel.cancel(item.id))) return;
  if (!(await kernel.insert(item.text))) kernel.restore(item.text);
}
