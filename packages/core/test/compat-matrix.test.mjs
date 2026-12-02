import assert from "node:assert/strict";
import test from "node:test";
import { toAnthropicMessages, toGoogleContents, toOpenAIMessages, toOpenAIResponsesInput } from "../dist/index.js";

// These checks back the "兼容矩阵" table in the root README: change one, change the other.
// The same neutral history is rebuilt for each wire protocol and we look at what survives.

/** 1x1 transparent PNG. */
const PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==";
const THOUGHT = "SECRET-THOUGHTS";
/** Longer than any protocol allows and full of characters that are not allowed in an id. */
const LONG_ID = `toolu_01/ABC.def!${"x".repeat(70)}`;
const MISSING = "No result was recorded for this tool call.";

/** A fresh history each time: user image (one valid, one SVG), a native Anthropic turn with a thinking block,
 *  an error result carrying an image, and a tool call that never got a result. */
function history() {
  return [
    {
      role: "user",
      content: [
        { type: "text", text: "look at this" },
        { type: "image", mimeType: "image/png", data: PNG },
        { type: "image", mimeType: "image/svg+xml", data: "PHN2Zz48L3N2Zz4=" },
      ],
    },
    {
      role: "assistant",
      content: [
        { type: "text", text: "part-a" },
        { type: "text", text: "part-b" },
        { type: "tool_call", id: LONG_ID, name: "list_dir", input: { path: "." } },
      ],
      native: {
        provider: "anthropic",
        model: "claude-x",
        api: "anthropic-messages",
        payload: [
          { type: "thinking", thinking: THOUGHT, signature: "sig-1" },
          { type: "text", text: "part-a" },
          { type: "text", text: "part-b" },
          { type: "tool_use", id: LONG_ID, name: "list_dir", input: { path: "." } },
        ],
      },
    },
    {
      role: "user",
      content: [
        {
          type: "tool_result",
          callId: LONG_ID,
          content: "boom",
          isError: true,
          parts: [{ type: "image", mimeType: "image/png", data: PNG }],
        },
      ],
    },
    { role: "assistant", content: [{ type: "tool_call", id: "orphan-1", name: "list_dir", input: {} }] },
    { role: "user", content: [{ type: "text", text: "next" }] },
  ];
}

// The same history rebuilt for each protocol. None of these models matches the Anthropic turn above,
// so nothing is replayed natively.
const toAnthropic = () => toAnthropicMessages(history(), "claude-other");
const toChat = () => toOpenAIMessages("SYS", history(), "gpt-x", { provider: "openai" });
const toResponses = () => toOpenAIResponsesInput(history(), "gpt-5", { provider: "openai-responses" });
const toGoogle = () => toGoogleContents(history(), "gemini-x", { provider: "google" });

const outputs = () => ({
  anthropic: toAnthropic(),
  "openai-completions": toChat(),
  "openai-responses": toResponses(),
  google: toGoogle(),
});

/** A tool-call id that was rewritten into the portable form: legal characters only, cut to `max`. */
function assertPortableId(id, max) {
  assert.equal(id.length, max);
  assert.match(id, /^[A-Za-z0-9_-]+$/);
}

test("matrix: thinking survives only a replay by the same provider, model and wire API", () => {
  assert.ok(JSON.stringify(toAnthropicMessages(history(), "claude-x")).includes(THOUGHT), "same model replays it");
  for (const [name, out] of Object.entries(outputs())) {
    assert.ok(!JSON.stringify(out).includes(THOUGHT), `${name} must not carry another turn's thinking`);
  }
});

test("matrix: every protocol drops an unsupported image to a note and fills a missing tool result", () => {
  for (const [name, out] of Object.entries(outputs())) {
    const text = JSON.stringify(out);
    assert.ok(text.includes("[omitted image: unsupported MIME type"), `${name} notes the rejected SVG`);
    assert.ok(text.includes(MISSING), `${name} fills the tool call that has no result`);
  }
});

test("matrix: anthropic keeps text blocks apart, the error flag and the tool-result image", () => {
  const msgs = toAnthropic();
  const assistant = msgs.find((m) => m.role === "assistant");
  assert.deepEqual(
    assistant.content.filter((b) => b.type === "text").map((b) => b.text),
    ["part-a", "part-b"],
  );
  const call = assistant.content.find((b) => b.type === "tool_use");
  assertPortableId(call.id, 64);
  const result = msgs.flatMap((m) => m.content).find((b) => b.type === "tool_result" && b.tool_use_id === call.id);
  assert.equal(result.is_error, true);
  assert.ok(
    result.content.some((b) => b.type === "image"),
    "the image stays inside the tool result",
  );
});

test("matrix: openai-completions joins text, loses the error flag and moves the tool-result image", () => {
  const msgs = toChat();
  const assistant = msgs.find((m) => m.role === "assistant");
  assert.equal(assistant.content, "part-apart-b");
  assertPortableId(assistant.tool_calls[0].id, 40);
  const at = msgs.findIndex((m) => m.role === "tool");
  assert.deepEqual(Object.keys(msgs[at]).sort(), ["content", "role", "tool_call_id"]);
  assert.equal(msgs[at + 1].role, "user", "the image arrives in the user message after the tool result");
  assert.ok(msgs[at + 1].content.some((p) => p.type === "image_url"));
});

test("matrix: openai-responses joins text, loses the error flag and keeps the tool-result image", () => {
  const items = toResponses();
  const message = items.find((i) => i.type === "message" && i.role === "assistant");
  assert.equal(message.content[0].text, "part-apart-b");
  assertPortableId(items.find((i) => i.type === "function_call").call_id, 64);
  const output = items.find((i) => i.type === "function_call_output");
  assert.deepEqual(Object.keys(output).sort(), ["call_id", "output", "type"]);
  assert.ok(
    output.output.some((p) => p.type === "input_image"),
    "the image stays inside the output",
  );
});

test("matrix: google keeps text parts apart and the error flag, and puts the image after the response", () => {
  const contents = toGoogle();
  const model = contents.find((c) => c.role === "model");
  assert.deepEqual(
    model.parts.filter((p) => "text" in p).map((p) => p.text),
    ["part-a", "part-b"],
  );
  assertPortableId(model.parts.find((p) => p.functionCall).functionCall.id, 64);
  const turn = contents.find((c) => c.parts.some((p) => p.functionResponse));
  assert.deepEqual(
    turn.parts.slice(0, 2).map((p) => Object.keys(p)[0]),
    ["functionResponse", "inlineData"],
  );
  assert.deepEqual(Object.keys(turn.parts[0].functionResponse.response), ["error"]);
});
