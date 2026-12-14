import { createMemo, For, onCleanup, onMount, Show } from "solid-js";
import { CONTEXT_PART_LABEL, contextBar, isFixedPart } from "../lib/context.ts";
import { formatTokens } from "../lib/format.ts";
import { contextBreakdown, watchContextBreakdown } from "../state/contextBreakdown.ts";
import { dataOf, errorOf } from "../state/workspace.ts";

/**
 * What the next request to the model is made of, as one stacked bar: the system prompt and tool definitions it
 * always carries, then the conversation. The full width is the model's window when that is known, with a mark
 * where automatic compaction starts. `compact` leaves out the legend.
 */
export function ContextStack(props: { compact?: boolean }) {
  onMount(() => onCleanup(watchContextBreakdown()));
  const data = () => dataOf(contextBreakdown());
  const bar = createMemo(() => {
    const d = data();
    return d ? contextBar(d) : undefined;
  });

  const summary = () => {
    const d = data();
    const b = bar();
    if (!d || !b) return "";
    const used = formatTokens(d.estimated);
    const parts = [b.ofWindow ? `${used} of ${formatTokens(d.window)} (${Math.round(b.usedPercent ?? 0)}%)` : used];
    if (d.trigger > 0) parts.push(`compacts at ${formatTokens(d.trigger)}`);
    return parts.join(" · ");
  };

  return (
    <div class="ctx-stack" data-compact={props.compact ? "true" : undefined}>
      <Show
        when={bar()}
        fallback={
          <p class="muted">{errorOf(contextBreakdown()) ? "Could not read the context." : "Reading the context…"}</p>
        }
      >
        {(b) => (
          <>
            <div
              class="ctx-bar"
              role="img"
              aria-label={`Context: ${summary()}`}
              data-window={b().ofWindow ? "true" : undefined}
            >
              <For each={b().segments}>
                {(seg) => (
                  <span
                    class="ctx-seg"
                    data-key={seg.key}
                    style={{ width: `${seg.percent}%` }}
                    title={`${CONTEXT_PART_LABEL[seg.key]}: ${formatTokens(seg.tokens)}`}
                  />
                )}
              </For>
              <Show when={b().triggerPercent}>
                {(at) => (
                  <span class="ctx-trigger" style={{ left: `${at()}%` }} title="Automatic compaction starts here" />
                )}
              </Show>
            </div>
            <p class="ctx-summary">
              {summary()}
              <Show when={!b().ofWindow}>
                <span class="muted"> · window not configured</span>
              </Show>
            </p>
            <Show when={!props.compact}>
              <ul class="ctx-legend">
                <For each={b().segments}>
                  {(seg) => (
                    <li data-fixed={isFixedPart(seg.key) ? "true" : undefined}>
                      <span class="ctx-swatch" data-key={seg.key} aria-hidden="true" />
                      <span class="ctx-name">{CONTEXT_PART_LABEL[seg.key]}</span>
                      <Show when={seg.count}>{(n) => <span class="muted">×{n()}</span>}</Show>
                      <span class="ctx-tokens">{formatTokens(seg.tokens)}</span>
                    </li>
                  )}
                </For>
              </ul>
              <Show when={(data()?.reported ?? 0) > 0}>
                <p class="muted">
                  The model counted {formatTokens(data()?.reported ?? 0)} on the last request. The bar is an estimate.
                </p>
              </Show>
            </Show>
          </>
        )}
      </Show>
    </div>
  );
}
