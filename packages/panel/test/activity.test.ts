import assert from "node:assert/strict";
import test from "node:test";
import type { ServerEvent } from "../src/protocol.ts";
import {
  type ActivityState,
  applyActivity,
  createActivityState,
  inFlight,
  MAX_REQUESTS,
  totals,
} from "../src/state/activity.ts";

const start = (id: string, step?: number, purpose: "step" | "summary" = "step") =>
  ({
    type: "request_start",
    id,
    purpose,
    ...(step !== undefined ? { step } : {}),
    provider: "p",
    model: "m",
    at: 1000,
    seq: 1,
  }) as ServerEvent;

const end = (id: string, extra: Record<string, unknown> = {}) =>
  ({
    type: "request_end",
    id,
    purpose: "step",
    outcome: "ok",
    durationMs: 900,
    firstTokenMs: 300,
    usage: { inputTokens: 100, outputTokens: 20, cacheReadTokens: 300 },
    stopReason: "end_turn",
    seq: 2,
    ...extra,
  }) as ServerEvent;

function feed(events: ServerEvent[], state: ActivityState = createActivityState(), now = 5000): ActivityState {
  for (const ev of events) applyActivity(state, ev, now);
  return state;
}

function snapshot(log: ServerEvent[], live: { text: string; reasoning: string } | null = null): ServerEvent {
  return {
    type: "snapshot",
    log,
    live,
    status: "running",
    provider: "p",
    model: "m",
    providers: [],
    pending: [],
    cwd: "",
    instructions: [],
    canRetry: false,
  } as unknown as ServerEvent;
}

test("a request is in flight from its start to its end", () => {
  const s = feed([start("r1", 0)]);
  assert.equal(inFlight(s)?.id, "r1");
  assert.equal(inFlight(s)?.step, 0);
  feed([end("r1")], s);
  assert.equal(inFlight(s), undefined);
  assert.equal(s.requests[0]?.end?.outcome, "ok");
  assert.equal(s.requests[0]?.end?.firstTokenMs, 300);
});

test("replaying the same log (a reconnect) adds nothing twice", () => {
  const log = [start("r1", 0), end("r1"), start("r2", 1)];
  const s = feed([snapshot(log)]);
  feed([snapshot(log)], s);
  assert.deepEqual(
    s.requests.map((r) => r.id),
    ["r1", "r2"],
  );
  feed([end("r1", { outcome: "error" })], s);
  assert.equal(s.requests[0]?.end?.outcome, "ok", "a second end does not overwrite the first");
});

test("the first streamed token is noted on the request in flight only", () => {
  const s = feed([start("r1", 0)]);
  feed([{ type: "text_delta", text: "a", seq: 3 } as ServerEvent], s, 7000);
  feed([{ type: "text_delta", text: "b", seq: 4 } as ServerEvent], s, 9000);
  assert.equal(s.requests[0]?.firstSeenAt, 7000);
  feed([end("r1"), { type: "reasoning_delta", text: "x", seq: 5 } as ServerEvent], s);
  assert.equal(s.requests.length, 1);
});

test("a snapshot taken mid-stream counts as streamed", () => {
  const s = feed([snapshot([start("r1", 0)], { text: "partial", reasoning: "" })], createActivityState(), 4242);
  assert.equal(inFlight(s)?.firstSeenAt, 4242);
});

test("a compaction keeps the requests that led to it", () => {
  const s = feed([start("r1", 0), end("r1")]);
  feed([{ type: "history_reset", reason: "compacted", snapshot: { log: [] }, seq: 9 } as unknown as ServerEvent], s);
  assert.equal(s.requests.length, 1);
});

test("old requests fall off the front past the cap", () => {
  const events: ServerEvent[] = [];
  for (let i = 0; i < MAX_REQUESTS + 5; i++) events.push(start(`r${i}`, i), end(`r${i}`));
  const s = feed(events);
  assert.equal(s.requests.length, MAX_REQUESTS);
  assert.equal(s.requests[0]?.id, "r5");
});

test("totals count finished requests only", () => {
  const s = feed([
    start("r1", 0),
    end("r1"),
    start("r2", 1),
    end("r2", { outcome: "error", usage: undefined, firstTokenMs: undefined, durationMs: 100 }),
    start("r3", 2),
  ]);
  const t = totals(s.requests);
  assert.equal(t.requests, 2);
  assert.equal(t.failed, 1);
  assert.equal(t.totalMs, 1000);
  assert.equal(t.meanFirstTokenMs, 300);
  assert.equal(t.cacheHitRatio, 300 / 400);
  assert.equal(totals([]).cacheHitRatio, undefined);
});
