import assert from "node:assert/strict";
import test from "node:test";
import { ProviderRegistry, ScriptedProvider, Session } from "../dist/index.js";

/** A session that has had three turns, so there is something to compact. */
async function talkedSession() {
  const provider = new ScriptedProvider([{ text: "a1" }, { text: "a2" }, { text: "a3" }, { text: "a4" }]);
  const providers = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({ providers, provider: "scripted" });
  for (const text of ["one", "two", "three"]) await session.send(text);
  const statuses = [];
  session.on((e) => {
    if (e.type === "status") statuses.push(e.state);
  });
  return { session, statuses };
}

const queued = (session) => [...session.queues().steer, ...session.queues().followUp].map((q) => q.text);

for (const enqueue of ["steer", "followUp"]) {
  test(`input queued with ${enqueue} during a compaction runs after it`, async () => {
    const { session, statuses } = await talkedSession();
    const result = await session.compact({
      keepRecent: 2,
      summarizer: () => {
        session[enqueue]("while compacting");
        return "summary";
      },
    });
    await session.waitForIdle();

    assert.equal(result.compacted, true);
    assert.deepEqual(queued(session), []);
    assert.deepEqual(
      session.history.slice(-2).map((m) => [m.role, m.content[0].text]),
      [
        ["user", "while compacting"],
        ["assistant", "a4"],
      ],
    );
    assert.deepEqual(statuses, ["running", "idle"], "the queued turn runs before the session reports idle");
  });
}

test("input queued during a failed compaction stays queued", async () => {
  const { session, statuses } = await talkedSession();
  await assert.rejects(
    session.compact({
      keepRecent: 2,
      summarizer: () => {
        session.followUp("while compacting");
        throw new Error("summary failed");
      },
    }),
    /summary failed/,
  );
  await session.waitForIdle();

  assert.deepEqual(queued(session), ["while compacting"]);
  assert.deepEqual(statuses, ["running", "idle"]);
});
