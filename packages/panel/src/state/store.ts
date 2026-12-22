import { batch, createSignal } from "solid-js";
import { createStore, produce, reconcile, unwrap } from "solid-js/store";
import type { ServerEvent } from "../protocol.ts";
import { applyActivity, createActivityState } from "./activity.ts";
import { applyEvent, createChatState } from "./chat.ts";
import { markHistory } from "./entrance.ts";

export const [chat, setChat] = createStore(createChatState());
/** The model requests of the session shown (`activity.ts`). It outlives compactions, not a change of session. */
export const [activity, setActivity] = createStore(createActivityState());
/** Which session `chat` and `activity` currently belong to (empty before the first connect). */
export const [chatSession, setChatSession] = createSignal("");

/** Back to a page that has heard nothing yet: another session is about to be shown. */
export function resetChat(session = ""): void {
  batch(() => {
    setChatSession(session);
    setChat(reconcile(createChatState()));
    setActivity(reconcile(createActivityState()));
  });
}

export function dispatch(ev: ServerEvent): void {
  dispatchBatch([ev]);
}

export function dispatchBatch(events: readonly ServerEvent[]): void {
  if (events.length === 0) return;
  // One update for both stores: between two separate writes the run phase would be derived from a chat that has
  // seen a request end and a request list that has not, and flash a phase that never was.
  batch(() => {
    setChat(
      produce((s) => {
        for (const ev of events) {
          applyEvent(s, ev);
          // Marked here, before a row exists for any of them; what later events add still slides in.
          if (ev.type === "snapshot" || ev.type === "history_reset") markHistory(unwrap(s.items));
        }
      }),
    );
    setActivity(
      produce((s) => {
        for (const ev of events) applyActivity(s, ev);
      }),
    );
  });
}

/** A line of the panel's own, e.g. the answer to a slash command. It is not in the kernel's log. */
export function pushLocalNotice(text: string): void {
  setChat(
    produce((s) => {
      s.items.push({ kind: "notice", text });
    }),
  );
}

/** An error that did not come from the kernel, e.g. a rejected command. */
export function pushLocalError(text: string): void {
  setChat(
    produce((s) => {
      s.items.push({ kind: "error", text });
    }),
  );
}
