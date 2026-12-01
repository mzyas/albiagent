import assert from "node:assert/strict";
import test from "node:test";
import {
  ANTHROPIC_MESSAGES_API,
  AnthropicProvider,
  buildAnthropicParams,
  buildGoogleParams,
  buildGoogleStreamURL,
  buildOpenAIParams,
  buildOpenAIResponsesParams,
  GOOGLE_GENERATIVE_AI_API,
  GoogleProvider,
  MAX_IMAGE_BYTES,
  OPENAI_COMPLETIONS_API,
  OPENAI_RESPONSES_API,
  OpenAIProvider,
  OpenAIResponsesProvider,
  ProviderRegistry,
  toAnthropicMessages,
  toGoogleContents,
  toOpenAIMessages,
  toOpenAIResponsesInput,
  validateImagePart,
} from "../dist/index.js";

const user = (text) => ({ role: "user", content: [{ type: "text", text }] });
const asst = (...content) => ({ role: "assistant", content });
const toolSpec = {
  name: "list_dir",
  description: "List directory",
  inputSchema: { type: "object", properties: {} },
};

test("toAnthropicMessages isolates native replay by custom provider id", () => {
  const payload = [{ type: "text", text: "NATIVE" }];
  const history = [
    user("hi"),
    {
      role: "assistant",
      content: [{ type: "text", text: "neutral" }],
      native: { provider: "anthropic-proxy", model: "claude-x", api: ANTHROPIC_MESSAGES_API, payload },
    },
    user("next"),
  ];
  assert.deepEqual(toAnthropicMessages(history, "claude-x", { provider: "anthropic-proxy" })[1].content, payload);
  assert.equal(toAnthropicMessages(history, "claude-x")[1].content[0].text, "neutral");
  assert.equal(toAnthropicMessages(history, "claude-x", { provider: "other-proxy" })[1].content[0].text, "neutral");
});

test("buildAnthropicParams respects compat toggles", () => {
  const req = { model: "claude-x", system: "sys", messages: [user("hi")], tools: [toolSpec] };

  const defaults = buildAnthropicParams(req);
  assert.equal(defaults.tools[0].eager_input_streaming, true);
  assert.equal(defaults.fallbacks, "default");
  assert.deepEqual(defaults.thinking, { type: "adaptive", display: "summarized" });
  assert.deepEqual(defaults.output_config, { effort: "high" });

  const stripped = buildAnthropicParams(req, {
    provider: "custom-ant",
    compat: { supportsEagerToolInputStreaming: false, supportsFallbacks: false, thinkingMode: "none" },
    maxTokens: 4096,
  });
  assert.equal("eager_input_streaming" in stripped.tools[0], false);
  assert.equal("fallbacks" in stripped, false);
  assert.equal("betas" in stripped, false);
  assert.equal("thinking" in stripped, false);
  assert.equal("output_config" in stripped, false);
  assert.equal(stripped.max_tokens, 4096);
});

test("OPENAI_COMPLETIONS_API and buildOpenAIParams / toOpenAIMessages honour compat flags", () => {
  assert.equal(OPENAI_COMPLETIONS_API, "openai-completions");
  const history = [
    user("go"),
    asst({ type: "tool_call", id: "c1", name: "list_dir", input: {} }),
    { role: "user", content: [{ type: "tool_result", callId: "c1", content: "ok" }] },
  ];

  const std = buildOpenAIParams(
    { model: "gpt-x", system: "sys", messages: history, tools: [toolSpec], maxTokens: 1024 },
    { provider: "openai" },
  );
  assert.equal(std.messages[0].role, "system");
  assert.equal(std.messages[2].content, null);
  assert.deepEqual(std.stream_options, { include_usage: true });
  assert.equal(std.max_completion_tokens, 1024);
  assert.equal("max_tokens" in std, false);

  const compat = buildOpenAIParams(
    { model: "deepseek-chat", system: "sys", messages: history, tools: [toolSpec], maxTokens: 2048 },
    {
      provider: "deepseek",
      compat: {
        maxTokensField: "max_tokens",
        supportsUsageInStreaming: false,
        supportsDeveloperRole: true,
        requiresNonNullAssistantContent: true,
      },
    },
  );
  assert.equal(compat.messages[0].role, "developer");
  assert.equal(compat.messages[2].content, "");
  assert.equal("stream_options" in compat, false);
  assert.equal(compat.max_tokens, 2048);
  assert.equal("max_completion_tokens" in compat, false);

  const msgs = toOpenAIMessages("sys", history, "m1", {
    provider: "custom",
    compat: { supportsDeveloperRole: true, requiresNonNullAssistantContent: true },
  });
  assert.equal(msgs[0].role, "developer");
  assert.equal(msgs[2].content, "");
});

function sseResponse(lines) {
  const body = new ReadableStream({
    start(controller) {
      controller.enqueue(new TextEncoder().encode(`${lines.join("\n")}\n`));
      controller.close();
    },
  });
  return new Response(body, { status: 200, headers: { "content-type": "text/event-stream" } });
}

test("OpenAIProvider supports custom id, auth: 'none', headers, and modelOverrides without reading env", async () => {
  const saved = process.env.OPENAI_API_KEY;
  process.env.OPENAI_API_KEY = "sk-env-should-not-leak";
  try {
    const seen = [];
    const fakeFetch = async (url, init) => {
      const headers = new Headers(init?.headers);
      seen.push({
        url: String(url),
        auth: headers.get("authorization"),
        custom: headers.get("x-custom"),
        modelHeader: headers.get("x-model"),
        body: JSON.parse(String(init?.body ?? "{}")),
      });
      return sseResponse([
        `data: ${JSON.stringify({ id: "1", object: "chat.completion.chunk", created: 0, model: "local-m", choices: [{ index: 0, delta: { content: "hi" }, finish_reason: "stop" }] })}`,
        "",
        "data: [DONE]",
        "",
      ]);
    };

    const provider = new OpenAIProvider({
      id: "ollama",
      baseURL: "http://127.0.0.1:11434/v1",
      model: "local-m",
      auth: "none",
      headers: { "x-custom": "yes" },
      compat: { supportsUsageInStreaming: false },
      modelOverrides: {
        "local-m": {
          maxTokens: 512,
          headers: { "x-model": "override" },
          compat: { maxTokensField: "max_tokens" },
        },
      },
      fetch: fakeFetch,
    });
    assert.equal(provider.id, "ollama");
    assert.equal(provider.defaultModel, "local-m");

    const deltas = [];
    const res = await provider.runTurn({ model: "local-m", system: "sys", messages: [user("hello")], tools: [] }, (e) =>
      deltas.push(e),
    );
    assert.equal(res.stopReason, "end_turn");
    assert.deepEqual(res.message.content, [{ type: "text", text: "hi" }]);
    assert.deepEqual(deltas, [{ type: "text_delta", text: "hi" }]);
    assert.equal(seen.length, 1);
    assert.equal(seen[0].auth, null);
    assert.equal(seen[0].custom, "yes");
    assert.equal(seen[0].modelHeader, "override");
    assert.equal(seen[0].body.max_tokens, 512);
    assert.equal("stream_options" in seen[0].body, false);
  } finally {
    if (saved === undefined) delete process.env.OPENAI_API_KEY;
    else process.env.OPENAI_API_KEY = saved;
  }
});

test("AnthropicProvider supports custom id, authToken, auth: 'none', and compat overrides", async () => {
  const savedKey = process.env.ANTHROPIC_API_KEY;
  const savedToken = process.env.ANTHROPIC_AUTH_TOKEN;
  process.env.ANTHROPIC_API_KEY = "sk-ant-env-should-not-leak";
  process.env.ANTHROPIC_AUTH_TOKEN = "tok-env-should-not-leak";
  try {
    const seen = [];
    const fakeFetch = async (url, init) => {
      const headers = new Headers(init?.headers);
      seen.push({
        url: String(url),
        auth: headers.get("authorization"),
        apiKey: headers.get("x-api-key"),
        custom: headers.get("x-gw"),
        body: JSON.parse(String(init?.body ?? "{}")),
      });
      return sseResponse([
        "event: message_start",
        `data: ${JSON.stringify({ type: "message_start", message: { id: "m1", type: "message", role: "assistant", content: [], model: "c1", stop_reason: null, stop_sequence: null, usage: { input_tokens: 3, output_tokens: 0 } } })}`,
        "",
        "event: content_block_start",
        `data: ${JSON.stringify({ type: "content_block_start", index: 0, content_block: { type: "text", text: "" } })}`,
        "",
        "event: content_block_delta",
        `data: ${JSON.stringify({ type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "yo" } })}`,
        "",
        "event: content_block_stop",
        `data: ${JSON.stringify({ type: "content_block_stop", index: 0 })}`,
        "",
        "event: message_delta",
        `data: ${JSON.stringify({ type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 2 } })}`,
        "",
        "event: message_stop",
        `data: ${JSON.stringify({ type: "message_stop" })}`,
        "",
      ]);
    };

    const bearerProvider = new AnthropicProvider({
      id: "ant-gw",
      baseURL: "https://gateway.example.test",
      model: "c1",
      authToken: "my-bearer-token",
      headers: { "x-gw": "v1" },
      compat: { supportsFallbacks: false, supportsEagerToolInputStreaming: false, thinkingMode: "none" },
      fetch: fakeFetch,
    });
    assert.equal(bearerProvider.id, "ant-gw");
    const res = await bearerProvider.runTurn(
      { model: "c1", system: "sys", messages: [user("hi")], tools: [toolSpec] },
      () => {},
    );
    assert.equal(res.message.native.provider, "ant-gw");
    assert.equal(res.message.native.api, ANTHROPIC_MESSAGES_API);
    assert.equal(seen[0].auth, "Bearer my-bearer-token");
    assert.equal(seen[0].apiKey, null);
    assert.equal(seen[0].custom, "v1");
    assert.equal("thinking" in seen[0].body, false);
    assert.equal("fallbacks" in seen[0].body, false);

    const noAuthProvider = new AnthropicProvider({
      id: "ant-local",
      baseURL: "http://127.0.0.1:8080",
      model: "c1",
      auth: "none",
      compat: { supportsFallbacks: false, thinkingMode: "none" },
      fetch: fakeFetch,
    });
    await noAuthProvider.runTurn({ model: "c1", system: "sys", messages: [user("hi")], tools: [] }, () => {});
    assert.equal(seen[1].auth, null);
    assert.equal(seen[1].apiKey, null);
  } finally {
    if (savedKey === undefined) delete process.env.ANTHROPIC_API_KEY;
    else process.env.ANTHROPIC_API_KEY = savedKey;
    if (savedToken === undefined) delete process.env.ANTHROPIC_AUTH_TOKEN;
    else process.env.ANTHROPIC_AUTH_TOKEN = savedToken;
  }
});

test("ProviderRegistry.unregister removes factory and cached instance", () => {
  const registry = new ProviderRegistry().register("a", () => ({
    id: "a",
    defaultModel: "m1",
    async runTurn() {
      throw new Error("unused");
    },
  }));
  assert.equal(registry.has("a"), true);
  assert.equal(registry.get("a").id, "a");
  assert.equal(registry.unregister("a"), true);
  assert.equal(registry.has("a"), false);
  assert.deepEqual(registry.ids(), []);
  assert.throws(() => registry.get("a"), /Unknown provider/);
});

const SAMPLE_PNG_B64 = Buffer.from("fake-png-bytes").toString("base64");

test("validateImagePart allows raster images and rejects SVG, URLs, invalid base64, and oversized payloads", () => {
  const ok = validateImagePart({
    mimeType: " Image/PNG ",
    data: `${SAMPLE_PNG_B64.slice(0, 4)}\n${SAMPLE_PNG_B64.slice(4)}`,
  });
  assert.equal(ok.ok, true);
  if (ok.ok) {
    assert.equal(ok.image.mimeType, "image/png");
    assert.equal(ok.image.data, SAMPLE_PNG_B64);
  }

  assert.equal(validateImagePart({ mimeType: "image/svg+xml", data: SAMPLE_PNG_B64 }).ok, false);
  assert.equal(validateImagePart({ mimeType: "image/png", data: "https://evil.example/a.png" }).ok, false);
  assert.equal(validateImagePart({ mimeType: "image/png", data: `data:image/png;base64,${SAMPLE_PNG_B64}` }).ok, false);
  assert.equal(validateImagePart({ mimeType: "image/png", data: "not-valid-base64!" }).ok, false);

  const oversizedChars = Math.ceil(((MAX_IMAGE_BYTES + 3) * 4) / 3);
  const oversized = "A".repeat(oversizedChars + ((4 - (oversizedChars % 4)) % 4));
  assert.equal(validateImagePart({ mimeType: "image/jpeg", data: oversized }).ok, false);
});

test("toAnthropicMessages and toOpenAIMessages forward valid images and degrade invalid ones", () => {
  const history = [
    asst({ type: "tool_call", id: "c1", name: "shot", input: {} }),
    {
      role: "user",
      content: [
        {
          type: "tool_result",
          callId: "c1",
          content: "captured",
          parts: [
            { type: "image", mimeType: "image/png", data: SAMPLE_PNG_B64 },
            { type: "image", mimeType: "image/svg+xml", data: SAMPLE_PNG_B64 },
          ],
        },
        { type: "text", text: "describe this" },
        { type: "image", mimeType: "image/jpeg", data: SAMPLE_PNG_B64 },
      ],
    },
  ];

  const ant = toAnthropicMessages(history, "claude-x");
  const antUser = ant[1];
  assert.equal(antUser.role, "user");
  const blocks = antUser.content;
  assert.equal(blocks[0].type, "tool_result");
  assert.deepEqual(blocks[0].content, [
    { type: "text", text: 'captured\n[omitted image: unsupported MIME type "image/svg+xml"]' },
    { type: "image", source: { type: "base64", media_type: "image/png", data: SAMPLE_PNG_B64 } },
  ]);
  assert.deepEqual(blocks[1], { type: "text", text: "describe this" });
  assert.deepEqual(blocks[2], {
    type: "image",
    source: { type: "base64", media_type: "image/jpeg", data: SAMPLE_PNG_B64 },
  });

  const oai = toOpenAIMessages("sys", history, "gpt-5");
  assert.equal(oai[2].role, "tool");
  assert.match(oai[2].content, /captured/);
  assert.match(oai[2].content, /omitted image/);
  assert.equal(oai[3].role, "user");
  assert.deepEqual(oai[3].content, [
    { type: "text", text: "describe this" },
    { type: "image_url", image_url: { url: `data:image/png;base64,${SAMPLE_PNG_B64}` } },
    { type: "image_url", image_url: { url: `data:image/jpeg;base64,${SAMPLE_PNG_B64}` } },
  ]);
});

test("OpenAIResponsesProvider handles params, SSE streaming, tool calls, images, and native encrypted reasoning replay", async () => {
  const seen = [];
  const reasoningItem = {
    type: "reasoning",
    id: "rs_1",
    summary: [{ type: "summary_text", text: "pondered" }],
    encrypted_content: "enc_blob_1",
  };
  const fnCallItem = {
    type: "function_call",
    id: "fc_1",
    call_id: "call_abc",
    name: "list_dir",
    arguments: '{"path":"."}',
    status: "completed",
  };

  const fakeFetch = async (url, init) => {
    const headers = new Headers(init?.headers);
    seen.push({
      url: String(url),
      auth: headers.get("authorization"),
      body: JSON.parse(String(init?.body ?? "{}")),
    });
    return sseResponse([
      `data: ${JSON.stringify({ type: "response.reasoning_summary_text.delta", item_id: "rs_1", output_index: 0, summary_index: 0, sequence_number: 1, delta: "pondering" })}`,
      "",
      `data: ${JSON.stringify({ type: "response.output_text.delta", item_id: "msg_1", output_index: 1, content_index: 0, sequence_number: 2, delta: "checking ", logprobs: [] })}`,
      "",
      `data: ${JSON.stringify({ type: "response.output_item.done", output_index: 0, sequence_number: 3, item: reasoningItem })}`,
      "",
      `data: ${JSON.stringify({ type: "response.output_item.done", output_index: 2, sequence_number: 4, item: fnCallItem })}`,
      "",
      `data: ${JSON.stringify({
        type: "response.completed",
        sequence_number: 5,
        response: {
          id: "resp_1",
          object: "response",
          created_at: 0,
          model: "gpt-5",
          status: "completed",
          output: [
            reasoningItem,
            {
              type: "message",
              id: "msg_1",
              role: "assistant",
              status: "completed",
              phase: "commentary",
              content: [{ type: "output_text", text: "checking ", annotations: [] }],
            },
            fnCallItem,
          ],
          usage: {
            input_tokens: 15,
            output_tokens: 7,
            total_tokens: 22,
            input_tokens_details: { cached_tokens: 4 },
            output_tokens_details: { reasoning_tokens: 2 },
          },
        },
      })}`,
      "",
    ]);
  };

  const provider = new OpenAIResponsesProvider({
    id: "oai-resp",
    baseURL: "https://resp.example/v1",
    model: "gpt-5",
    auth: "none",
    compat: { reasoningEffort: "medium", store: false, includeEncryptedReasoning: true },
    fetch: fakeFetch,
  });

  const deltas = [];
  const res = await provider.runTurn(
    {
      model: "gpt-5",
      system: "sys-prompt",
      messages: [
        {
          role: "user",
          content: [
            { type: "text", text: "hi" },
            { type: "image", mimeType: "image/png", data: SAMPLE_PNG_B64 },
          ],
        },
      ],
      tools: [toolSpec],
    },
    (e) => deltas.push(e),
  );

  assert.equal(res.stopReason, "tool_use");
  assert.deepEqual(res.usage, { inputTokens: 15, outputTokens: 7, cacheReadTokens: 4 });
  assert.deepEqual(deltas, [
    { type: "reasoning_delta", text: "pondering" },
    { type: "text_delta", text: "checking " },
  ]);
  assert.deepEqual(res.message.content, [
    { type: "text", text: "checking " },
    { type: "tool_call", id: "call_abc", name: "list_dir", input: { path: "." } },
  ]);
  assert.equal(res.message.native.api, OPENAI_RESPONSES_API);
  assert.equal(seen[0].auth, null);
  assert.equal(seen[0].body.instructions, "sys-prompt");
  assert.deepEqual(seen[0].body.include, ["reasoning.encrypted_content"]);
  assert.equal(seen[0].body.store, false);

  const followInput = toOpenAIResponsesInput(
    [
      user("hi"),
      res.message,
      {
        role: "user",
        content: [
          {
            type: "tool_result",
            callId: "call_abc",
            content: "listed",
            parts: [{ type: "image", mimeType: "image/png", data: SAMPLE_PNG_B64 }],
          },
        ],
      },
    ],
    "gpt-5",
    { provider: "oai-resp" },
  );
  assert.equal(followInput[1].type, "reasoning");
  assert.equal(followInput[1].encrypted_content, "enc_blob_1");
  assert.equal(followInput[2].phase, "commentary");
  assert.equal(followInput[3].call_id, "call_abc");
  assert.equal(followInput[4].type, "function_call_output");
  assert.equal(followInput[4].call_id, "call_abc");
  assert.equal(followInput[4].output[1].type, "input_image");

  // Replaying to another provider drops native items cleanly.
  const cross = buildOpenAIResponsesParams(
    {
      model: "gpt-5",
      system: "s",
      messages: [
        user("hi"),
        res.message,
        { role: "user", content: [{ type: "tool_result", callId: "call_abc", content: "ok" }] },
      ],
      tools: [],
    },
    { provider: "other-provider" },
  );
  assert.equal(
    cross.input.some((item) => item.type === "reasoning"),
    false,
  );
});

test("GoogleProvider builds URLs/headers, streams thoughts + calls, and isolates thoughtSignature replay", async () => {
  const saved = process.env.GEMINI_API_KEY;
  process.env.GEMINI_API_KEY = "AIza-env-leak-must-not-use";
  try {
    assert.equal(
      buildGoogleStreamURL("https://proxy.example/v1beta/?api-version=2025", "models/gemini-2.5-pro"),
      "https://proxy.example/v1beta/models/gemini-2.5-pro:streamGenerateContent?api-version=2025&alt=sse",
    );

    const seen = [];
    const fakeFetch = async (url, init) => {
      const headers = new Headers(init?.headers);
      seen.push({
        url: String(url),
        apiKey: headers.get("x-goog-api-key"),
        auth: headers.get("authorization"),
        body: JSON.parse(String(init?.body ?? "{}")),
      });
      return sseResponse([
        `data: ${JSON.stringify({
          candidates: [{ content: { role: "model", parts: [{ text: "step 1 ", thought: true }, { text: "hi " }] } }],
        })}`,
        "",
        `data: ${JSON.stringify({
          candidates: [
            {
              content: {
                role: "model",
                parts: [
                  { text: "there" },
                  { functionCall: { name: "list_dir", args: { path: "." } }, thoughtSignature: "sig_xyz" },
                ],
              },
              finishReason: "STOP",
            },
          ],
          usageMetadata: {
            promptTokenCount: 20,
            candidatesTokenCount: 8,
            thoughtsTokenCount: 3,
            cachedContentTokenCount: 5,
          },
        })}`,
        "",
      ]);
    };

    const provider = new GoogleProvider({
      id: "gem-1",
      baseURL: "https://generativelanguage.googleapis.com/v1beta",
      model: "gemini-2.5-pro",
      apiKey: "AIza-vault-key",
      compat: { thinkingLevel: "high", includeThoughts: true },
      fetch: fakeFetch,
    });

    const events = [];
    const res = await provider.runTurn(
      { model: "gemini-2.5-pro", system: "be brief", messages: [user("go")], tools: [toolSpec] },
      (e) => events.push(e),
    );
    assert.equal(seen[0].apiKey, "AIza-vault-key");
    assert.equal(seen[0].auth, null);
    assert.equal(seen[0].body.generationConfig.thinkingConfig.thinkingLevel, "HIGH");
    assert.equal(seen[0].body.tools[0].functionDeclarations[0].parametersJsonSchema.type, "object");
    assert.deepEqual(events, [
      { type: "reasoning_delta", text: "step 1 " },
      { type: "text_delta", text: "hi " },
      { type: "text_delta", text: "there" },
    ]);
    assert.equal(res.stopReason, "tool_use");
    assert.deepEqual(res.usage, { inputTokens: 20, outputTokens: 11, cacheReadTokens: 5 });
    assert.equal(res.message.native.api, GOOGLE_GENERATIVE_AI_API);
    assert.deepEqual(res.message.content, [
      { type: "text", text: "hi there" },
      { type: "tool_call", id: "gemini_call_1", name: "list_dir", input: { path: "." } },
    ]);

    const follow = toGoogleContents(
      [
        user("go"),
        res.message,
        {
          role: "user",
          content: [
            {
              type: "tool_result",
              callId: "gemini_call_1",
              content: "dir ok",
              parts: [{ type: "image", mimeType: "image/png", data: SAMPLE_PNG_B64 }],
            },
          ],
        },
        user("continue"),
      ],
      "gemini-2.5-pro",
      { provider: "gem-1" },
    );
    assert.equal(follow[1].role, "model");
    assert.equal(follow[1].parts.at(-1).thoughtSignature, "sig_xyz");
    // Merged user turn (tool result + image + follow-up text)
    assert.equal(follow[2].role, "user");
    assert.deepEqual(follow[2].parts[0].functionResponse, { name: "list_dir", response: { output: "dir ok" } });
    assert.equal(follow[2].parts[1].inlineData.data, SAMPLE_PNG_B64);
    assert.equal(follow[2].parts[2].text, "continue");

    // Non-native fallback adds call id consistently
    const rebuilt = buildGoogleParams(
      {
        model: "gemini-2.5-pro",
        system: "s",
        messages: [
          user("go"),
          res.message,
          { role: "user", content: [{ type: "tool_result", callId: "gemini_call_1", content: "dir ok" }] },
        ],
        tools: [],
      },
      { provider: "other-gem" },
    );
    assert.equal(JSON.stringify(rebuilt).includes("thoughtSignature"), false);
    assert.equal(rebuilt.contents[2].parts[0].functionResponse.id, "gemini_call_1");

    // auth: "none" must omit credentials even when GEMINI_API_KEY is present in env
    const noAuth = new GoogleProvider({
      id: "gem-local",
      baseURL: "http://127.0.0.1:8000/v1beta",
      model: "gemini-2.5-pro",
      auth: "none",
      fetch: fakeFetch,
    });
    await noAuth.runTurn({ model: "gemini-2.5-pro", system: "", messages: [user("ping")], tools: [] }, () => {});
    assert.equal(seen[1].apiKey, null);
    assert.equal(seen[1].auth, null);
  } finally {
    if (saved === undefined) delete process.env.GEMINI_API_KEY;
    else process.env.GEMINI_API_KEY = saved;
  }
});
