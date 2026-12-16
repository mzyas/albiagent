import assert from "node:assert/strict";
import test from "node:test";
import { createModelProbe } from "../src/state/models.ts";

/** Holds every request open until the test answers it, in any order. */
function holdRequests(): { answer(i: number, ids: string[]): void; refuse(i: number, error: string): void } {
  const open: ((res: Response) => void)[] = [];
  globalThis.fetch = () => new Promise<Response>((resolve) => open.push(resolve));
  const reply = (i: number, body: unknown, status: number) => open[i]?.(new Response(JSON.stringify(body), { status }));
  return {
    answer: (i, ids) => reply(i, { models: ids.map((id) => ({ id })) }, 200),
    refuse: (i, error) => reply(i, { error }, 400),
  };
}

test("a probe answered while the form was edited is there when the edit is undone", async () => {
  const requests = holdRequests();
  let key = "a";
  const probe = createModelProbe(() => key);
  const done = probe.run({});
  key = "ab";
  assert.equal(probe.current(), undefined);
  requests.answer(0, ["m1"]);
  await done;
  // The answer is for another key than the one typed now.
  assert.equal(probe.current(), undefined);
  key = "a";
  // Not "loading": the request is over, and Fetch is disabled while one runs.
  assert.equal(probe.current()?.status, "ready");
  assert.deepEqual(probe.current()?.models, [{ id: "m1" }]);
});

test("a slow answer to an older probe does not replace a newer one", async () => {
  for (const late of ["answer", "refuse"] as const) {
    const requests = holdRequests();
    let key = "old";
    const probe = createModelProbe(() => key);
    const first = probe.run({});
    key = "new";
    const second = probe.run({});
    requests.answer(1, ["new-model"]);
    await second;
    if (late === "answer") requests.answer(0, ["old-model"]);
    else requests.refuse(0, "HTTP 401");
    await first;
    assert.equal(probe.current()?.status, "ready", late);
    assert.deepEqual(probe.current()?.models, [{ id: "new-model" }], late);
  }
});
