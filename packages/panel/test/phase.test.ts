import assert from "node:assert/strict";
import test from "node:test";
import type { ApprovalRequest, ServerEvent } from "../src/protocol.ts";
import { applyActivity, createActivityState } from "../src/state/activity.ts";
import type { Item } from "../src/state/chat.ts";
import {
  derivePhase,
  type PhaseInput,
  type PhaseMoment,
  type PhaseSource,
  phaseAnnouncement,
  phaseInput,
  phaseLabel,
  pickPhase,
  type RunPhase,
  sameMoment,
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
  // A new turn has no step yet, whichever step the last one ended at.
  assert.deepEqual(derivePhase(source([]), { ...activity, step: undefined }), { phase: "waiting" });
  assert.deepEqual(derivePhase({ ...source([]), status: "idle" }, activity), { phase: "idle" });
  // What was in flight when the stream broke off may be long over.
  applyActivity(activity, {
    type: "request_start",
    id: "r2",
    purpose: "step",
    step: 3,
    at: 5678,
    seq: 3,
  } as ServerEvent);
  assert.deepEqual(derivePhase({ ...source([]), connected: false }, activity), { phase: "disconnected" });
});

test("samePhase tells a view that would render differently from one that would not", () => {
  assert.equal(samePhase({ phase: "writing", step: 1, since: 5 }, { phase: "writing", step: 1, since: 5 }), true);
  assert.equal(samePhase({ phase: "writing", step: 1, since: 5 }, { phase: "thinking", step: 1, since: 5 }), false);
  assert.equal(samePhase({ phase: "waiting", step: 1, since: 5 }, { phase: "waiting", step: 2, since: 9 }), false);
  assert.equal(samePhase({ phase: "idle" }, { phase: "idle" }), true);
});

const at = (phase: RunPhase, over: Partial<PhaseMoment> = {}): PhaseMoment => ({
  phase,
  session: "s1",
  ready: true,
  canRetry: false,
  ...over,
});

test("sameMoment compares phase, session, ready and canRetry", () => {
  assert.equal(sameMoment(at("writing"), at("writing")), true);
  assert.equal(sameMoment(at("writing", { session: "s1" }), at("writing", { session: "s2" })), false);
  assert.equal(sameMoment(at("idle", { ready: false }), at("idle", { ready: true })), false);
  assert.equal(sameMoment(at("idle", { canRetry: false }), at("idle", { canRetry: true })), false);
});

test("phaseAnnouncement: a question for the user is said, also in a session that is just opened", () => {
  assert.equal(phaseAnnouncement(at("tools"), at("approval")), "Needs your answer");
  assert.equal(phaseAnnouncement(at("disconnected"), at("approval")), "Needs your answer");
  assert.equal(phaseAnnouncement(at("idle", { ready: false }), at("approval")), "Needs your answer");
  assert.equal(phaseAnnouncement(at("approval"), at("approval")), undefined);
  // Switching directly to another session that also waits for approval still announces it.
  assert.equal(
    phaseAnnouncement(at("approval", { session: "s1" }), at("approval", { session: "s2" })),
    "Needs your answer",
  );
});

test("phaseAnnouncement: the end of a turn is said when it finished", () => {
  assert.equal(phaseAnnouncement(at("writing"), at("idle")), "Turn finished");
  assert.equal(phaseAnnouncement(at("approval"), at("idle")), "Turn finished");
  // The conversation's retry bar says that it did not.
  assert.equal(phaseAnnouncement(at("tools"), at("idle", { canRetry: true })), undefined);
});

test("phaseAnnouncement: a lost and a regained stream are said", () => {
  assert.equal(phaseAnnouncement(at("tools"), at("disconnected")), "Connection lost. Reconnecting…");
  assert.equal(phaseAnnouncement(at("idle"), at("disconnected")), "Connection lost. Reconnecting…");
  assert.equal(phaseAnnouncement(at("disconnected"), at("tools")), "Reconnected");
  // Back after the turn ended: what is said is that the stream is back, not how the turn went.
  assert.equal(phaseAnnouncement(at("disconnected"), at("idle")), "Reconnected");
});

test("phaseAnnouncement: opening or switching sessions says nothing except an existing approval", () => {
  assert.equal(phaseAnnouncement(undefined, at("idle")), undefined);
  // Switching sessions clears the chat: the stream is closed and the session is not ready.
  assert.equal(phaseAnnouncement(at("tools"), at("disconnected", { session: "s2", ready: false })), undefined);
  assert.equal(
    phaseAnnouncement(at("disconnected", { session: "s2", ready: false }), at("idle", { session: "s2", ready: false })),
    undefined,
  );
  assert.equal(
    phaseAnnouncement(at("idle", { session: "s2", ready: false }), at("writing", { session: "s2" })),
    undefined,
  );
  assert.equal(
    phaseAnnouncement(at("disconnected", { session: "s2", ready: false }), at("idle", { session: "s2" })),
    undefined,
  );
  // Even when a fast snapshot arrives without an intermediate unready moment, switching sessions never claims
  // the previous session finished or reconnected.
  assert.equal(phaseAnnouncement(at("writing", { session: "s1" }), at("idle", { session: "s2" })), undefined);
  assert.equal(phaseAnnouncement(at("disconnected", { session: "s1" }), at("idle", { session: "s2" })), undefined);
  assert.equal(phaseAnnouncement(at("disconnected", { session: "s1" }), at("tools", { session: "s2" })), undefined);
  assert.equal(phaseAnnouncement(at("tools", { session: "s1" }), at("disconnected", { session: "s2" })), undefined);
});

test("phaseAnnouncement: the steps of a turn are not said", () => {
  const steps: [RunPhase, RunPhase][] = [
    ["idle", "waiting"],
    ["waiting", "writing"],
    ["writing", "tools"],
    ["tools", "thinking"],
    ["thinking", "compacting"],
    ["approval", "tools"],
  ];
  for (const [from, to] of steps) assert.equal(phaseAnnouncement(at(from), at(to)), undefined, `${from} → ${to}`);
});
