import assert from "node:assert/strict";
import test from "node:test";
import type { ApprovalRequest, ServerEvent } from "../src/protocol.ts";
import { applyActivity, createActivityState } from "../src/state/activity.ts";
import type { Item } from "../src/state/chat.ts";
import {
  derivePhase,
  type PhaseInput,
  type PhaseSource,
  phaseInput,
  phaseLabel,
  pickPhase,
  samePhase,
} from "../src/state/phase.ts";

function source(items: Item[], pending: ApprovalRequest[] = []): PhaseSource {
  return { connected: true, ready: true, status: "running", items, pending };
}

const call = (id: string, done = false) => ({
  id,
  name: "run_command",
  input: {},
  risk: "exec" as const,
  ...(done ? { result: { content: "ok", isError: false } } : {}),
});

test("tools of the current turn without a result count as running, unless they wait for approval", () => {
  const items: Item[] = [
    { kind: "user", text: "earlier" },
    { kind: "tools", merge: false, calls: [call("old")] }, // a turn that never finished: not this one
    { kind: "user", text: "now" },
    { kind: "tools", merge: false, calls: [call("a"), call("b", true)] },
    { kind: "tools", merge: false, calls: [call("c")] },
  ];
  const pending = [
    { type: "approval_request", id: "c", name: "run_command", input: {}, risk: "exec" } as ApprovalRequest,
  ];
  const input = phaseInput(source(items, pending), createActivityState());
  assert.equal(input.runningTools, 1);
  assert.equal(input.approvals, 1);
  assert.equal(input.live, undefined);
});

test("the live message says whether text or only reasoning has streamed", () => {
  const thinking = phaseInput(
    source([{ kind: "assistant", reasoning: "hmm", text: "", live: true }]),
    createActivityState(),
  );
  assert.deepEqual(thinking.live, { text: false, reasoning: true });
  const writing = phaseInput(
    source([{ kind: "assistant", reasoning: "hmm", text: "So", live: true }]),
    createActivityState(),
  );
  assert.deepEqual(writing.live, { text: true, reasoning: true });
});

test("the request in flight and whether the model answers it come from the activity", () => {
  const activity = createActivityState();
  applyActivity(activity, {
    type: "request_start",
    id: "r1",
    purpose: "summary",
    provider: "p",
    model: "m",
    at: 1,
    seq: 1,
  } as ServerEvent);
  assert.deepEqual(phaseInput(source([]), activity).request, { purpose: "summary", answering: false });
  applyActivity(activity, { type: "request_first_token", id: "r1", firstTokenMs: 5, seq: 2 });
  assert.deepEqual(phaseInput(source([]), activity).request, { purpose: "summary", answering: true });
});

const base: PhaseInput = { connected: true, ready: true, status: "running", approvals: 0, runningTools: 0 };

test("pickPhase: the first fact in the order wins", () => {
  const cases: [Partial<PhaseInput>, string][] = [
    [{ status: "idle" }, "idle"],
    // What an idle session still shows as unfinished is a leftover.
    [{ status: "idle", request: { purpose: "summary", answering: true }, runningTools: 1 }, "idle"],
    [{ connected: false, approvals: 1, live: { text: true, reasoning: false } }, "disconnected"],
    [{ approvals: 1, runningTools: 2, request: { purpose: "summary", answering: true } }, "approval"],
    [{ request: { purpose: "summary", answering: true }, live: { text: true, reasoning: false } }, "compacting"],
    [{ request: { purpose: "step", answering: true }, live: { text: true, reasoning: true } }, "writing"],
    [{ request: { purpose: "step", answering: true }, live: { text: false, reasoning: true } }, "thinking"],
    [{ request: { purpose: "step", answering: false } }, "waiting"],
    [{ request: { purpose: "step", answering: true } }, "writing"], // a tool call, which does not stream
    [{ runningTools: 1 }, "tools"],
    [{}, "waiting"], // running between steps
  ];
  for (const [over, want] of cases) assert.equal(pickPhase({ ...base, ...over }), want, JSON.stringify(over));
});

test("a closed stream before the first snapshot reads as connecting", () => {
  assert.equal(phaseLabel("disconnected", false), "Connecting");
  assert.equal(phaseLabel("disconnected", true), "Reconnecting");
});

test("derivePhase carries the step and start of the request in flight, and nothing when idle", () => {
  const activity = createActivityState();
  applyActivity(activity, {
    type: "request_start",
    id: "r1",
    purpose: "step",
    step: 2,
    provider: "p",
    model: "m",
    at: 1234,
    seq: 1,
  } as ServerEvent);
  assert.deepEqual(derivePhase(source([]), activity), { phase: "waiting", step: 2, since: 1234 });
  applyActivity(activity, {
    type: "request_end",
    id: "r1",
    purpose: "step",
    step: 2,
    outcome: "ok",
    durationMs: 1,
    seq: 2,
  } as ServerEvent);
  const tools: Item[] = [{ kind: "tools", merge: false, calls: [call("a")] }];
  assert.deepEqual(derivePhase(source(tools), activity), { phase: "tools", step: 2 });
  assert.deepEqual(derivePhase({ ...source([]), status: "idle" }, activity), { phase: "idle" });
});

test("derivePhase: a new turn does not start at the step the last one ended at", () => {
  const activity = createActivityState();
  const request = { id: "r1", purpose: "step", step: 4, provider: "p", model: "m", at: 1 };
  const feed = (ev: object) => applyActivity(activity, ev as ServerEvent);
  feed({ type: "request_start", ...request });
  feed({ type: "request_end", ...request, outcome: "ok", durationMs: 1 });
  feed({ type: "status", state: "idle" });
  assert.deepEqual(derivePhase({ ...source([]), connected: false, status: "idle" }, activity), {
    phase: "disconnected",
  });
  feed({ type: "status", state: "running" });
  assert.deepEqual(derivePhase(source([]), activity), { phase: "waiting" });
});

test("samePhase tells a view that would render differently from one that would not", () => {
  assert.equal(samePhase({ phase: "writing", step: 1, since: 5 }, { phase: "writing", step: 1, since: 5 }), true);
  assert.equal(samePhase({ phase: "writing", step: 1, since: 5 }, { phase: "thinking", step: 1, since: 5 }), false);
  assert.equal(samePhase({ phase: "waiting", step: 1, since: 5 }, { phase: "waiting", step: 2, since: 9 }), false);
  assert.equal(samePhase({ phase: "idle" }, { phase: "idle" }), true);
});
