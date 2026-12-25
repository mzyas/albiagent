// What the agent is doing right now, in one word: the status line under the conversation. No DOM, no Solid.
//
// `phaseInput` reads the facts out of the chat and activity state; `pickPhase` decides which of them the user
// should be told about when several hold at once (a tool waits for approval while another runs, a summary
// request is in flight during a turn, the stream drops mid-answer). `phaseAnnouncement` decides which changes of
// phase are said to a screen reader.

import type { ApprovalRequest } from "../protocol.ts";
import { type ActivityState, inFlight, type RequestRecord } from "./activity.ts";
import type { Item } from "./chat.ts";

export type RunPhase =
  /** Nothing is happening. */
  | "idle"
  /** The page lost its event stream (it reconnects by itself). */
  | "disconnected"
  /** A tool call waits for the user to allow or deny it. */
  | "approval"
  /** A summary request for a compaction is in flight. */
  | "compacting"
  /** One or more tool calls are running. */
  | "tools"
  /** The model is streaming its reasoning. */
  | "thinking"
  /** The model is writing its answer: text, which streams, or a tool call, which shows once it is complete. */
  | "writing"
  /** A request to the model is out and it has not begun to answer. */
  | "waiting";

/** The facts a phase is picked from. */
export interface PhaseInput {
  /** The event stream is open. */
  connected: boolean;
  /** The first snapshot has arrived (before it, a closed stream is still "connecting", not "disconnected"). */
  ready: boolean;
  status: "idle" | "running";
  /** Tool calls waiting for an answer. */
  approvals: number;
  /** Tool calls of the current turn that have no result and are not waiting for approval. */
  runningTools: number;
  /** The request to the model that is still out, if any, and whether the model has begun to answer it. */
  request?: { purpose: RequestRecord["purpose"]; answering: boolean };
  /** What the assistant message being streamed has so far, if one is. */
  live?: { text: boolean; reasoning: boolean };
}

/** What the indicator shows: the phase, plus the step and when the current request began, when known. */
export interface PhaseView {
  phase: RunPhase;
  /** From 0, as the kernel counts. */
  step?: number;
  /** Unix ms when the request in flight was sent. */
  since?: number;
}

export interface PhaseSource {
  connected: boolean;
  ready: boolean;
  status: "idle" | "running";
  items: readonly Item[];
  pending: readonly ApprovalRequest[];
}

/** Reads the facts out of the chat and activity state. */
export function phaseInput(chat: PhaseSource, activity: ActivityState): PhaseInput {
  const pendingIds = new Set(chat.pending.map((p) => p.id));
  let runningTools = 0;
  let live: PhaseInput["live"];
  for (let i = chat.items.length - 1; i >= 0; i--) {
    const it = chat.items[i];
    if (!it || it.kind === "user") break; // the current turn starts at the last user message
    if (it.kind === "assistant" && it.live && i === chat.items.length - 1) {
      live = { text: it.text !== "", reasoning: it.reasoning !== "" };
    } else if (it.kind === "tools") {
      for (const c of it.calls) if (!c.result && !pendingIds.has(c.id)) runningTools++;
    }
  }
  const open = inFlight(activity);
  return {
    connected: chat.connected,
    ready: chat.ready,
    status: chat.status,
    approvals: chat.pending.length,
    runningTools,
    ...(open ? { request: { purpose: open.purpose, answering: open.firstTokenMs !== undefined } } : {}),
    ...(live ? { live } : {}),
  };
}

/**
 * Picks the one phase the indicator shows when several facts hold at once. The order, first match wins:
 *
 * 1. `disconnected`: nothing else shown can be trusted while the stream is down (before the first snapshot it
 *    reads as "connecting", see `phaseLabel`).
 * 2. `idle`: the kernel says nothing runs, so whatever else looks unfinished here is a leftover.
 * 3. `approval`: the only phase that waits on the user, so it wins over anything still running beside it.
 * 4. `compacting`: a summary request blocks the turn, whether the user asked for it or the turn did.
 * 5. `writing` before `thinking`: after reasoning the live message keeps its reasoning, so the text decides.
 * 6. A request is out: `writing` if the model has begun to answer (with nothing live that is a tool call),
 *    else `waiting`.
 * 7. `tools`: they run between requests.
 * 8. A running turn with none of the above is between steps (hooks, clearing, the next request about to go
 *    out): it is waiting on the model too.
 */
export function pickPhase(input: PhaseInput): RunPhase {
  if (!input.connected) return "disconnected";
  if (input.status === "idle") return "idle";
  if (input.approvals > 0) return "approval";
  if (input.request?.purpose === "summary") return "compacting";
  if (input.live?.text) return "writing";
  if (input.live?.reasoning) return "thinking";
  if (input.request) return input.request.answering ? "writing" : "waiting";
  if (input.runningTools > 0) return "tools";
  return "waiting";
}

/** Equal views render the same: the `equals` of a memo over `derivePhase`, which builds a new object each time. */
export function samePhase(a: PhaseView, b: PhaseView): boolean {
  return a.phase === b.phase && a.step === b.step && a.since === b.since;
}

/** The phase and the context the indicator shows with it. */
export function derivePhase(chat: PhaseSource, activity: ActivityState): PhaseView {
  const phase = pickPhase(phaseInput(chat, activity));
  if (phase === "idle" || phase === "disconnected") return { phase }; // the step and the request may be long over
  const open = inFlight(activity);
  const step = open ? open.step : activity.step; // between requests: running tools, say
  return {
    phase,
    ...(step !== undefined ? { step } : {}),
    ...(open ? { since: open.startedAt } : {}),
  };
}

const PHASE_LABEL: Record<RunPhase, string> = {
  idle: "Idle",
  disconnected: "Reconnecting",
  approval: "Needs your answer",
  compacting: "Compacting",
  tools: "Running tools",
  thinking: "Thinking",
  writing: "Writing",
  waiting: "Waiting for model",
};

/** The indicator's words for a phase. Before the first snapshot a closed stream is still connecting. */
export function phaseLabel(phase: RunPhase, ready: boolean): string {
  if (phase === "disconnected" && !ready) return "Connecting";
  return PHASE_LABEL[phase];
}

/** What the indicator shows at one moment, with what saying it out loud depends on. */
export interface PhaseMoment extends PhaseView {
  /** Which session this moment belongs to, so a fast session switch is never read as a change within one session. */
  session: string;
  /** The first snapshot of the session shown has arrived. */
  ready: boolean;
  /** The last turn did not finish. */
  canRetry: boolean;
}

/** Equal moments render and are said the same. */
export function sameMoment(a: PhaseMoment, b: PhaseMoment): boolean {
  return samePhase(a, b) && a.session === b.session && a.ready === b.ready && a.canRetry === b.canRetry;
}

/**
 * What a screen reader is told when the phase changes from `prev` to `next`, or undefined to stay quiet. The phase
 * changes several times a step, so only what the user may act on is said: a question for them, the end of a turn
 * and a lost or regained stream. A turn that did not finish is said by the conversation's retry bar, not here. A
 * session being opened (not ready, ready only now, or a different session) is not a change of anything in it,
 * except that it may already wait for an answer.
 */
export function phaseAnnouncement(prev: PhaseMoment | undefined, next: PhaseMoment): string | undefined {
  if (!prev || !next.ready) return undefined;
  const switched = prev.session !== next.session;
  if (!switched && prev.phase === next.phase) return undefined;
  if (next.phase === "approval") return PHASE_LABEL.approval;
  if (switched || !prev.ready) return undefined;
  if (next.phase === "disconnected") return "Connection lost. Reconnecting…";
  if (prev.phase === "disconnected") return "Reconnected";
  if (next.phase === "idle" && !next.canRetry) return "Turn finished";
  return undefined;
}
