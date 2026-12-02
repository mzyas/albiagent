import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { z } from "zod";
import {
  ANTHROPIC_MESSAGES_API,
  builtinTools,
  ProviderRegistry,
  ScriptedProvider,
  Session,
  toAnthropicMessages,
} from "../dist/index.js";

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test("consecutive parallel tools run concurrently and preserve call order alongside sequential tools", async () => {
  const order = [];
  let parallelActive = 0;
  let maxConcurrent = 0;
  let seqActiveWhileParallel = false;
  const bothStarted = deferred();
  const p1Release = deferred();

  const pTool = (name) => ({
    name,
    description: name,
    risk: "read",
    concurrency: "parallel",
    input: z.object({ tag: z.string() }),
    async run({ tag }) {
      parallelActive++;
      maxConcurrent = Math.max(maxConcurrent, parallelActive);
      order.push(`start:${tag}`);
      if (tag === "a" || tag === "b") {
        if (parallelActive === 2) bothStarted.resolve();
        await bothStarted.promise;
        if (tag === "a") await p1Release.promise;
        else p1Release.resolve();
      }
      order.push(`end:${tag}`);
      parallelActive--;
      return `res:${tag}`;
    },
  });

  const seqTool = {
    name: "seq",
    description: "seq",
    risk: "read",
    concurrency: "sequential",
    input: z.object({ tag: z.string() }),
    async run({ tag }) {
      if (parallelActive > 0) seqActiveWhileParallel = true;
      order.push(`start:${tag}`);
      await new Promise((r) => setTimeout(r, 5));
      order.push(`end:${tag}`);
      return `res:${tag}`;
    },
  };

  const provider = new ScriptedProvider([
    {
      toolCalls: [
        { name: "p1", input: { tag: "a" } },
        { name: "p2", input: { tag: "b" } },
        { name: "seq", input: { tag: "mid" } },
        { name: "p1", input: { tag: "c" } },
      ],
    },
    { text: "done" },
  ]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [pTool("p1"), pTool("p2"), seqTool],
  });

  await session.send("run batch");

  assert.equal(maxConcurrent, 2, "p1(a) and p2(b) must overlap concurrently");
  assert.equal(seqActiveWhileParallel, false, "sequential tool must not overlap with parallel batch");
  const midStart = order.indexOf("start:mid");
  assert.ok(midStart > order.indexOf("end:a") && midStart > order.indexOf("end:b"));
  assert.ok(order.indexOf("start:c") > order.indexOf("end:mid"));

  const toolMsg = session.history.find((m) => m.role === "user" && m.content.some((p) => p.type === "tool_result"));
  assert.deepEqual(
    toolMsg.content.map((p) => p.content),
    ["res:a", "res:b", "res:mid", "res:c"],
    "results in history must preserve original call order even when p2 finishes before p1",
  );
});

test("steer skips remaining unstarted tool batches, fills skipped results, and injects steering message", async () => {
  let t2Ran = false;
  let session;
  const t1 = {
    name: "step_one",
    description: "step one",
    risk: "read",
    concurrency: "sequential",
    input: z.object({}),
    async run() {
      session.steer("pivot now");
      return "step1-ok";
    },
  };
  const t2 = {
    name: "step_two",
    description: "step two",
    risk: "read",
    concurrency: "sequential",
    input: z.object({}),
    async run() {
      t2Ran = true;
      return "step2-ok";
    },
  };

  const provider = new ScriptedProvider([
    {
      toolCalls: [
        { name: "step_one", input: {} },
        { name: "step_two", input: {} },
      ],
    },
    { text: "pivoted" },
  ]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  session = new Session({ providers: registry, provider: "scripted", tools: [t1, t2] });

  await session.send("start");

  assert.equal(t2Ran, false);
  const secondReq = provider.requests[1].messages;
  assert.deepEqual(
    secondReq.map((m) => m.role),
    ["user", "assistant", "user", "user"],
  );
  assert.equal(secondReq[2].content[0].content, "step1-ok");
  assert.equal(secondReq[2].content[1].isError, true);
  assert.match(secondReq[2].content[1].content, /Skipped due to user steering/);
  assert.equal(secondReq[3].content[0].text, "pivot now");
  assert.deepEqual(session.queues(), { steer: [], followUp: [] });
});

test("steer during model text streaming continues into next step without dropping idle boundary", async () => {
  const hold = deferred();
  let callIndex = 0;
  const requests = [];
  const provider = {
    id: "custom",
    defaultModel: "m1",
    async runTurn(req, onEvent) {
      requests.push(req);
      callIndex++;
      if (callIndex === 1) {
        onEvent({ type: "text_delta", text: "initial" });
        await hold.promise;
        return {
          message: { role: "assistant", content: [{ type: "text", text: "initial" }] },
          stopReason: "end_turn",
          usage: { inputTokens: 1, outputTokens: 1 },
        };
      }
      return {
        message: { role: "assistant", content: [{ type: "text", text: "steered reply" }] },
        stopReason: "end_turn",
        usage: { inputTokens: 1, outputTokens: 1 },
      };
    },
  };

  const registry = new ProviderRegistry().register("custom", () => provider);
  const session = new Session({ providers: registry, provider: "custom" });
  const statuses = [];
  session.on((e) => {
    if (e.type === "status") statuses.push(e.state);
  });

  const turn = session.send("first");
  session.steer("actually do B");
  hold.resolve();
  await turn;

  assert.equal(requests.length, 2);
  assert.equal(requests[1].messages.at(-1).content[0].text, "actually do B");
  assert.deepEqual(statuses, ["running", "idle"]);
});

test("steer when idle starts immediately and waitForIdle waits until completion", async () => {
  const hold = deferred();
  const provider = {
    id: "p",
    defaultModel: "m",
    async runTurn() {
      await hold.promise;
      return {
        message: { role: "assistant", content: [{ type: "text", text: "done" }] },
        stopReason: "end_turn",
        usage: { inputTokens: 1, outputTokens: 1 },
      };
    },
  };
  const registry = new ProviderRegistry().register("p", () => provider);
  const session = new Session({ providers: registry, provider: "p" });

  await session.waitForIdle(); // already idle resolves immediately
  session.steer("go now");
  assert.equal(session.status, "running");

  let settled = false;
  const idle = session.waitForIdle().then(() => {
    settled = true;
  });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(settled, false);

  hold.resolve();
  await idle;
  assert.equal(settled, true);
  assert.equal(session.status, "idle");
  assert.equal(session.history.at(-1).content[0].text, "done");
});

test("followUp drains FIFO after active turn, and steer takes priority over followUp at outer loop", async () => {
  const holdFirst = deferred();
  const seenPrompts = [];
  let turn = 0;
  const provider = {
    id: "p",
    defaultModel: "m",
    async runTurn(req) {
      turn++;
      seenPrompts.push(req.messages.at(-1).content[0].text);
      if (turn === 1) await holdFirst.promise;
      return {
        message: { role: "assistant", content: [{ type: "text", text: `reply-${turn}` }] },
        stopReason: "end_turn",
        usage: { inputTokens: 1, outputTokens: 1 },
      };
    },
  };
  const registry = new ProviderRegistry().register("p", () => provider);
  // maxSteps: 1 forces inner loop to exit after 1 step so the outer loop arbitrates steer vs followUp.
  const session = new Session({ providers: registry, provider: "p", maxSteps: 1 });

  const run = session.send("first");
  session.followUp("follow-1");
  session.followUp("follow-2");
  session.steer("steer-priority");
  holdFirst.resolve();
  await run;

  assert.deepEqual(seenPrompts, ["first", "steer-priority", "follow-1", "follow-2"]);
  assert.deepEqual(session.queues(), { steer: [], followUp: [] });
});

test("cancelQueued removes queued messages and abort clears all pending queues", async () => {
  const hold = deferred();
  const entered = deferred();
  const seen = [];
  const provider = {
    id: "p",
    defaultModel: "m",
    async runTurn(req) {
      seen.push(req.messages.at(-1).content[0].text);
      entered.resolve();
      if (req.signal?.aborted) throw new Error("aborted");
      await new Promise((resolve, reject) => {
        hold.promise.then(resolve, reject);
        req.signal?.addEventListener("abort", () => reject(new Error("aborted")), { once: true });
      });
      return {
        message: { role: "assistant", content: [{ type: "text", text: "ok" }] },
        stopReason: "end_turn",
        usage: { inputTokens: 1, outputTokens: 1 },
      };
    },
  };
  const registry = new ProviderRegistry().register("p", () => provider);
  const session = new Session({ providers: registry, provider: "p" });
  const queueEvents = [];
  session.on((e) => {
    if (e.type === "queue_changed") queueEvents.push(e);
  });

  const run = session.send("first");
  await entered.promise;
  const s1 = session.steer("remove-me");
  const f1 = session.followUp("keep-until-abort");

  assert.equal(session.cancelQueued(s1.id), true);
  assert.equal(session.cancelQueued("nonexistent"), false);
  assert.deepEqual(
    session.queues().followUp.map((q) => q.id),
    [f1.id],
  );
  assert.deepEqual(session.queues().steer, []);

  session.abort();
  await run;

  assert.deepEqual(seen, ["first"], "aborted session must not run cleared follow-up");
  assert.deepEqual(session.queues(), { steer: [], followUp: [] });
  assert.ok(queueEvents.length >= 4);
  assert.equal(
    session.snapshot().log.some((e) => e.type === "queue_changed"),
    false,
    "queue_changed must stay transient and not enter snapshot log",
  );
});

test("tool_update is transient, updates snapshot.liveTools while running, and ignores late updates", async () => {
  const gate = deferred();
  let capturedOnUpdate;
  const streamer = {
    name: "streamer",
    description: "streamer",
    risk: "read",
    input: z.object({}),
    async run(_input, ctx) {
      capturedOnUpdate = ctx.onUpdate;
      ctx.onUpdate?.({ status: "step 1", progress: 0.25, text: "part1\n" });
      ctx.onUpdate?.({ status: "step 2", progress: 0.75, text: "part2\n" });
      await gate.promise;
      return "final result";
    },
  };

  const provider = new ScriptedProvider([{ toolCalls: [{ name: "streamer", input: {} }] }, { text: "done" }]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({ providers: registry, provider: "scripted", tools: [streamer] });
  const updates = [];
  session.on((e) => {
    if (e.type === "tool_update") updates.push(e);
  });

  const run = session.send("stream it");
  while (updates.length < 2) await new Promise((r) => setTimeout(r, 5));

  const live = session.snapshot().liveTools;
  assert.equal(live.length, 1);
  assert.equal(live[0].name, "streamer");
  assert.equal(live[0].text, "part1\npart2\n");
  assert.equal(live[0].status, "step 2");
  assert.equal(live[0].progress, 0.75);

  gate.resolve();
  await run;

  assert.deepEqual(session.snapshot().liveTools, []);
  const countBeforeLate = updates.length;
  capturedOnUpdate?.({ text: "late chunk" });
  assert.equal(updates.length, countBeforeLate, "late onUpdate after tool completion must be ignored");
  assert.equal(
    session.snapshot().log.some((e) => e.type === "tool_update"),
    false,
    "tool_update must be transient and omitted from snapshot.log",
  );
});

test("run_command streams stdout incrementally via onUpdate and aborts promptly on signal", async () => {
  const cwd = await mkdtemp(path.join(tmpdir(), "albiagent-cmd-"));
  const runCommand = builtinTools.find((t) => t.name === "run_command");
  try {
    const chunks = [];
    const script = "process.stdout.write('first\\n'); setTimeout(() => process.stdout.write('second\\n'), 40);";
    const out = await runCommand.run(
      { command: `"${process.execPath}" -e "${script}"` },
      { cwd, onUpdate: (u) => u.text && chunks.push(u.text) },
    );
    assert.match(out, /^exit 0\nfirst[\s\S]*second/);
    assert.ok(chunks.join("").includes("first"));
    assert.ok(chunks.join("").includes("second"));

    const ctl = new AbortController();
    setTimeout(() => ctl.abort(), 50);
    const started = Date.now();
    await assert.rejects(
      runCommand.run(
        { command: `"${process.execPath}" -e "setInterval(() => {}, 1000)"` },
        { cwd, signal: ctl.signal },
      ),
    );
    assert.ok(Date.now() - started < 4000, "aborting run_command must not wait for 60s timeout");
  } finally {
    await rm(cwd, { recursive: true, force: true });
  }
});

test("toAnthropicMessages merges consecutive user messages without mutating inputs", () => {
  const history = [
    { role: "user", content: [{ type: "text", text: "start" }] },
    {
      role: "assistant",
      content: [{ type: "tool_call", id: "call_1", name: "list_dir", input: {} }],
    },
    { role: "user", content: [{ type: "tool_result", callId: "call_1", content: "ok" }] },
    { role: "user", content: [{ type: "text", text: "steer instruction" }] },
  ];
  const snapshotBefore = structuredClone(history);

  const out = toAnthropicMessages(history, "claude-opus-5-5", { provider: "anthropic" });
  assert.deepEqual(
    out.map((m) => m.role),
    ["user", "assistant", "user"],
  );
  assert.deepEqual(
    out[2].content.map((b) => b.type),
    ["tool_result", "text"],
  );
  assert.equal(out[2].content[1].text, "steer instruction");
  assert.deepEqual(history, snapshotBefore, "input history must remain untouched");

  // Unrelated check: ANTHROPIC_MESSAGES_API constant remains exported
  assert.equal(ANTHROPIC_MESSAGES_API, "anthropic-messages");
});
