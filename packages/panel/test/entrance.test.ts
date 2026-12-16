import assert from "node:assert/strict";
import test from "node:test";
import { markHistory, takeEntrance } from "../src/state/entrance.ts";

test("an item slides in once, and history does not", () => {
  const arrived = { text: "new" };
  assert.equal(takeEntrance(arrived), true);
  assert.equal(takeEntrance(arrived), false, "scrolled back into view");

  const history = [{ text: "a" }, { text: "b" }];
  markHistory(history);
  assert.deepEqual(history.map(takeEntrance), [false, false]);
  assert.equal(takeEntrance({ text: "a" }), true, "told apart by identity, not by content");
});
