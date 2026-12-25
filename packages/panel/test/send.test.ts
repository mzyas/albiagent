import assert from "node:assert/strict";
import test from "node:test";
import { insertNow, type KeyPress, keyAction, mainButton, otherMode, parseSendMode } from "../src/lib/send.ts";

const press = (key: string, over: Partial<KeyPress> = {}): KeyPress => ({
  key,
  ctrlKey: false,
  metaKey: false,
  shiftKey: false,
  ...over,
});

test("the main button stops only while a turn runs and nothing is typed", () => {
  assert.equal(mainButton(true, false), "stop");
  assert.equal(mainButton(true, true), "send");
  assert.equal(mainButton(false, false), "send");
  assert.equal(mainButton(false, true), "send");
});

test("Enter sends a plain message when idle, whatever the preset", () => {
  assert.equal(keyAction(press("Enter"), false, true, "follow_up"), "message");
  assert.equal(keyAction(press("Enter", { ctrlKey: true }), false, true, "insert"), "message");
});

test("Enter sends the preset way while running, Ctrl or Cmd the other way once", () => {
  assert.equal(keyAction(press("Enter"), true, true, "follow_up"), "follow_up");
  assert.equal(keyAction(press("Enter"), true, true, "insert"), "insert");
  assert.equal(keyAction(press("Enter", { ctrlKey: true }), true, true, "follow_up"), "insert");
  assert.equal(keyAction(press("Enter", { metaKey: true }), true, true, "insert"), "follow_up");
});

// Stopping clears the kernel's queue, so a second Enter after queueing a message must not stop the turn.
test("Enter on an empty box does nothing, running or not", () => {
  assert.equal(keyAction(press("Enter"), true, false, "follow_up"), "none");
  assert.equal(keyAction(press("Enter", { ctrlKey: true }), true, false, "insert"), "none");
  assert.equal(keyAction(press("Enter"), false, false, "follow_up"), "none");
});

test("Escape stops a running turn; other keys are left to the message box", () => {
  assert.equal(keyAction(press("Escape"), true, true, "follow_up"), "stop");
  assert.equal(keyAction(press("Escape"), true, false, "follow_up"), "stop");
  assert.equal(keyAction(press("Escape"), false, true, "follow_up"), null);
  assert.equal(keyAction(press("Enter", { shiftKey: true }), true, true, "follow_up"), null);
  assert.equal(keyAction(press("a"), true, true, "follow_up"), null);
});

test("the other way is the one the preset is not", () => {
  assert.equal(otherMode("follow_up"), "insert");
  assert.equal(otherMode("insert"), "follow_up");
});

test("the preset is Queue unless Insert was chosen", () => {
  assert.equal(parseSendMode("insert"), "insert");
  assert.equal(parseSendMode("follow_up"), "follow_up");
  assert.equal(parseSendMode(null), "follow_up");
  assert.equal(parseSendMode("steer"), "follow_up");
});

/** A kernel that answers as told, and records what it was asked. */
function fakeKernel(removed: boolean, accepted = true) {
  const calls: string[] = [];
  return {
    calls,
    cancel: async (id: string) => {
      calls.push(`cancel ${id}`);
      return removed;
    },
    insert: async (text: string) => {
      calls.push(`insert ${text}`);
      return accepted;
    },
    restore: (text: string) => {
      calls.push(`restore ${text}`);
    },
  };
}

const queued = { id: "q1", text: "run the tests" };

test("Insert now takes the message out of the queue, then inserts it", async () => {
  const kernel = fakeKernel(true);
  await insertNow(queued, kernel);
  assert.deepEqual(kernel.calls, ["cancel q1", "insert run the tests"]);
});

test("Insert now sends nothing when the kernel already took the message", async () => {
  const kernel = fakeKernel(false);
  await insertNow(queued, kernel);
  assert.deepEqual(kernel.calls, ["cancel q1"]);
});

test("Insert now hands the text back when the insert fails", async () => {
  const kernel = fakeKernel(true, false);
  await insertNow(queued, kernel);
  assert.deepEqual(kernel.calls, ["cancel q1", "insert run the tests", "restore run the tests"]);
});
