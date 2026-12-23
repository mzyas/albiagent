import assert from "node:assert/strict";
import test from "node:test";
import { createRoot } from "solid-js";
import type { SnapshotEvent } from "../src/protocol.ts";
import { followHomeTab } from "../src/state/homeTab.ts";
import { chat, dispatch, resetChat } from "../src/state/store.ts";
import type { LoggedEvent, Snapshot, WorkspaceMode } from "../src/wire.ts";

const snapshot = (workspaceMode: WorkspaceMode, over: Partial<Snapshot> = {}): SnapshotEvent => ({
  type: "snapshot",
  log: [],
  live: null,
  status: "idle",
  provider: "p",
  model: "m",
  providers: [],
  pending: [],
  cwd: workspaceMode === "none" ? "" : "/ws",
  roots: workspaceMode === "none" ? [] : [{ name: "ws", path: "/ws" }],
  workspaceMode,
  instructions: [],
  canRetry: false,
  ...over,
});

/** The tabs the pane was sent to while `steps` ran. */
function shown(steps: () => void): string[] {
  const tabs: string[] = [];
  resetChat();
  const dispose = createRoot((dispose) => {
    followHomeTab(chat, (tab) => tabs.push(tab));
    return dispose;
  });
  steps();
  dispose();
  return tabs;
}

test("each mode has its tab, and the page says nothing before the first snapshot", () => {
  assert.deepEqual(
    shown(() => {}),
    [],
  );
  assert.deepEqual(
    shown(() => dispatch(snapshot("coding"))),
    ["changes"],
  );
  assert.deepEqual(
    shown(() => dispatch(snapshot("general"))),
    ["files"],
  );
  assert.deepEqual(
    shown(() => dispatch(snapshot("none"))),
    ["context"],
  );
});

test("another session starts at its own tab, also one of the same mode", () => {
  const tabs = shown(() => {
    dispatch(snapshot("coding"));
    resetChat(); // what `connect` does
    dispatch(snapshot("coding"));
    resetChat();
    dispatch(snapshot("none"));
  });
  assert.deepEqual(tabs, ["changes", "changes", "context"]);
});

test("a reconnect or a compaction leaves the tab alone, a new workspace mode does not", () => {
  const attached = (workspaceMode: WorkspaceMode, seq: number): LoggedEvent => ({
    type: "workspace_changed",
    cwd: "/ws",
    roots: [{ name: "ws", path: "/ws" }],
    workspaceMode,
    instructions: [],
    seq,
  });
  const tabs = shown(() => {
    dispatch(snapshot("none"));
    dispatch(attached("coding", 2));
    dispatch(snapshot("coding", { log: [attached("general", 1), attached("coding", 2)] }));
    dispatch({ type: "history_reset", reason: "compacted", snapshot: snapshot("coding"), seq: 3 });
  });
  assert.deepEqual(tabs, ["context", "changes"]);
});
