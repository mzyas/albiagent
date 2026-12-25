import { createEffect, createMemo, createSignal, on, onCleanup, Show } from "solid-js";
import { formatDuration } from "../lib/format.ts";
import { createNow, createPerFrame } from "../state/clock.ts";
import {
  derivePhase,
  phaseAnnouncement,
  phaseLabel,
  type RunPhase as RunPhaseKind,
  sameMoment,
  samePhase,
} from "../state/phase.ts";
import { activity, chat, chatSession } from "../state/store.ts";
import { openPane } from "../state/ui.ts";

/**
 * A live region reads a change of its text, so the old words are cleared first and the new ones set a moment
 * later: the same words twice in a row are then read twice.
 */
const ANNOUNCE_DELAY_MS = 100;

/**
 * The line at the end of the conversation that says what the agent is doing, with the step and how long the
 * request in flight has taken. Hidden while idle. Opens the Activity tab. What a screen reader should hear of it
 * is said by a status element beside it that is always there.
 */
export function RunPhase() {
  // The memo keeps streamed text from asking for a frame per token: the phase changes a few times a step.
  const phase = createMemo(() => derivePhase(chat, activity), undefined, { equals: samePhase });
  // One reading of the phase and of the session: kept synchronous so announcements still fire in background tabs
  // and never coalesce past a session switch; the line itself is paced to animation frames below.
  const moment = createMemo(
    () => ({ ...phase(), session: chatSession(), ready: chat.ready, canRetry: chat.canRetry }),
    undefined,
    { equals: sameMoment },
  );
  const view = createPerFrame(moment, sameMoment);
  const busy = () => view().phase !== "idle";
  const now = createNow(() => view().since !== undefined);
  const label = createMemo(() => phaseLabel(view().phase, view().ready));
  const elapsed = () => {
    const since = view().since;
    return since === undefined ? undefined : Math.max(0, now() - since);
  };

  const [said, setSaid] = createSignal("");
  let sayTimer: ReturnType<typeof setTimeout> | undefined;
  /** The phase a queued announcement belongs to, or null for "Reconnected" (valid across any connected phase). */
  let sayPhase: RunPhaseKind | null | undefined;
  createEffect(
    on(moment, (next, prev) => {
      const words = phaseAnnouncement(prev, next);
      if (words === undefined) {
        if (
          sayTimer !== undefined &&
          (!next.ready || (prev && prev.session !== next.session) || (sayPhase != null && next.phase !== sayPhase))
        ) {
          clearTimeout(sayTimer);
          sayTimer = undefined;
          sayPhase = undefined;
        }
        return;
      }
      clearTimeout(sayTimer);
      setSaid("");
      sayPhase = prev?.phase === "disconnected" && next.phase !== "approval" ? null : next.phase;
      sayTimer = setTimeout(() => {
        sayTimer = undefined;
        sayPhase = undefined;
        setSaid(words);
      }, ANNOUNCE_DELAY_MS);
    }),
  );
  onCleanup(() => clearTimeout(sayTimer));

  return (
    <>
      <Show when={busy()}>
        {/* The line takes the column's place in the dock; only the words in it are the button. */}
        <div class="run-phase-line">
          <button
            type="button"
            class="run-phase"
            data-phase={view().phase}
            title={`${label()}: open the Activity tab for every request`}
            onClick={() => openPane("activity")}
          >
            <span class="run-phase-dot" aria-hidden="true" />
            {/* Keyed: a new label is a new element, so its entrance plays on every change of phase. */}
            <Show when={label()} keyed>
              {(text) => <span class="run-phase-label">{text}</span>}
            </Show>
            <Show when={view().step !== undefined}>
              <span class="run-phase-step">step {(view().step ?? 0) + 1}</span>
            </Show>
            <Show when={elapsed() !== undefined}>
              <span class="run-phase-time" aria-hidden="true">
                {formatDuration(elapsed() ?? 0)}
              </span>
            </Show>
          </button>
        </div>
      </Show>
      <span class="visually-hidden" role="status">
        {said()}
      </span>
    </>
  );
}
