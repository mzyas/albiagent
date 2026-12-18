import { createMemo, Show } from "solid-js";
import { formatDuration } from "../lib/format.ts";
import { createNow, createPerFrame } from "../state/clock.ts";
import { derivePhase, phaseLabel, samePhase } from "../state/phase.ts";
import { activity, chat } from "../state/store.ts";
import { openPane } from "../state/ui.ts";

/**
 * The top bar's word for what the agent is doing, with the step and how long the request in flight has taken.
 * Hidden while idle. Opens the Activity tab.
 */
export function RunPhase() {
  const view = createPerFrame(
    createMemo(() => derivePhase(chat, activity), undefined, { equals: samePhase }),
    samePhase,
  );
  const busy = () => view().phase !== "idle";
  const now = createNow(() => view().since !== undefined);
  const label = createMemo(() => phaseLabel(view().phase, chat.ready));
  const elapsed = () => {
    const since = view().since;
    return since === undefined ? undefined : Math.max(0, now() - since);
  };

  return (
    <Show when={busy()}>
      <button
        type="button"
        class="run-phase"
        data-phase={view().phase}
        title="What the agent is doing. Open the Activity tab for every request."
        onClick={() => openPane("activity")}
      >
        <span class="run-phase-dot" aria-hidden="true" />
        <Show when={view().step !== undefined}>
          <span class="run-phase-step">Step {(view().step ?? 0) + 1}</span>
        </Show>
        {/* Keyed: a new label is a new element, so its entrance plays on every change of phase. */}
        <Show when={label()} keyed>
          {(text) => (
            <span class="run-phase-label" role="status">
              {text}
            </span>
          )}
        </Show>
        <Show when={elapsed() !== undefined}>
          <span class="run-phase-time" aria-hidden="true">
            {formatDuration(elapsed() ?? 0)}
          </span>
        </Show>
      </button>
    </Show>
  );
}
