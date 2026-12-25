// What the session has asked the model, request by request: the data behind the Activity tab and the status line's
// phase. Pure, like `chat.ts`: `applyActivity` mutates the state it is given, so the UI runs it inside a store's
// `produce` and the tests run it on a plain object.
//
// The kernel keeps the requests apart from the conversation, so a compaction does not lose them, and every
// snapshot brings them along. What the snapshot says replaces what this page had: a request whose end was sent
// while the page was disconnected must not stay open here.
import type { RequestOutcome, RequestPurpose, RequestTotals, ServerEvent, StopReason, Usage } from "../protocol.ts";
import type { Snapshot } from "../wire.ts";

export interface RequestRecord {
  id: string;
  purpose: RequestPurpose;
  /** From 0; missing for summary requests. */
  step?: number;
  provider: string;
  model: string;
  /** Unix ms on the kernel's clock. */
  startedAt: number;
  /** From the start until the model began to answer; missing until it does. */
  firstTokenMs?: number;
  /** Set once the request has ended. */
  end?: {
    outcome: RequestOutcome;
    durationMs: number;
    usage?: Usage;
    stopReason?: StopReason;
  };
}

export interface ActivityState {
  /** Oldest first, at most `MAX_REQUESTS`. */
  requests: RequestRecord[];
  /** Over all requests of the session, the ones no longer in `requests` too; unset until one has ended. */
  totals: RequestTotals | undefined;
  /** The step the running turn is at; unset between turns and before a turn's first request. */
  step: number | undefined;
}

/** How many the Activity tab lists. Older ones fall off the front, but not out of the totals. */
export const MAX_REQUESTS = 60;

export function createActivityState(): ActivityState {
  return { requests: [], totals: undefined, step: undefined };
}

function find(s: ActivityState, id: string): RequestRecord | undefined {
  return s.requests.findLast((r) => r.id === id);
}

/** The request still waiting for its end, if any. The kernel runs one model request at a time per session. */
export function inFlight(s: ActivityState): RequestRecord | undefined {
  const last = s.requests[s.requests.length - 1];
  return last && !last.end ? last : undefined;
}

type RequestStart = Extract<ServerEvent, { type: "request_start" }>;

function recordOf(ev: RequestStart): RequestRecord {
  return {
    id: ev.id,
    purpose: ev.purpose,
    ...(ev.step !== undefined ? { step: ev.step } : {}),
    provider: ev.provider,
    model: ev.model,
    startedAt: ev.at,
  };
}

/** Takes over what a snapshot says. Records this page already has stay the same objects, and so their rows. */
function adopt(s: ActivityState, snap: Snapshot): void {
  const events = snap.requests ?? [];
  const known = new Map(s.requests.map((r) => [r.id, r]));
  s.requests = events
    .filter((e) => e.type === "request_start")
    .slice(-MAX_REQUESTS)
    .map((e) => known.get(e.id) ?? recordOf(e));
  s.totals = undefined;
  for (const e of events) if (e.type !== "request_start") applyActivity(s, e);
  s.step = snap.step;
}

/** Applies one event. */
export function applyActivity(s: ActivityState, ev: ServerEvent): void {
  switch (ev.type) {
    case "snapshot":
      adopt(s, ev);
      return;
    case "history_reset":
      adopt(s, ev.snapshot);
      return;
    case "status": // a turn begins or ends
    case "user": // a queued message starts the next turn without a status
      s.step = undefined;
      return;
    case "request_start":
      if (ev.step !== undefined) s.step = ev.step;
      s.requests.push(recordOf(ev));
      if (s.requests.length > MAX_REQUESTS) s.requests.splice(0, s.requests.length - MAX_REQUESTS);
      return;
    case "request_first_token": {
      const r = find(s, ev.id);
      if (r) r.firstTokenMs = ev.firstTokenMs;
      return;
    }
    case "request_end": {
      s.totals = { ...ev.totals };
      const r = find(s, ev.id);
      if (!r || r.end) return;
      if (ev.firstTokenMs !== undefined) r.firstTokenMs = ev.firstTokenMs;
      r.end = {
        outcome: ev.outcome,
        durationMs: ev.durationMs,
        ...(ev.usage ? { usage: { ...ev.usage } } : {}),
        ...(ev.stopReason ? { stopReason: ev.stopReason } : {}),
      };
      return;
    }
  }
}

/** Mean time to the first token over the requests the model began to answer; undefined when there are none. */
export function meanFirstTokenMs(t: RequestTotals): number | undefined {
  return t.answered > 0 ? t.firstTokenMs / t.answered : undefined;
}

/** The share of everything sent that came from the provider's cache; undefined before any input. */
export function cacheHitRatio(t: RequestTotals): number | undefined {
  const prompt = t.inputTokens + t.cacheReadTokens;
  return prompt > 0 ? t.cacheReadTokens / prompt : undefined;
}
