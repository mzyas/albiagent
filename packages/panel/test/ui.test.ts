import assert from "node:assert/strict";
import test from "node:test";
import { clampPopoverPosition, clampWidth, nextListboxIndex, nextTabIndex } from "../src/ui/primitives/navigation.ts";

test("nextTabIndex wraps around on arrows and jumps on Home/End", () => {
  assert.equal(nextTabIndex(0, 3, "ArrowRight"), 1);
  assert.equal(nextTabIndex(2, 3, "ArrowRight"), 0);
  assert.equal(nextTabIndex(0, 3, "ArrowLeft"), 2);
  assert.equal(nextTabIndex(1, 3, "Home"), 0);
  assert.equal(nextTabIndex(0, 3, "End"), 2);
  assert.equal(nextTabIndex(0, 3, "Enter"), null);
  assert.equal(nextTabIndex(0, 0, "ArrowRight"), null);
});

test("nextListboxIndex wraps around on ArrowDown/ArrowUp", () => {
  assert.equal(nextListboxIndex(0, 4, "ArrowDown"), 1);
  assert.equal(nextListboxIndex(3, 4, "ArrowDown"), 0);
  assert.equal(nextListboxIndex(0, 4, "ArrowUp"), 3);
  assert.equal(nextListboxIndex(0, 4, "Enter"), null);
  assert.equal(nextListboxIndex(0, 0, "ArrowDown"), null);
});

test("clampWidth bounds and rounds pane sizes", () => {
  assert.equal(clampWidth(150, 200, 420), 200);
  assert.equal(clampWidth(500, 200, 420), 420);
  assert.equal(clampWidth(312.6, 200, 420), 313);
  assert.equal(clampWidth(Number.NaN, 200, 420), 200);
});

test("clampPopoverPosition aligns to trigger and clamps within viewport margins", () => {
  const normal = clampPopoverPosition({
    anchor: { left: 400, right: 560, top: 10, bottom: 40 },
    popover: { width: 280, height: 180 },
    viewport: { width: 1200, height: 800 },
    align: "end",
    side: "bottom",
  });
  assert.deepEqual(normal, { left: 280, top: 46 });

  const clamped = clampPopoverPosition({
    anchor: { left: 10, right: 80, top: 10, bottom: 750 },
    popover: { width: 280, height: 180 },
    viewport: { width: 320, height: 600 },
    align: "end",
    side: "bottom",
  });
  assert.deepEqual(clamped, { left: 8, top: 412 });
});
