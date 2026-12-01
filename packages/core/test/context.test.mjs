import assert from "node:assert/strict";
import test from "node:test";
import { z } from "zod";
import {
  createArtifactPack,
  defaultConvertToLlm,
  defineTool,
  estimateTokens,
  findCompactionCut,
  MemoryArtifactStore,
  ProviderRegistry,
  ScriptedProvider,
  Session,
  shouldAutoCompact,
} from "../dist/index.js";

test("transformContext and convertToLlm filter notices, normalize compaction, and do not mutate history", async () => {
  const provider = new ScriptedProvider([{ text: "reply" }]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const seenTransforms = [];
  const session = new Session({
    providers: registry,
    provider: "scripted",
    history: [
      { role: "user", kind: "compaction", content: [{ type: "text", text: "Summary so far." }] },
      { role: "assistant", kind: "notice", content: [{ type: "text", text: "UI only notice" }] },
      { role: "user", content: [{ type: "text", text: "first task" }] },
      { role: "assistant", content: [{ type: "text", text: "done" }] },
    ],
    transformContext(messages, ctx) {
      seenTransforms.push({ count: messages.length, lastContextTokens: ctx.lastContextTokens });
      return [...messages, { role: "user", kind: "notice", content: [{ type: "text", text: "transient notice" }] }];
    },
    convertToLlm(messages) {
      return defaultConvertToLlm(messages);
    },
  });

  await session.send("next question");

  assert.equal(seenTransforms[0].count, 5);
  const sent = provider.requests[0].messages;
  assert.equal(
    sent.some((m) => m.kind === "notice"),
    false,
    "notices must be stripped by defaultConvertToLlm",
  );
  assert.deepEqual(sent[0], { role: "user", content: [{ type: "text", text: "Summary so far." }] });
  assert.equal(sent.at(-1).content[0].text, "next question");
  assert.equal(session.history[0].kind, "compaction", "session.history must keep original compaction kind");
  assert.equal(session.history[1].kind, "notice");
});

test("findCompactionCut never splits tool_call from its answering tool_result", () => {
  const history = [
    { role: "user", content: [{ type: "text", text: "q1" }] },
    { role: "assistant", content: [{ type: "tool_call", id: "c1", name: "list_dir", input: {} }] },
    { role: "user", content: [{ type: "tool_result", callId: "c1", content: "ok" }] },
    { role: "assistant", content: [{ type: "text", text: "a1" }] },
    { role: "user", content: [{ type: "text", text: "q2" }] },
  ];

  // keepRecent=3 would naively slice at index 2 (between tool_call[1] and tool_result[2]); must back up to 1.
  assert.equal(findCompactionCut(history, 3), 1);
  assert.equal(findCompactionCut(history, 5), 0);
  assert.equal(
    findCompactionCut([{ role: "user", kind: "compaction", content: [{ type: "text", text: "s" }] }, history[0]], 1),
    0,
  );
});

test("manual compact supports custom summarizer and provider summary, emits history_reset, and protects canRetry", async () => {
  const provider = new ScriptedProvider([
    { text: "a1" },
    { text: "a2" },
    { text: "Model generated summary." },
    { text: "a3" },
  ]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({ providers: registry, provider: "scripted" });
  const resets = [];
  session.on((e) => {
    if (e.type === "history_reset") resets.push(e);
  });

  await session.send("q1");
  await session.send("q2");

  const emptyResult = await session.compact({ keepRecent: 10 });
  assert.equal(emptyResult.compacted, false);

  const res = await session.compact({ keepRecent: 2, instructions: "keep decisions" });
  assert.equal(res.compacted, true);
  assert.equal(res.summary, "Model generated summary.");
  assert.equal(res.droppedCount, 2);
  assert.equal(res.keptCount, 2);
  assert.equal(session.history.length, 3);
  assert.equal(session.history[0].kind, "compaction");
  assert.match(session.history[0].content[0].text, /Model generated summary\./);
  assert.equal(resets.length, 1);
  assert.equal(resets[0].reason, "compacted");
  assert.equal(resets[0].snapshot.log[0].type, "notice");
  assert.equal(
    session.snapshot().log.some((e) => e.type === "history_reset"),
    false,
    "history_reset is transient",
  );

  // Custom summarizer + canRetry=false when compacting down to only the compaction node.
  const custom = await session.compact({
    keepRecent: 0,
    summarizer: () => "Custom summary.",
  });
  assert.equal(custom.compacted, true);
  assert.equal(session.history.length, 1);
  assert.equal(session.history[0].kind, "compaction");
  assert.equal(session.canRetry, false, "compaction root must never trigger retry()");

  await session.send("q3");
  assert.equal(session.history.at(-1).content[0].text, "a3");
});

test("autoCompact triggers before model call when token threshold is reached", async () => {
  const provider = new ScriptedProvider([
    { text: "first answer" },
    { text: "second answer" },
    { text: "third answer" },
  ]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  let summarizerCalls = 0;

  const session = new Session({
    providers: registry,
    provider: "scripted",
    autoCompact: {
      maxContextTokens: 60,
      keepRecent: 2,
      summarizer() {
        summarizerCalls++;
        return "Auto summary";
      },
    },
  });

  await session.send("Turn one");
  await session.send("Turn two");
  assert.equal(summarizerCalls, 0);
  assert.equal(estimateTokens(session.history) < 60, true);

  await session.send("Long third prompt ".repeat(10));
  assert.equal(summarizerCalls, 1);
  assert.equal(session.history[0].kind, "compaction");
  assert.equal(provider.requests[2].messages[0].content[0].text, "[Compacted conversation summary]\nAuto summary");
});

test("clear and branch manage tree checkpoints without destroying older branches", async () => {
  const provider = new ScriptedProvider([{ text: "a1" }, { text: "a2" }, { text: "forked a2" }]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({ providers: registry, provider: "scripted" });
  const resets = [];
  session.on((e) => {
    if (e.type === "history_reset") resets.push(e);
  });

  await session.send("q1");
  const cpAfterTurn1 = session.treeState().headId;
  await session.send("q2");
  assert.equal(session.history.length, 4);

  session.clear();
  assert.equal(session.history.length, 0);
  assert.equal(session.canRetry, false);
  assert.match(session.snapshot().log.at(-1).text, /side effects/i);
  assert.equal(
    session.checkpoints().every((c) => !c.active),
    true,
  );

  assert.throws(() => session.branch("missing-id"), /Unknown checkpoint/);
  session.branch(cpAfterTurn1);
  assert.equal(session.history.length, 2);
  assert.equal(session.history[1].content[0].text, "a1");
  assert.equal(session.checkpoints().filter((c) => c.active).length, 2);

  await session.send("forked q2");
  assert.equal(session.history.length, 4);
  assert.equal(session.history[3].content[0].text, "forked a2");
  assert.deepEqual(
    resets.map((r) => r.reason),
    ["cleared", "branched"],
  );
});

test("MemoryArtifactStore offloads oversized tool outputs and read_artifact pages through them", async () => {
  const store = new MemoryArtifactStore();
  const payload = `${"0123456789".repeat(50)}`; // 500 chars > threshold 200
  const bigTool = defineTool({
    name: "big_tool",
    description: "emits big output",
    risk: "read",
    input: z.object({}),
    async run() {
      return payload;
    },
  });

  const provider = new ScriptedProvider([{ toolCalls: [{ name: "big_tool", input: {} }] }, { text: "got ref" }]);
  const registry = new ProviderRegistry().register("scripted", () => provider);
  const session = new Session({
    providers: registry,
    provider: "scripted",
    tools: [bigTool],
    packs: [createArtifactPack(store)],
    artifacts: store,
    artifactThreshold: 200,
  });

  await session.send("run big");

  const toolMsg = session.history.find((m) => m.role === "user" && m.content.some((p) => p.type === "tool_result"));
  const resultPart = toolMsg.content[0];
  assert.equal(resultPart.type, "tool_result");
  assert.match(resultPart.content, /output offloaded to artifact art_/);
  assert.equal(resultPart.parts?.length, 1);
  assert.equal(resultPart.parts?.[0].type, "artifact_ref");

  const artId = resultPart.parts[0].id;
  const readArtifact = session.tools.find((t) => t.name === "read_artifact");
  const slice1 = await readArtifact.run({ id: artId, offset: 0, limit: 150 }, {});
  assert.match(slice1, /chars 0-150 of 500/);
  assert.match(slice1, /offset=150/);

  const slice2 = await readArtifact.run({ id: artId, offset: 400, limit: 200 }, {});
  assert.match(slice2, /chars 400-500 of 500/);
  assert.doesNotMatch(slice2, /more available/);

  await assert.rejects(readArtifact.run({ id: "art_missing", offset: 0, limit: 100 }, {}), /Artifact not found/);
});

test("shouldAutoCompact requires minimum droppable gain and autoCompact pauses if summary fails to shrink", async () => {
  const bigMsg = (role, words) => ({ role, content: [{ type: "text", text: `${words} `.repeat(40) }] });
  const tinyTailOversized = [
    { role: "user", kind: "compaction", content: [{ type: "text", text: "Previous summary" }] },
    { role: "user", content: [{ type: "text", text: "short question" }] },
    bigMsg("assistant", "huge-reply"),
    bigMsg("user", "huge-followup"),
  ];
  assert.equal(
    shouldAutoCompact(tinyTailOversized, 0, { maxContextTokens: 60, keepRecent: 2 }).trigger,
    false,
    "skips auto-compaction when only 1 non-compaction message can be dropped",
  );

  const trivialPrefix = [
    { role: "user", content: [{ type: "text", text: "hi" }] },
    { role: "assistant", content: [{ type: "text", text: "ok" }] },
    bigMsg("user", "large-tail-1"),
    bigMsg("assistant", "large-tail-2"),
  ];
  assert.equal(
    shouldAutoCompact(trivialPrefix, 0, { maxContextTokens: 60, keepRecent: 2 }).trigger,
    false,
    "skips auto-compaction when droppable prefix tokens are below minimum gain threshold",
  );

  const readTool = defineTool({
    name: "ping_read",
    description: "read check",
    risk: "read",
    input: z.object({}),
    async run() {
      return "ok";
    },
  });
  let summarizeCount = 0;
  const provider = new ScriptedProvider([
    { toolCalls: [{ name: "ping_read", input: {} }] },
    { text: "done after tool" },
  ]);
  const session = new Session({
    providers: new ProviderRegistry().register("scripted", () => provider),
    provider: "scripted",
    tools: [readTool],
    history: [bigMsg("user", "old1"), bigMsg("assistant", "old2"), bigMsg("user", "old3"), bigMsg("assistant", "old4")],
    autoCompact: {
      maxContextTokens: 60,
      keepRecent: 2,
      summarizer() {
        summarizeCount++;
        return "Verbose summary ".repeat(80);
      },
    },
  });

  await session.send("trigger non-shrinking autoCompact");
  assert.equal(summarizeCount, 1, "must pause autoCompact for the turn if summary does not shrink history");
});
