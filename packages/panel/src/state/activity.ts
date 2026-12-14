// What the session has asked the model, request by request: the data behind the Activity tab and the top bar's
// phase. Pure, like `chat.ts`: `applyActivity` mutates the state it is given, so the UI runs it inside a store's
// `produce` and the tests run it on a plain object.
//
// Unlike the chat, this survives `history_reset`: a compaction rewrites the conversation, not what it took to get
// there. Snapshots replay the kernel's log through here too, so every event is applied by `id` and replaying the
// same one twice changes nothing.
import type { RequestOutcome, RequestPurpose, ServerEvent, StopReason, Usage } from "../protocol.ts";

export interface RequestRecord {
  id: string;
  purpose: RequestPurpose;
  /** From 0; missing for summary requests. */
  step?: number;
  provider: string;
  model: string;
  /** Unix ms on the kernel's clock. */
  startedAt: number;
  /** Unix ms on this page's clock when the first token of it was seen here; the live counterpart of `firstTokenMs`. */
  firstSeenAt?: number;
  /** Set once the request has ended. */
  end?: {
    outcome: RequestOutcome;
    durationMs: number;
    firstTokenMs?: number;
    usage?: Usage;
    stopReason?: StopReason;
  };
}

export interface ActivityState {
  /** Oldest first, at most `MAX_REQUESTS`. */
  requests: RequestRecord[];
}

/** Enough for a long turn; older ones fall off the front. */
export const MAX_REQUESTS = 200;

export function createActivityState(): ActivityState {
  return { requests: [] };
}

function find(s: ActivityState, id: string): RequestRecord | undefined {
  for (let i = s.requests.length - 1; i >= 0; i--) {
    const r = s.requests[i];
    if (r?.id === id) return r;
  }
  return undefined;
}

/** The request still waiting for its end, if any. The kernel runs one model request at a time per session. */
export function inFlight(s: ActivityState): RequestRecord | undefined {
  const last = s.requests[s.requests.length - 1];
  return last && !last.end ? last : undefined;
}

/**
 * Applies one event. `now` is this page's clock, used to note when streaming was first seen for a request whose
 * end has not arrived yet.
 */
export function applyActivity(s: ActivityState, ev: ServerEvent, now: number = Date.now()): void {
  switch (ev.type) {
    case "snapshot":
      for (const e of ev.log) applyActivity(s, e, now);
      // A request the log shows as running may have streamed before this page connected.
      if (ev.live && (ev.live.text || ev.live.reasoning)) {
        const open = inFlight(s);
        if (open && open.firstSeenAt === undefined) open.firstSeenAt = now;
      }
      return;
    case "history_reset":
      // The new snapshot's log may hold requests this page has not seen (it connected mid-way): add those only.
      for (const e of ev.snapshot.log) {
        if (e.type === "request_start" || e.type === "request_end") applyActivity(s, e, now);
      }
      return;
    case "request_start": {
      if (find(s, ev.id)) return;
      s.requests.push({
        id: ev.id,
        purpose: ev.purpose,
        ...(ev.step !== undefined ? { step: ev.step } : {}),
        provider: ev.provider,
        model: ev.model,
        startedAt: ev.at,
      });
      if (s.requests.length > MAX_REQUESTS) s.requests.splice(0, s.requests.length - MAX_REQUESTS);
      return;
    }
    case "request_end": {
      const r = find(s, ev.id);
      if (!r || r.end) return;
      r.end = {
        outcome: ev.outcome,
        durationMs: ev.durationMs,
        ...(ev.firstTokenMs !== undefined ? { firstTokenMs: ev.firstTokenMs } : {}),
        ...(ev.usage ? { usage: { ...ev.usage } } : {}),
        ...(ev.stopReason ? { stopReason: ev.stopReason } : {}),
      };
      return;
    }
    case "text_delta":
    case "reasoning_delta": {
      const open = inFlight(s);
      if (open && open.firstSeenAt === undefined) open.firstSeenAt = now;
      return;
    }
  }
}

/** Totals over a set of finished requests, for the Activity tab's summary. */
export interface ActivityTotals {
  requests: number;
  failed: number;
  totalMs: number;
  /** Mean time to first token over the requests that streamed; undefined when none did. */
  meanFirstTokenMs?: number;
  input: number;
  output: number;
  cacheRead: number;
  /** cacheRead / (input + cacheRead); undefined before any input. */
  cacheHitRatio?: number;
}

export function totals(requests: readonly RequestRecord[]): ActivityTotals {
  let n = 0;
  let failed = 0;
  let totalMs = 0;
  let firstSum = 0;
  let firstN = 0;
  let input = 0;
  let output = 0;
  let cacheRead = 0;
  for (const r of requests) {
    if (!r.end) continue;
    n++;
    if (r.end.outcome !== "ok") failed++;
    totalMs += r.end.durationMs;
    if (r.end.firstTokenMs !== undefined) {
      firstSum += r.end.firstTokenMs;
      firstN++;
    }
    input += r.end.usage?.inputTokens ?? 0;
    output += r.end.usage?.outputTokens ?? 0;
    cacheRead += r.end.usage?.cacheReadTokens ?? 0;
  }
  const prompt = input + cacheRead;
  return {
    requests: n,
    failed,
    totalMs,
    ...(firstN > 0 ? { meanFirstTokenMs: firstSum / firstN } : {}),
    input,
    output,
    cacheRead,
    ...(prompt > 0 ? { cacheHitRatio: cacheRead / prompt } : {}),
  };
}
