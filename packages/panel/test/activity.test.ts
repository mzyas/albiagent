import assert from "node:assert/strict";
import test from "node:test";
import type { RequestTotals, ServerEvent } from "../src/protocol.ts";
import {
  type ActivityState,
  applyActivity,
  cacheHitRatio,
  createActivityState,
  inFlight,
  MAX_REQUESTS,
  meanFirstTokenMs,
} from "../src/state/activity.ts";
import type { LoggedEvent } from "../src/wire.ts";

let seq = 0;

const totals = (over: Partial<RequestTotals> = {}): RequestTotals => ({
  requests: 1,
  failed: 0,
  aborted: 0,
  durationMs: 900,
  answered: 1,
  firstTokenMs: 300,
  inputTokens: 100,
  outputTokens: 20,
  cacheReadTokens: 300,
  ...over,
});

const start = (id: string, step?: number): LoggedEvent => ({
  type: "request_start",
  id,
  purpose: step === undefined ? "summary" : "step",
  ...(step !== undefined ? { step } : {}),
  provider: "p",
  model: "m",
  at: 1000,
  seq: ++seq,
});

const end = (id: string, over: Partial<Extract<LoggedEvent, { type: "request_end" }>> = {}): LoggedEvent => ({
  type: "request_end",
  id,
  purpose: "step",
  outcome: "ok",
  durationMs: 900,
  firstTokenMs: 300,
  usage: { inputTokens: 100, outputTokens: 20, cacheReadTokens: 300 },
  stopReason: "end_turn",
  totals: totals(),
  seq: ++seq,
  ...over,
});

const status = (state: "idle" | "running"): LoggedEvent => ({ type: "status", state, seq: ++seq });

function feed(events: ServerEvent[], state: ActivityState = createActivityState()): ActivityState {
  for (const ev of events) applyActivity(state, ev);
  return state;
}

function snapshot(
  requests: LoggedEvent[],
  over: { status?: "idle" | "running"; log?: LoggedEvent[] } = {},
): Extract<ServerEvent, { type: "snapshot" }> {
  return {
    type: "snapshot",
    log: [],
    requests,
    live: null,
    status: "running",
    provider: "p",
    model: "m",
    providers: [],
    pending: [],
    cwd: "",
    instructions: [],
    canRetry: false,
    ...over,
  };
}

const ids = (s: ActivityState) => s.requests.map((r) => r.id);

test("a request is in flight from its start to its end", () => {
  const s = feed([start("r1", 0)]);
  assert.equal(inFlight(s)?.id, "r1");
  assert.equal(inFlight(s)?.step, 0);
  assert.equal(inFlight(s)?.firstTokenMs, undefined);
  feed([{ type: "request_first_token", id: "r1", firstTokenMs: 250, seq: ++seq }], s);
  assert.equal(inFlight(s)?.firstTokenMs, 250);
  feed([end("r1", { firstTokenMs: 250 })], s);
  assert.equal(inFlight(s), undefined);
  assert.equal(s.requests[0]?.end?.outcome, "ok");
  assert.equal(s.requests[0]?.firstTokenMs, 250);
});

test("a reconnect adds nothing twice and keeps the records it knows", () => {
  const log = [start("r1", 0), end("r1"), start("r2", 1)];
  const s = feed([snapshot(log)]);
  const before = [...s.requests];
  feed([snapshot([...log, end("r2"), start("r3", 2)])], s);
  assert.deepEqual(ids(s), ["r1", "r2", "r3"]);
  // The same objects: the Activity tab keys its rows by them, and new rows would slide in again.
  assert.equal(s.requests[0], before[0]);
  assert.equal(s.requests[1], before[1]);
  assert.equal(s.requests[1]?.end?.outcome, "ok");
  assert.equal(inFlight(s)?.id, "r3");
  feed([end("r1", { outcome: "error" })], s);
  assert.equal(s.requests[0]?.end?.outcome, "ok", "a second end does not overwrite the first");
});

test("a request that ended while the page was disconnected does not stay open", () => {
  const s = feed([start("r1", 0), end("r1"), start("r2")]);
  assert.equal(inFlight(s)?.id, "r2");
  // The compaction finished meanwhile; its end comes with the snapshot.
  feed([snapshot([start("r1", 0), end("r1"), start("r2"), end("r2")], { status: "idle" })], s);
  assert.equal(inFlight(s), undefined);
  // A kernel that no longer knows a request at all is right too.
  feed([start("r3", 0), snapshot([], { status: "idle" })], s);
  assert.deepEqual(ids(s), []);
  assert.equal(s.totals, undefined);
});

test("a compaction brings the requests that led to it", () => {
  const before = [start("r1", 0), end("r1")];
  const s = feed([...before, start("r2")]);
  const reset = snapshot([...before, start("r2"), end("r2", { totals: totals({ requests: 2 }) })]);
  feed([{ type: "history_reset", reason: "compacted", snapshot: reset, seq: ++seq }], s);
  assert.deepEqual(ids(s), ["r1", "r2"]);
  assert.equal(inFlight(s), undefined);
  assert.equal(s.totals?.requests, 2);
});

test("old requests fall off the front past the cap, but not out of the totals", () => {
  const events: LoggedEvent[] = [];
  const sent = MAX_REQUESTS + 5;
  for (let i = 0; i < sent; i++) events.push(start(`r${i}`, i), end(`r${i}`, { totals: totals({ requests: i + 1 }) }));
  const live = feed(events);
  assert.equal(live.requests.length, MAX_REQUESTS);
  assert.equal(live.requests[0]?.id, "r5");
  assert.equal(live.totals?.requests, sent);
  // A snapshot may hold more than the page keeps, or begin in the middle of a request.
  const loaded = feed([snapshot(events.slice(1))], live);
  assert.equal(loaded.requests.length, MAX_REQUESTS);
  assert.equal(loaded.requests[0]?.id, "r5");
  assert.equal(loaded.totals?.requests, sent);
});

test("the step is that of the running turn, not of the one before it", () => {
  const s = feed([status("running"), start("r1", 0), end("r1"), start("r2", 1), end("r2")]);
  assert.equal(s.step, 1, "between two requests the turn is still at its latest step");
  feed([start("r3")], s);
  assert.equal(s.step, 1, "a summary request has no step of its own");
  feed([status("idle")], s);
  assert.equal(s.step, undefined);
  feed([status("running")], s);
  assert.equal(s.step, undefined, "the new turn has not sent a request yet");
});

test("a snapshot tells the step of the turn that runs", () => {
  const earlier = [status("running"), start("r1", 4), end("r1"), status("idle")];
  const requests = earlier.filter((e) => e.type !== "status");
  const log = [...earlier.filter((e) => e.type === "status"), status("running")];
  assert.equal(feed([snapshot(requests, { log })]).step, undefined);
  assert.equal(feed([snapshot([...requests, start("r2", 0)], { log })]).step, 0);
  assert.equal(feed([snapshot(requests, { log, status: "idle" })]).step, undefined);
  // After a compaction the log no longer says when the turn began.
  assert.equal(feed([snapshot(requests)]).step, 4);
});

test("averages over the totals", () => {
  assert.equal(meanFirstTokenMs(totals({ requests: 3, answered: 2, firstTokenMs: 500 })), 250);
  assert.equal(meanFirstTokenMs(totals({ firstTokenMs: 0 })), 0, "an instant answer is an answer");
  assert.equal(meanFirstTokenMs(totals({ answered: 0, firstTokenMs: 0 })), undefined);
  assert.equal(cacheHitRatio(totals()), 300 / 400);
  assert.equal(cacheHitRatio(totals({ inputTokens: 0, cacheReadTokens: 0 })), undefined);
});
