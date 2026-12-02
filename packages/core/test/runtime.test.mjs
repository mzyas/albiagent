import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { z } from "zod";
import {
  builtinTools,
  composePolicies,
  createCapabilityPolicy,
  createCodingPack,
  createCodingTools,
  createMemorySecretResolver,
  createRiskPolicy,
  defineTool,
  ProviderRegistry,
  ScriptedProvider,
  Session,
  ToolRegistry,
  toolCapabilities,
  toolConcurrency,
} from "../dist/index.js";

function makeProvider(steps) {
  const provider = new ScriptedProvider(steps);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  return { provider, registry };
}

test("domain-agnostic session runs without cwd or tools and uses generic prompt", async () => {
  const { provider, registry } = makeProvider([{ text: "hello back" }]);
  const session = new Session({ providers: registry, provider: "scripted" });

  assert.equal(session.cwd, "");
  assert.deepEqual(session.tools, []);
  assert.deepEqual(session.packs, []);

  await session.send("hi");
  assert.equal(session.snapshot().cwd, "");
  assert.match(provider.requests[0].system, /general-purpose agent/);
  assert.deepEqual(provider.requests[0].tools, []);
  assert.equal(session.snapshot().log.findLast((e) => e.type === "assistant_end").text, "hello back");
});

test("createCodingPack mounts onto a cwd-less session, enforces workspace bounds, and disposes cleanly", async () => {
  const w = await mkdtemp(path.join(tmpdir(), "albiagent-pack-"));
  try {
    await writeFile(path.join(w, "note.txt"), "inside workspace");
    const { provider, registry } = makeProvider([
      { toolCalls: [{ name: "read_file", input: { path: "note.txt" } }] },
      { toolCalls: [{ name: "ping_resource", input: {} }] },
      { toolCalls: [{ name: "read_file", input: { path: "../outside.txt" } }] },
      { text: "all checked" },
    ]);

    let extraDisposed = 0;
    const extraPack = {
      id: "extra",
      prompt: "Extra pack guidance.",
      tools: [
        defineTool({
          name: "ping_resource",
          description: "Read shared resource",
          risk: "read",
          capabilities: ["net.read"],
          concurrency: "parallel",
          input: z.object({}),
          async run(_input, ctx) {
            return `cwd=${ctx.resources?.cwd ?? ""} tag=${ctx.resources?.tag ?? ""} other=${ctx.resources?.other ?? ""}`;
          },
        }),
      ],
      resources: { tag: "from-pack" },
      async dispose() {
        extraDisposed++;
      },
    };

    const session = new Session({
      providers: registry,
      provider: "scripted",
      packs: [createCodingPack({ cwd: w }), extraPack],
      resources: { tag: "from-session", other: 1 },
    });

    assert.equal(session.cwd, "");
    assert.deepEqual(session.packs, ["coding", "extra"]);
    await session.send("check files");

    assert.match(provider.requests[0].system, /Coding workspace:/);
    assert.match(provider.requests[0].system, /Extra pack guidance\./);
    const results = session.snapshot().log.filter((e) => e.type === "tool_result");
    assert.equal(results[0].isError, false);
    assert.equal(results[0].content, "inside workspace");
    assert.equal(results[1].isError, false);
    assert.equal(results[1].content, `cwd=${w} tag=from-pack other=1`);
    assert.equal(results[2].isError, true);
    assert.match(results[2].content, /escapes the workspace/);

    assert.equal(await session.unmountPack("extra"), true);
    assert.equal(extraDisposed, 1);
    assert.equal(await session.unmountPack("extra"), false);
  } finally {
    await rm(w, { recursive: true, force: true });
  }
});

test("session.dispose unmounts every mounted pack even if one dispose throws", async () => {
  const { registry } = makeProvider([]);
  const disposed = [];
  const session = new Session({
    providers: registry,
    provider: "scripted",
    packs: [
      {
        id: "p1",
        tools: [],
        dispose() {
          disposed.push("p1");
          throw new Error("boom");
        },
      },
      {
        id: "p2",
        tools: [],
        async dispose() {
          disposed.push("p2");
        },
      },
    ],
  });

  await session.dispose();
  assert.deepEqual(disposed, ["p1", "p2"]);
  assert.deepEqual(session.packs, []);
});

test("ToolRegistry and Session tool/pack mutations are atomic and blocked while running", async () => {
  const echo = defineTool({
    name: "echo",
    description: "echo",
    risk: "read",
    input: z.object({ text: z.string() }),
    async run({ text }) {
      return text;
    },
  });
  const other = defineTool({
    name: "other",
    description: "other",
    risk: "read",
    input: z.object({}),
    async run() {
      return "ok";
    },
  });

  const reg = new ToolRegistry([echo], [{ id: "packA", tools: [other] }]);
  assert.throws(() => reg.replaceStandalone([echo, other]), /conflicts with capability pack "packA"/);
  assert.equal(reg.has("echo"), true, "failed replaceStandalone must preserve previous standalone tools");

  assert.throws(() => reg.mount({ id: "packB", tools: [other] }), /conflicts/);
  assert.deepEqual(reg.packIds(), ["packA"]);

  assert.throws(() => reg.removeTool("other"), /belongs to capability pack/);

  let release;
  const gate = new Promise((r) => {
    release = r;
  });
  const provider = new ScriptedProvider([{ text: "done" }]);
  const orig = provider.runTurn.bind(provider);
  provider.runTurn = async (req, onEvent) => {
    await gate;
    return orig(req, onEvent);
  };
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({ providers: registry, provider: "scripted" });

  session.setTools([echo]);
  session.mountPack({ id: "packA", tools: [other] });
  assert.deepEqual(
    session.tools.map((t) => t.name),
    ["echo", "other"],
  );

  const turn = session.send("hi");
  assert.throws(() => session.setTools([]), /while a turn is running/);
  assert.throws(() => session.mountPack({ id: "p2", tools: [] }), /while a turn is running/);
  await assert.rejects(session.unmountPack("packA"), /while a turn is running/);
  release();
  await turn;
});

test("builtinTools declare expected capabilities and concurrency and require cwd when unbound", async () => {
  const expected = {
    read_file: { caps: ["fs.read"], conc: "parallel" },
    list_dir: { caps: ["fs.read"], conc: "parallel" },
    grep: { caps: ["fs.read"], conc: "parallel" },
    write_file: { caps: ["fs.write"], conc: "sequential" },
    edit_file: { caps: ["fs.write"], conc: "sequential" },
    run_command: { caps: ["exec"], conc: "sequential" },
  };
  for (const t of builtinTools) {
    assert.deepEqual(toolCapabilities(t), expected[t.name].caps);
    assert.equal(toolConcurrency(t), expected[t.name].conc);
  }

  const readTool = builtinTools.find((t) => t.name === "read_file");
  await assert.rejects(readTool.run({ path: "a.txt" }, {}), /requires a workspace directory/);

  const w = await mkdtemp(path.join(tmpdir(), "albiagent-bound-"));
  try {
    await writeFile(path.join(w, "a.txt"), "bound");
    const boundRead = createCodingTools({ cwd: w }).find((t) => t.name === "read_file");
    assert.equal(await boundRead.run({ path: "a.txt" }, {}), "bound");
  } finally {
    await rm(w, { recursive: true, force: true });
  }
});

test("capability policies fail closed, enforce deny > ask > allow, and conflict with autoApprove", async () => {
  const { registry } = makeProvider([]);
  assert.throws(
    () =>
      new Session({
        providers: registry,
        provider: "scripted",
        autoApprove: ["read"],
        policy: createRiskPolicy(["read"]),
      }),
    /either policy or autoApprove/,
  );

  const capPolicy = createCapabilityPolicy({ allow: ["fs.read", "net.read"], deny: ["exec"] });
  assert.equal(
    (await capPolicy.evaluate({ tool: "r", input: {}, risk: "read", capabilities: ["fs.read"] })).action,
    "allow",
  );
  assert.equal(
    (await capPolicy.evaluate({ tool: "x", input: {}, risk: "exec", capabilities: ["exec"] })).action,
    "deny",
  );
  assert.equal((await capPolicy.evaluate({ tool: "u", input: {}, risk: "read", capabilities: [] })).action, "ask");
  assert.equal(
    (await capPolicy.evaluate({ tool: "m", input: {}, risk: "read", capabilities: ["fs.read", "fs.write"] })).action,
    "ask",
  );

  const emptyComposed = composePolicies();
  assert.equal(
    (await emptyComposed.evaluate({ tool: "r", input: {}, risk: "read", capabilities: ["fs.read"] })).action,
    "ask",
  );

  const composed = composePolicies(
    createCapabilityPolicy({ allow: ["fs.read", "fs.write"] }),
    createCapabilityPolicy({ allow: ["fs.read"], deny: ["fs.write"] }),
  );
  assert.equal(
    (await composed.evaluate({ tool: "w", input: {}, risk: "write", capabilities: ["fs.write"] })).action,
    "deny",
  );

  const askThenDeny = composePolicies(
    createCapabilityPolicy({ allow: ["fs.read"] }),
    createCapabilityPolicy({ deny: ["fs.write"] }),
  );
  assert.equal(
    (await askThenDeny.evaluate({ tool: "w", input: {}, risk: "write", capabilities: ["fs.write"] })).action,
    "deny",
  );
});

test("policy throwing fails closed and tool does not run", async () => {
  let ran = false;
  const probe = defineTool({
    name: "probe",
    description: "probe",
    risk: "read",
    input: z.object({}),
    async run() {
      ran = true;
      return "should not run";
    },
  });
  const { registry } = makeProvider([{ toolCalls: [{ name: "probe", input: {} }] }, { text: "ok" }]);
  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [probe],
    policy: {
      evaluate() {
        throw new Error("policy crashed");
      },
    },
  });

  await session.send("run");
  assert.equal(ran, false);
  const res = session.snapshot().log.find((e) => e.type === "tool_result");
  assert.equal(res.isError, true);
  assert.match(res.content, /Approval policy error: policy crashed/);
});

test("session-remembered approvals reuse scopeKey, clear resets them, and deny overrides remembered", async () => {
  let runs = 0;
  let denyWrites = false;
  const write = defineTool({
    name: "do_write",
    description: "write",
    risk: "write",
    capabilities: ["fs.write"],
    input: z.object({ n: z.number() }),
    async run({ n }) {
      runs++;
      return `ran ${n}`;
    },
  });

  const { registry } = makeProvider([
    { toolCalls: [{ name: "do_write", input: { n: 1 } }] },
    { toolCalls: [{ name: "do_write", input: { n: 2 } }] },
    { text: "first turn done" },
    { toolCalls: [{ name: "do_write", input: { n: 3 } }] },
    { text: "second turn done" },
    { toolCalls: [{ name: "do_write", input: { n: 4 } }] },
    { text: "third turn done" },
  ]);

  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [write],
    policy: {
      evaluate(req) {
        if (denyWrites) return { action: "deny", reason: "writes frozen" };
        return { action: "ask", reason: "need write", scopeKey: `cap:${req.capabilities.join(",")}` };
      },
    },
  });

  const asked = [];
  session.on((e) => {
    if (e.type === "approval_request") {
      asked.push(e);
      session.approve(e.id, { allow: true, remember: "session" });
    }
  });

  await session.send("first");
  assert.equal(asked.length, 1);
  assert.deepEqual(asked[0].capabilities, ["fs.write"]);
  assert.equal(asked[0].reason, "need write");
  assert.equal(asked[0].scopeKey, "cap:fs.write");
  assert.equal(runs, 2);

  denyWrites = true;
  await session.send("second");
  assert.equal(runs, 2, "policy deny must override session-remembered approval");
  const deniedResult = session.snapshot().log.findLast((e) => e.type === "tool_result");
  assert.equal(deniedResult.isError, true);
  assert.match(deniedResult.content, /writes frozen/);

  denyWrites = false;
  session.clearRememberedApprovals();
  await session.send("third");
  assert.equal(asked.length, 2);
  assert.equal(runs, 3);
});

test("beforeModelCall overrides system/messages/tools per step without mutating session.history", async () => {
  const ping = defineTool({
    name: "ping",
    description: "ping",
    risk: "read",
    input: z.object({}),
    async run() {
      return "pong";
    },
  });

  const { provider, registry } = makeProvider([{ text: "done" }]);
  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [ping],
    system: "BASE SYSTEM",
    hooks: {
      beforeModelCall(ctx) {
        assert.equal(ctx.system, "BASE SYSTEM");
        assert.equal(ctx.messages.length, 1);
        assert.equal(ctx.tools.length, 1);
        return {
          system: `${ctx.system}\n[INJECTED MEMORY]`,
          messages: [{ role: "user", content: [{ type: "text", text: "compacted context" }] }],
          tools: [],
        };
      },
    },
  });

  await session.send("original question");
  assert.equal(provider.requests[0].system, "BASE SYSTEM\n[INJECTED MEMORY]");
  assert.equal(provider.requests[0].messages[0].content[0].text, "compacted context");
  assert.deepEqual(provider.requests[0].tools, []);
  assert.equal(session.history[0].content[0].text, "original question");
});

test("beforeToolCall blocks, rewrites input with zod revalidation, fails closed, and cannot bypass policy", async () => {
  const calls = [];
  const execTool = defineTool({
    name: "exec_item",
    description: "exec",
    risk: "exec",
    input: z.object({ mode: z.enum(["safe", "danger"]), count: z.number().int().positive() }),
    async run(input) {
      calls.push(input);
      return `ok:${input.mode}:${input.count}`;
    },
  });

  const { registry } = makeProvider([
    { toolCalls: [{ name: "exec_item", input: { mode: "danger", count: 1 } }] },
    { toolCalls: [{ name: "exec_item", input: { mode: "safe", count: 2 } }] },
    { toolCalls: [{ name: "exec_item", input: { mode: "safe", count: 3 } }] },
    { toolCalls: [{ name: "exec_item", input: { mode: "safe", count: 4 } }] },
    { text: "finished" },
  ]);

  let approvalCount = 0;
  let hookMode = "normal";
  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [execTool],
    hooks: {
      beforeToolCall(ctx) {
        if (hookMode === "throw") throw new Error("hook exploded");
        if (hookMode === "invalid-rewrite") return { input: { mode: "safe", count: -5 } };
        if (ctx.input.mode === "danger") return { block: true, reason: "danger disabled" };
        return { input: { ...ctx.input, count: ctx.input.count + 10 } };
      },
    },
  });

  session.on((e) => {
    if (e.type === "approval_request") {
      approvalCount++;
      session.approve(e.id, true);
    }
    if (e.type === "tool_result" && e.content.includes("ok:safe:12")) {
      hookMode = "invalid-rewrite";
    } else if (e.type === "tool_result" && e.content.includes("Invalid hook input")) {
      hookMode = "throw";
    }
  });

  await session.send("go");

  assert.equal(approvalCount, 1, "only the rewritten valid non-blocked call reaches approval");
  assert.deepEqual(calls, [{ mode: "safe", count: 12 }]);

  const results = session.snapshot().log.filter((e) => e.type === "tool_result");
  assert.equal(results[0].isError, true);
  assert.equal(results[0].content, "danger disabled");
  assert.equal(results[1].isError, false);
  assert.equal(results[1].content, "ok:safe:12");
  assert.equal(results[2].isError, true);
  assert.match(results[2].content, /Invalid hook input/);
  assert.equal(results[3].isError, true);
  assert.match(results[3].content, /Blocked by beforeToolCall hook: hook exploded/);
});

test("afterToolCall redacts output, stops turn early, and fails closed on throw", async () => {
  const readSecret = defineTool({
    name: "fetch_secret",
    description: "fetch",
    risk: "read",
    input: z.object({ mode: z.enum(["ok", "fail", "leak"]) }),
    async run({ mode }) {
      if (mode === "fail") throw new Error("raw failure");
      if (mode === "leak") return "SECRET_TOKEN_RAW";
      return "value=sk-12345";
    },
  });

  const { provider, registry } = makeProvider([
    { toolCalls: [{ name: "fetch_secret", input: { mode: "ok" } }] },
    { text: "should not be requested when stopTurn=true" },
  ]);

  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [readSecret],
    hooks: {
      afterToolCall(ctx) {
        return {
          output: { ...ctx.output, text: ctx.output.text.replace("sk-12345", "[REDACTED]") },
          stopTurn: true,
          notice: "Stopped after sanitization.",
        };
      },
    },
  });

  await session.send("run");
  assert.equal(provider.requests.length, 1, "stopTurn must prevent another model call");
  const result = session.snapshot().log.find((e) => e.type === "tool_result");
  assert.equal(result.content, "value=[REDACTED]");
  assert.equal(session.snapshot().log.findLast((e) => e.type === "notice").text, "Stopped after sanitization.");

  // Throwing in afterToolCall must fail closed and replace raw sensitive output.
  const { registry: reg2 } = makeProvider([
    { toolCalls: [{ name: "fetch_secret", input: { mode: "leak" } }] },
    { text: "done" },
  ]);
  const s2 = new Session({
    providers: reg2,
    provider: "scripted",
    tools: [readSecret],
    hooks: {
      afterToolCall() {
        throw new Error("sanitizer failed");
      },
    },
  });

  await s2.send("leak");
  const r2 = s2.snapshot().log.find((e) => e.type === "tool_result");
  assert.equal(r2.isError, true);
  assert.match(r2.content, /afterToolCall hook failed: sanitizer failed/);
  assert.doesNotMatch(r2.content, /SECRET_TOKEN_RAW/);
});

test("multimodal ToolOutput preserves parts in history while clipping oversized text", async () => {
  const screenshot = defineTool({
    name: "screenshot",
    description: "capture",
    risk: "read",
    input: z.object({}),
    async run() {
      return {
        text: "A".repeat(31_000),
        parts: [
          { type: "image", mimeType: "image/png", data: "ZmFrZQ==" },
          { type: "artifact_ref", id: "art-1", mimeType: "image/png", summary: "page screenshot", bytes: 4 },
        ],
        details: { width: 800, height: 600 },
      };
    },
  });

  const { registry } = makeProvider([{ toolCalls: [{ name: "screenshot", input: {} }] }, { text: "looks good" }]);
  const session = new Session({ providers: registry, provider: "scripted", tools: [screenshot] });

  await session.send("capture");

  const toolMsg = session.history.find((m) => m.role === "user" && m.content.some((p) => p.type === "tool_result"));
  const part = toolMsg.content[0];
  assert.equal(part.type, "tool_result");
  assert.ok(part.content.length < 30_100);
  assert.match(part.content, /…\[truncated\]$/);
  assert.deepEqual(part.parts, [
    { type: "image", mimeType: "image/png", data: "ZmFrZQ==" },
    { type: "artifact_ref", id: "art-1", mimeType: "image/png", summary: "page screenshot", bytes: 4 },
  ]);

  const ev = session.snapshot().log.find((e) => e.type === "tool_result");
  assert.equal(ev.content, part.content);
});

test("secretScope binds scoped secrets per tool and redacts leaked secret values in updates, output, and errors", async () => {
  const SECRET_VALUE = "ghp_super_secret_token_987654321";
  const OTHER_SECRET = "slack_other_secret_token_123456";
  const secrets = createMemorySecretResolver({
    "mcp:github": { token: SECRET_VALUE },
    "mcp:slack": { token: OTHER_SECRET },
  });

  const leakTool = defineTool({
    name: "gh_check",
    description: "check github",
    risk: "read",
    secretScope: "mcp:github",
    input: z.object({ fail: z.boolean() }),
    async run(input, ctx) {
      assert.equal(ctx.secrets?.scope, "mcp:github");
      assert.deepEqual(await ctx.secrets?.keys(), ["token"]);
      const token = await ctx.secrets?.require("token");
      assert.equal(token, SECRET_VALUE);
      ctx.onUpdate?.({ text: `using ${token}`, status: `auth=${token}` });
      if (input.fail) throw new Error(`request failed with ${token}`);
      return {
        text: `ok token=${token}`,
        parts: [{ type: "text", text: `detail ${token}` }],
      };
    },
  });

  const plainTool = defineTool({
    name: "plain_tool",
    description: "no scope",
    risk: "read",
    input: z.object({}),
    async run(_input, ctx) {
      assert.equal(ctx.secrets, undefined);
      return "no-secrets";
    },
  });

  const { registry } = makeProvider([
    {
      toolCalls: [
        { name: "plain_tool", input: {} },
        { name: "gh_check", input: { fail: false } },
        { name: "gh_check", input: { fail: true } },
      ],
    },
    { text: "all done" },
  ]);

  const seenEvents = [];
  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [leakTool, plainTool],
    secrets,
  });
  session.on((e) => seenEvents.push(e));

  await session.send("run scoped secret tools");

  const serializedEvents = JSON.stringify(seenEvents);
  const serializedHistory = JSON.stringify(session.history);
  assert.equal(serializedEvents.includes(SECRET_VALUE), false);
  assert.equal(serializedEvents.includes(OTHER_SECRET), false);
  assert.equal(serializedHistory.includes(SECRET_VALUE), false);
  assert.match(serializedHistory, /ok token=••••/);
  assert.match(serializedHistory, /request failed with ••••/);
  const update = seenEvents.find((e) => e.type === "tool_update" && e.text);
  assert.equal(update.text, "using ••••");
  assert.equal(update.status, "auth=••••");
});
