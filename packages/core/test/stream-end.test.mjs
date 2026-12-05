import assert from "node:assert/strict";
import { once } from "node:events";
import http from "node:http";
import test from "node:test";
import { GoogleProvider, OpenAIProvider, OpenAIResponsesProvider, ProviderRegistry, Session } from "../dist/index.js";

// A response that closes cleanly before its protocol's end marker is a cut-off answer, not a finished turn.

/** A local SSE server: each request gets the next list of events. `hold` leaves the response open. */
async function sseServer(t, replies, { hold = false } = {}) {
  const server = http.createServer((req, res) => {
    req.resume();
    res.writeHead(200, { "content-type": "text/event-stream" });
    for (const event of replies.shift() ?? []) {
      res.write(`data: ${typeof event === "string" ? event : JSON.stringify(event)}\n\n`);
    }
    if (!hold) res.end();
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => {
    server.closeAllConnections();
    server.close();
  });
  return `http://127.0.0.1:${server.address().port}/v1`;
}

const chatChunk = (delta, finish_reason = null) => ({
  id: "c1",
  object: "chat.completion.chunk",
  created: 0,
  model: "m",
  choices: [{ index: 0, delta, finish_reason }],
});
const responsesDelta = (delta) => ({
  type: "response.output_text.delta",
  item_id: "msg_1",
  output_index: 0,
  content_index: 0,
  sequence_number: 1,
  delta,
  logprobs: [],
});
const googleText = (text) => ({ candidates: [{ content: { role: "model", parts: [{ text }] } }] });

const openai = (baseURL) => new OpenAIProvider({ baseURL, auth: "none" });
const responses = (baseURL) => new OpenAIResponsesProvider({ baseURL, auth: "none" });
const google = (baseURL) => new GoogleProvider({ baseURL, auth: "none" });

const run = (provider, onEvent = () => {}, signal) =>
  provider.runTurn(
    {
      model: "m",
      system: "s",
      messages: [{ role: "user", content: [{ type: "text", text: "hi" }] }],
      tools: [],
      signal,
    },
    onEvent,
  );

const protocols = [
  {
    name: "openai-completions",
    make: openai,
    partial: chatChunk({ content: "half" }),
    error: /without a finish_reason/,
  },
  {
    name: "openai-responses",
    make: responses,
    partial: responsesDelta("half"),
    error: /without response\.completed or response\.incomplete/,
  },
  { name: "google-generative-ai", make: google, partial: googleText("half"), error: /without a finishReason/ },
];

for (const { name, make, partial, error } of protocols) {
  test(`${name}: a stream that ends before its end marker fails the turn`, async (t) => {
    const provider = make(await sseServer(t, [[partial]]));
    const events = [];
    await assert.rejects(
      run(provider, (e) => events.push(e)),
      error,
    );
    assert.deepEqual(events, [{ type: "text_delta", text: "half" }], "the text had already streamed");
  });

  test(`${name}: aborting mid-stream rejects as an abort, not as a cut-off stream`, async (t) => {
    const provider = make(await sseServer(t, [[partial]], { hold: true }));
    const abort = new AbortController();
    await assert.rejects(
      run(provider, () => abort.abort(), abort.signal),
      { name: "AbortError" },
    );
  });
}

// The index of a streamed tool call comes from the server. A negative one used to drop the call without
// a word; the Go runtime has the same limits.
test("openai-completions: a tool call index out of range fails the turn", async (t) => {
  const call = (index) =>
    chatChunk({ tool_calls: [{ index, id: "t1", type: "function", function: { name: "x", arguments: "{}" } }] });
  for (const index of [-1, 10_001]) {
    const provider = openai(await sseServer(t, [[call(index), chatChunk({}, "tool_calls")]]));
    await assert.rejects(run(provider), new RegExp(`out of range index ${index}`));
  }
  const provider = openai(await sseServer(t, [[call(10_000), chatChunk({}, "tool_calls")]]));
  const res = await run(provider);
  assert.deepEqual(res.message.content, [{ type: "tool_call", id: "t1", name: "x", input: {} }]);
});

// The openai SDK consumes `[DONE]` itself, so the adapter cannot tell it from a connection that just closed.
test("openai-completions: [DONE] does not stand in for a finish_reason", async (t) => {
  const provider = openai(await sseServer(t, [[chatChunk({ content: "half" }), "[DONE]"]]));
  await assert.rejects(run(provider), /without a finish_reason/);
});

test("openai-completions: a finish_reason ends the turn even without [DONE]", async (t) => {
  const provider = openai(await sseServer(t, [[chatChunk({ content: "whole" }), chatChunk({}, "stop")]]));
  const res = await run(provider);
  assert.equal(res.stopReason, "end_turn");
  assert.deepEqual(res.message.content, [{ type: "text", text: "whole" }]);
});

test("openai-responses: response.incomplete also ends the turn", async (t) => {
  const incomplete = {
    type: "response.incomplete",
    sequence_number: 2,
    response: { id: "r1", status: "incomplete", incomplete_details: { reason: "max_output_tokens" }, output: [] },
  };
  const provider = responses(await sseServer(t, [[responsesDelta("long"), incomplete]]));
  const res = await run(provider);
  assert.equal(res.stopReason, "max_tokens");
  assert.deepEqual(res.message.content, [{ type: "text", text: "long" }]);
});

test("google-generative-ai: a blocked prompt has no candidate to finish and is not a cut-off stream", async (t) => {
  const blocked = { promptFeedback: { blockReason: "SAFETY" }, usageMetadata: { promptTokenCount: 4 } };
  const provider = google(await sseServer(t, [[blocked], [blocked, googleText("half")]]));
  const res = await run(provider);
  assert.equal(res.stopReason, "other");
  assert.deepEqual(res.message.content, []);
  assert.equal(res.usage.inputTokens, 4);
  await assert.rejects(run(provider), /without a finishReason/, "once a candidate starts, it has to finish");
});

test("a cut-off answer stays out of history and the turn can be retried", async (t) => {
  const baseURL = await sseServer(t, [
    [chatChunk({ content: "half" })],
    [chatChunk({ content: "whole" }), chatChunk({}, "stop")],
  ]);
  const registry = new ProviderRegistry().register("openai", () => openai(baseURL));
  const session = new Session({ providers: registry, provider: "openai" });
  t.after(() => session.dispose());

  await session.send("hi");
  assert.deepEqual(
    session.history.map((m) => m.role),
    ["user"],
  );
  assert.match(session.snapshot().log.findLast((e) => e.type === "error").message, /without a finish_reason/);
  assert.equal(session.canRetry, true);

  await session.retry();
  assert.deepEqual(session.history.at(-1).content, [{ type: "text", text: "whole" }]);
});
