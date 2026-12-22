import { createEffect, createMemo, createSignal, on, onCleanup, Show } from "solid-js";
import { formatDuration } from "../lib/format.ts";
import { createNow, createPerFrame } from "../state/clock.ts";
import { derivePhase, phaseAnnouncement, phaseLabel, sameMoment, samePhase } from "../state/phase.ts";
import { activity, chat } from "../state/store.ts";
import { openPane } from "../state/ui.ts";

/**
 * A live region reads a change of its text, so the old words are cleared first and the new ones set a moment
 * later: the same words twice in a row are then read twice.
 */
const ANNOUNCE_DELAY_MS = 100;

/**
 * The top bar's word for what the agent is doing, with the step and how long the request in flight has taken.
 * Hidden while idle. Opens the Activity tab. What a screen reader should hear of it is said by a status element
 * beside it that is always there.
 */
export function RunPhase() {
  // The memo keeps streamed text from asking for a frame per token: the phase changes a few times a step.
  const phase = createMemo(() => derivePhase(chat, activity), undefined, { equals: samePhase });
  // One frame's reading of the phase and of the session: switching sessions clears the chat at once, and a phase
  // read on its own would follow a frame later and be taken for a reconnect.
  const view = createPerFrame(() => ({ ...phase(), ready: chat.ready, canRetry: chat.canRetry }), sameMoment);
  const busy = () => view().phase !== "idle";
  const now = createNow(() => view().since !== undefined);
  const label = createMemo(() => phaseLabel(view().phase, view().ready));
  const elapsed = () => {
    const since = view().since;
    return since === undefined ? undefined : Math.max(0, now() - since);
  };

  const [said, setSaid] = createSignal("");
  let sayTimer: ReturnType<typeof setTimeout> | undefined;
  createEffect(
    on(view, (next, prev) => {
      const words = phaseAnnouncement(prev, next);
      if (words === undefined) return;
      clearTimeout(sayTimer);
      setSaid("");
      sayTimer = setTimeout(() => setSaid(words), ANNOUNCE_DELAY_MS);
    }),
  );
  onCleanup(() => clearTimeout(sayTimer));

  return (
    <>
      <Show when={busy()}>
        <button
          type="button"
          class="run-phase"
          data-phase={view().phase}
          title={`${label()}: open the Activity tab for every request`}
          onClick={() => openPane("activity")}
        >
          <span class="run-phase-dot" aria-hidden="true" />
          <Show when={view().step !== undefined}>
            <span class="run-phase-step">Step {(view().step ?? 0) + 1}</span>
          </Show>
          {/* Keyed: a new label is a new element, so its entrance plays on every change of phase. */}
          <Show when={label()} keyed>
            {(text) => <span class="run-phase-label">{text}</span>}
          </Show>
          <Show when={elapsed() !== undefined}>
            <span class="run-phase-time" aria-hidden="true">
              {formatDuration(elapsed() ?? 0)}
            </span>
          </Show>
        </button>
      </Show>
      <span class="visually-hidden" role="status">
        {said()}
      </span>
    </>
  );
}
