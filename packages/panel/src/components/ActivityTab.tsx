import { createMemo, createSignal, For, onMount, Show } from "solid-js";
import { formatDuration, formatTokens } from "../lib/format.ts";
import { inFlight, type RequestRecord, totals } from "../state/activity.ts";
import { createNow, createPerFrame } from "../state/clock.ts";
import { derivePhase, phaseLabel, samePhase } from "../state/phase.ts";
import { activity, chat } from "../state/store.ts";
import { ContextStack } from "./ContextStack.tsx";

/** Rows in the request list; older ones are still in the totals. */
const SHOWN = 60;

interface Timing {
  totalMs: number;
  /** Until the first token, or the whole request when nothing streamed. */
  waitMs: number;
}

function timingOf(r: RequestRecord, now: number): Timing {
  if (r.end) {
    const totalMs = r.end.durationMs;
    return { totalMs, waitMs: Math.min(r.end.firstTokenMs ?? totalMs, totalMs) };
  }
  const totalMs = Math.max(0, now - r.startedAt);
  const waitMs = r.firstSeenAt === undefined ? totalMs : Math.min(Math.max(0, r.firstSeenAt - r.startedAt), totalMs);
  return { totalMs, waitMs };
}

function requestTitle(r: RequestRecord): string {
  const lines = [`${r.provider} · ${r.model}`];
  const end = r.end;
  if (!end) {
    lines.push("In flight");
    return lines.join("\n");
  }
  lines.push(
    end.outcome === "ok"
      ? `Done in ${formatDuration(end.durationMs)}`
      : `${end.outcome} after ${formatDuration(end.durationMs)}`,
  );
  if (end.firstTokenMs !== undefined) lines.push(`First token after ${formatDuration(end.firstTokenMs)}`);
  if (end.usage) {
    const cached = end.usage.cacheReadTokens ?? 0;
    lines.push(
      `Sent ${formatTokens(end.usage.inputTokens + cached)}${cached > 0 ? ` (${formatTokens(cached)} from cache)` : ""}, received ${formatTokens(end.usage.outputTokens)}`,
    );
  }
  if (end.stopReason) lines.push(`Stopped: ${end.stopReason}`);
  return lines.join("\n");
}

function RequestRow(props: { r: RequestRecord; now: number; scaleMs: number; enter: boolean }) {
  // Read once: whether this row slides in is decided when it is created, not every time `enter` changes.
  const enter = props.enter;
  const t = () => timingOf(props.r, props.now);
  const pct = (ms: number) => `${Math.min(100, (ms / props.scaleMs) * 100)}%`;
  return (
    <li
      class="req"
      data-outcome={props.r.end?.outcome ?? "live"}
      data-purpose={props.r.purpose}
      data-turn-start={props.r.step === 0 ? "true" : undefined}
      data-enter={enter ? "true" : undefined}
      title={requestTitle(props.r)}
    >
      <span class="req-label">{props.r.purpose === "summary" ? "Summary" : `Step ${(props.r.step ?? 0) + 1}`}</span>
      <span class="req-track" aria-hidden="true">
        <span class="req-wait" style={{ width: pct(t().waitMs) }} />
        <span class="req-stream" style={{ width: pct(t().totalMs - t().waitMs) }} />
      </span>
      <span class="req-time">{formatDuration(t().totalMs)}</span>
      <span class="req-out">
        {props.r.end?.usage ? `${formatTokens(props.r.end.usage.outputTokens)} out` : (props.r.end?.outcome ?? "")}
      </span>
    </li>
  );
}

/** Every request the session sent the model: what is in flight now, how long each took, and what the next carries. */
export function ActivityTab() {
  const view = createPerFrame(
    createMemo(() => derivePhase(chat, activity), undefined, { equals: samePhase }),
    samePhase,
  );
  const open = () => inFlight(activity);
  const now = createNow(() => open() !== undefined);
  const rows = createMemo(() => activity.requests.slice(-SHOWN).reverse());
  const sum = createMemo(() => totals(activity.requests));
  const scaleMs = () => {
    let max = 1000;
    for (const r of rows()) max = Math.max(max, timingOf(r, now()).totalMs);
    return max;
  };
  // Rows that are there when the tab opens are history: only the ones that arrive after it slide in.
  const [settled, setSettled] = createSignal(false);
  onMount(() => requestAnimationFrame(() => setSettled(true)));

  return (
    <div class="context activity">
      <section>
        <h3>Now</h3>
        <div class="activity-now" data-phase={view().phase}>
          <span class="run-phase-dot" aria-hidden="true" />
          <strong>{view().phase === "idle" ? "Idle" : phaseLabel(view().phase, chat.ready)}</strong>
          <Show when={view().step !== undefined && view().phase !== "idle"}>
            <span class="muted">Step {(view().step ?? 0) + 1}</span>
          </Show>
          <Show when={open()}>
            {(r) => (
              <span class="muted activity-now-model">
                {r().model} · {formatDuration(Math.max(0, now() - r().startedAt))}
              </span>
            )}
          </Show>
        </div>
      </section>

      <section>
        <h3>Next request carries</h3>
        <ContextStack compact />
      </section>

      <section>
        <h3>Requests</h3>
        <Show when={activity.requests.length > 0} fallback={<p class="muted">No request to the model yet.</p>}>
          <dl class="stats">
            <dt>Requests</dt>
            <dd>
              {sum().requests}
              <Show when={sum().failed > 0}>
                <span class="warn"> · {sum().failed} failed</span>
              </Show>
            </dd>
            <dt>Time with the model</dt>
            <dd>{formatDuration(sum().totalMs)}</dd>
            <Show when={sum().meanFirstTokenMs}>
              {(ms) => (
                <>
                  <dt>First token, on average</dt>
                  <dd>{formatDuration(ms())}</dd>
                </>
              )}
            </Show>
            <dt>Sent / received</dt>
            <dd>
              {formatTokens(sum().input + sum().cacheRead)} / {formatTokens(sum().output)}
            </dd>
            <Show when={sum().cacheHitRatio !== undefined}>
              <dt>Read from cache</dt>
              <dd>{Math.round((sum().cacheHitRatio ?? 0) * 100)}%</dd>
            </Show>
          </dl>
          <div class="req-legend" aria-hidden="true">
            <span>
              <i class="req-wait" /> waiting for the first token
            </span>
            <span>
              <i class="req-stream" /> streaming
            </span>
          </div>
          <ol class="req-list" aria-label="Requests to the model, newest first">
            <For each={rows()}>{(r) => <RequestRow r={r} now={now()} scaleMs={scaleMs()} enter={settled()} />}</For>
          </ol>
          <p class="muted">Newest first. A line marks the start of a turn. Hover a row for its tokens.</p>
        </Show>
      </section>
    </div>
  );
}
