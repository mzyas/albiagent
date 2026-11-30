import assert from "node:assert/strict";
import test from "node:test";
import { adjustScrollForResize, computeVirtualRange } from "../src/ui/primitives/virtual.ts";

test("computeVirtualRange handles empty list", () => {
  const r = computeVirtualRange({
    count: 0,
    scrollTop: 0,
    viewportHeight: 400,
    overscan: 5,
    heights: [],
    defaultHeight: 40,
  });
  assert.equal(r.start, 0);
  assert.equal(r.end, 0);
  assert.equal(r.totalHeight, 0);
  assert.equal(r.offsetTop, 0);
});

test("computeVirtualRange slices uniform heights with overscan", () => {
  const r = computeVirtualRange({
    count: 100,
    scrollTop: 400,
    viewportHeight: 200,
    overscan: 3,
    heights: [],
    defaultHeight: 20,
  });
  assert.equal(r.totalHeight, 2000);
  assert.equal(r.start, 17);
  assert.equal(r.end, 33);
  assert.equal(r.offsetTop, 340);
});

test("computeVirtualRange accounts for variable measured heights", () => {
  const heights = [100, 50, 250, 40, 60];
  const r = computeVirtualRange({
    count: 5,
    scrollTop: 155,
    viewportHeight: 200,
    overscan: 0,
    heights,
    defaultHeight: 40,
  });
  // Offsets: [0, 100, 150, 400, 440, 500]
  assert.equal(r.totalHeight, 500);
  assert.equal(r.start, 2);
  assert.equal(r.end, 3);
  assert.equal(r.offsetTop, 150);
});

test("adjustScrollForResize anchors scroll only when above viewport and not stuck to bottom", () => {
  assert.equal(
    adjustScrollForResize({ stickToBottom: false, changedIndex: 2, firstVisibleIndex: 5, deltaHeight: 30 }),
    30,
  );
  assert.equal(
    adjustScrollForResize({ stickToBottom: false, changedIndex: 6, firstVisibleIndex: 5, deltaHeight: 30 }),
    0,
  );
  assert.equal(
    adjustScrollForResize({ stickToBottom: true, changedIndex: 2, firstVisibleIndex: 5, deltaHeight: 30 }),
    0,
  );
});
