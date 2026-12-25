import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { toJson } from "../lib/format.ts";
import { editCounts, groupSummary, toolSummary } from "../lib/tools.ts";
import type { ToolCall } from "../state/chat.ts";
import { chat } from "../state/store.ts";
import { Disclosure } from "../ui/index.ts";

type Phase = "waiting" | "running" | "done" | "failed";

function phaseOf(call: ToolCall): Phase {
  if (call.result) return call.result.isError ? "failed" : "done";
  return chat.pending.some((p) => p.id === call.id) ? "waiting" : "running";
}

const PHASE_LABEL: Record<Phase, string> = {
  waiting: "waiting",
  running: "running",
  done: "done",
  failed: "failed",
};

function phaseLabel(call: ToolCall, phase: Phase): string {
  if (phase !== "running" || !call.live) return PHASE_LABEL[phase];
  const parts: string[] = [];
  if (call.live.status) parts.push(call.live.status);
  if (call.live.progress !== undefined) {
    const pct = call.live.progress <= 1 ? Math.round(call.live.progress * 100) : Math.round(call.live.progress);
    parts.push(`${pct}%`);
  }
  return parts.length > 0 ? `running · ${parts.join(" · ")}` : PHASE_LABEL.running;
}

/** How long the "just finished" mark stays on a row: as long as its animation. */
const SETTLED_MS = 900;

/** A finished call needs no word: a tick, which a screen reader hears as "done". */
function Done() {
  return (
    <>
      <span aria-hidden="true">✓</span>
      <span class="visually-hidden">done</span>
    </>
  );
}

function ToolRow(props: { call: ToolCall }) {
  const phase = createMemo(() => phaseOf(props.call));
  // A row that finishes while it is on screen gets a moment of feedback. Rows that mount already finished
  // (history, or scrolled back into view) do not: nothing came before their first phase. Not `on` with `defer`,
  // which does not remember the phase it skipped: a call that runs and finishes would look like a first one.
  const [settled, setSettled] = createSignal<"done" | "failed" | undefined>();
  createEffect<Phase>((before) => {
    const now = phase();
    if ((before === "running" || before === "waiting") && (now === "done" || now === "failed")) {
      setSettled(now);
      const timer = setTimeout(() => setSettled(undefined), SETTLED_MS);
      onCleanup(() => clearTimeout(timer));
    }
    return now;
  });
  const counts = createMemo(() => editCounts(props.call.name, props.call.input));
  return (
    <Disclosure
      variant="card"
      class={props.call.risk === "read" ? "tool tool-read" : "tool"}
      data-phase={phase()}
      data-settled={settled()}
      unmountOnClose
      bodyClass="tool-body"
      summary={
        <>
          <span class="tool-name">{props.call.name}</span>
          <span class="tool-arg">{toolSummary(props.call.input)}</span>
          <Show when={phase() !== "failed" ? counts() : undefined}>
            {(c) => (
              <span class="tool-counts">
                <span class="plus">+{c().added}</span> <span class="minus">−{c().removed}</span>
              </span>
            )}
          </Show>
          <span class="tool-phase">
            <Show when={phase() === "done"} fallback={phaseLabel(props.call, phase())}>
              <Done />
            </Show>
          </span>
        </>
      }
    >
      <div class="label">Input</div>
      <pre>{toJson(props.call.input)}</pre>
      <Show
        when={!props.call.result && (props.call.live?.text || props.call.live?.status) ? props.call.live : undefined}
      >
        {(live) => (
          <>
            <div class="label">Live output</div>
            <pre>{live().text || live().status}</pre>
          </>
        )}
      </Show>
      <Show when={props.call.result}>
        {(r) => (
          <>
            <div class="label">{r().isError ? "Error" : "Result"}</div>
            <pre>{r().content}</pre>
          </>
        )}
      </Show>
    </Disclosure>
  );
}

/** A block of tool calls: one call is a row; several read-only calls fold into one line. */
export function ToolRun(props: { calls: ToolCall[] }) {
  const failed = createMemo(() => props.calls.filter((c) => c.result?.isError).length);
  const active = createMemo(() => props.calls.filter((c) => !c.result).length);
  const folded = createMemo(() => groupSummary(props.calls));
  const phase = (): Phase => (failed() > 0 ? "failed" : active() > 0 ? "running" : "done");
  return (
    <Show when={props.calls.length > 1} fallback={<ToolRow call={props.calls[0] as ToolCall} />}>
      <Disclosure
        variant="card"
        class="tool-group"
        unmountOnClose
        bodyClass="tool-group-body"
        summary={
          <>
            <span class="tool-name">{folded().title}</span>
            <span class="tool-arg">{folded().detail}</span>
            <span class="tool-phase" data-phase={phase()}>
              <Show when={phase() === "done"} fallback={phase() === "failed" ? `${failed()} failed` : "running"}>
                <Done />
              </Show>
            </span>
          </>
        }
      >
        <For each={props.calls}>{(call) => <ToolRow call={call} />}</For>
      </Disclosure>
    </Show>
  );
}
