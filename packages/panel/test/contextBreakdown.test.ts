import assert from "node:assert/strict";
import test from "node:test";
import { contextBreakdown, noteContextEvent, watchContextBreakdown } from "../src/state/contextBreakdown.ts";
import type { ContextBreakdown } from "../src/wire.ts";

const breakdown: ContextBreakdown = { window: 0, trigger: 0, reported: 0, estimated: 0, parts: [] };

test("the breakdown is asked for again when it could not be read, or a provider was changed", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let online = false;
  let asked = 0;
  t.mock.method(globalThis, "fetch", async () => {
    asked++;
    if (!online) throw new TypeError("Failed to fetch");
    return Response.json(breakdown);
  });
  /** Lets the throttle pass and the answer arrive. */
  const settle = async () => {
    t.mock.timers.tick(1000);
    await new Promise((r) => setImmediate(r));
  };

  let stop = watchContextBreakdown();
  await settle();
  assert.equal(contextBreakdown().state, "error");
  await settle();
  assert.equal(asked, 1, "a failure is not retried on its own");
  stop();

  online = true;
  stop = watchContextBreakdown();
  await settle();
  assert.equal(contextBreakdown().state, "ready", "opening the tab again reads it again");
  stop();
  stop = watchContextBreakdown();
  await settle();
  assert.equal(asked, 2, "what was read is kept");

  noteContextEvent({ type: "secrets_changed" });
  await settle();
  assert.equal(asked, 3, "the model's window may have been changed");
  stop();
});
