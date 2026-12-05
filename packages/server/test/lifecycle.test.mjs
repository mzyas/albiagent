import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { ProviderRegistry, ScriptedProvider } from "@albiagent/core";
import { SessionStore } from "@albiagent/store";
import { ManagerError, SessionManager } from "../dist/index.js";

/** A store with one saved conversation, and a way to hold the next load of it half way. */
async function savedSession() {
  const root = await mkdtemp(path.join(tmpdir(), "albiagent-life-"));
  const provider = new ScriptedProvider([{ text: "reply" }]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const store = new SessionStore(path.join(root, "sessions"));
  const options = { registry, tools: [], store, provider: "scripted", cwd: root, skills: false };
  const first = new SessionManager(options);
  const saved = await first.create();
  await saved.session.send("hi");
  await first.dispose();

  const entered = Promise.withResolvers();
  const release = Promise.withResolvers();
  const load = store.load.bind(store);
  store.load = async (id) => {
    const loaded = await load(id);
    entered.resolve();
    await release.promise;
    return loaded;
  };
  return {
    manager: new SessionManager(options),
    store,
    id: saved.id,
    entered: entered.promise,
    release: release.resolve,
    done: () => rm(root, { recursive: true, force: true }),
  };
}

const shuttingDown = (err) => err instanceof ManagerError && /shutting down/.test(err.message);

test("a session deleted while it is being opened stays deleted", async () => {
  const s = await savedSession();
  try {
    const opening = s.manager.open(s.id);
    await s.entered;
    const deleting = s.manager.delete(s.id);
    await new Promise((resolve) => setTimeout(resolve, 50));
    s.release();
    await Promise.allSettled([opening]);
    await deleting;

    assert.equal(s.manager.get(s.id), undefined, "the deleted session is live again");
    assert.deepEqual(await s.store.list(), []);
    await assert.rejects(s.manager.open(s.id), (err) => err instanceof ManagerError && err.code === "not_found");
  } finally {
    await s.manager.dispose();
    await s.done();
  }
});

test("dispose waits for what is under way and leaves no session behind", async () => {
  const s = await savedSession();
  try {
    const opening = s.manager.open(s.id);
    const outcome = opening.then(
      () => "handed out",
      (err) => err,
    );
    await s.entered;
    let disposed = false;
    const disposing = s.manager.dispose().then(() => {
      disposed = true;
    });
    await new Promise((resolve) => setTimeout(resolve, 50));
    assert.equal(disposed, false, "dispose returned while a session was still being opened");
    s.release();
    await disposing;

    assert.ok(shuttingDown(await outcome), "a session was handed out by a manager that was shutting down");
    await assert.rejects(s.manager.create(), shuttingDown);
    await assert.rejects(s.manager.open(s.id), shuttingDown);
    await assert.rejects(s.manager.delete(s.id), shuttingDown);
    assert.deepEqual(s.manager.sessions(), []);
    assert.equal((await s.store.list()).length, 1);
  } finally {
    s.release();
    await s.done();
  }
});
