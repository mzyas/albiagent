import assert from "node:assert/strict";
import test from "node:test";
import { createEventBatcher } from "../src/engine/batcher.ts";
import type { ServerEvent } from "../src/protocol.ts";

function fakeScheduler() {
  let pending: (() => void) | undefined;
  let scheduleCount = 0;
  let cancelCount = 0;
  const schedule = (cb: () => void) => {
    scheduleCount++;
    pending = cb;
    return () => {
      cancelCount++;
      pending = undefined;
    };
  };
  const runFrame = () => {
    const cb = pending;
    pending = undefined;
    cb?.();
  };
  return { schedule, runFrame, stats: () => ({ scheduleCount, cancelCount, hasPending: Boolean(pending) }) };
}

test("coalesces consecutive text_delta and reasoning_delta within a frame", () => {
  const s = fakeScheduler();
  const batches: ServerEvent[][] = [];
  const batcher = createEventBatcher((evs) => batches.push(evs), s.schedule);

  batcher.push({ type: "reasoning_delta", text: "a", seq: 1 } as never);
  batcher.push({ type: "reasoning_delta", text: "b", seq: 2 } as never);
  batcher.push({ type: "text_delta", text: "Hel", seq: 3 } as never);
  batcher.push({ type: "text_delta", text: "lo", seq: 4 } as never);

  assert.equal(batches.length, 0);
  assert.equal(s.stats().scheduleCount, 1);

  s.runFrame();
  assert.equal(batches.length, 1);
  assert.deepEqual(
    batches[0]?.map((e) => ({ type: e.type, text: "text" in e ? e.text : undefined })),
    [
      { type: "reasoning_delta", text: "ab" },
      { type: "text_delta", text: "Hello" },
    ],
  );
});

test("control events flush pending deltas synchronously in causal order", () => {
  const s = fakeScheduler();
  const batches: ServerEvent[][] = [];
  const batcher = createEventBatcher((evs) => batches.push(evs), s.schedule);

  batcher.push({ type: "text_delta", text: "part ", seq: 1 } as never);
  batcher.push({ type: "text_delta", text: "1", seq: 2 } as never);
  batcher.push({ type: "tool_call", id: "c1", name: "read_file", input: {}, risk: "read", seq: 3 } as never);

  assert.equal(batches.length, 1);
  assert.equal(s.stats().hasPending, false);
  assert.deepEqual(
    batches[0]?.map((e) => e.type),
    ["text_delta", "tool_call"],
  );
  const first = batches[0]?.[0];
  assert.ok(first && first.type === "text_delta");
  assert.equal(first.text, "part 1");
});

test("snapshot discards stale buffered deltas and flushes immediately", () => {
  const s = fakeScheduler();
  const batches: ServerEvent[][] = [];
  const batcher = createEventBatcher((evs) => batches.push(evs), s.schedule);

  batcher.push({ type: "text_delta", text: "stale", seq: 1 } as never);
  batcher.push({
    type: "snapshot",
    log: [],
    live: null,
    pending: [],
    status: "idle",
    provider: "p",
    model: "m",
    providers: [],
  } as never);

  assert.equal(batches.length, 1);
  assert.deepEqual(
    batches[0]?.map((e) => e.type),
    ["snapshot"],
  );
  s.runFrame();
  assert.equal(batches.length, 1);
});

test("dispose cancels scheduled frames and ignores subsequent pushes", () => {
  const s = fakeScheduler();
  const batches: ServerEvent[][] = [];
  const batcher = createEventBatcher((evs) => batches.push(evs), s.schedule);

  batcher.push({ type: "text_delta", text: "abc", seq: 1 } as never);
  batcher.dispose();
  s.runFrame();
  batcher.push({ type: "text_delta", text: "def", seq: 2 } as never);
  batcher.flush();

  assert.equal(s.stats().cancelCount, 1);
  assert.equal(batches.length, 0);
});
