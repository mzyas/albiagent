import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { contextBar } from "../src/lib/context.ts";
import { formatDuration, formatTokens, truncate } from "../src/lib/format.ts";
import { decodeEntities, safeHref } from "../src/lib/markdown.ts";
import { approvalBody, editCounts, groupSummary, toolSummary } from "../src/lib/tools.ts";
import {
  activeModelContextWindow,
  addProviderBlock,
  attention,
  availablePresets,
  buildCustomProviderPayload,
  buildPresetProviderPayload,
  type CustomProviderInput,
  fetchModelsBlock,
  formatContextUsage,
  formsUsable,
  type LiveModelsState,
  liveModelsStamp,
  modelListNote,
  modelSuggestions,
  noneEffect,
  noneEffortNote,
  probeModelNote,
  providerBadge,
  selectableModels,
  thinkingEffortNote,
  thinkingEffortOptions,
  validateProviderKeySave,
} from "../src/lib/vault.ts";
import type { ProviderPreset, ProviderSecretView, SecretsStatus } from "../src/protocol.ts";
import type { WireApi } from "../src/wire.ts";

test("decodeEntities handles the entities the lexer leaves in text", () => {
  assert.equal(decodeEntities("a &amp; b &lt;c&gt; &quot;d&quot; &#39;e&#39; &#x41;"), `a & b <c> "d" 'e' A`);
  assert.equal(decodeEntities("&unknown; &#99999999999;"), "&unknown; &#99999999999;");
});

test("safeHref only lets web and mail links through", () => {
  assert.equal(safeHref("https://example.com/a?b=1"), "https://example.com/a?b=1");
  assert.equal(safeHref("mailto:a@b.c"), "mailto:a@b.c");
  assert.equal(safeHref("javascript:alert(1)"), null);
  assert.equal(safeHref("  JavaScript:alert(1)"), null);
  assert.equal(safeHref("data:text/html,x"), null);
  assert.equal(safeHref("/relative"), null);
  // An entity-encoded scheme must not slip past the check.
  assert.equal(safeHref("javascript&colon;alert(1)"), null);
});

test("toolSummary prefers the command or path", () => {
  assert.equal(toolSummary({ command: "pnpm test\nsecond line" }), "pnpm test");
  assert.equal(toolSummary({ path: "src/a.ts", contents: "x" }), "src/a.ts");
  assert.equal(toolSummary({ q: 1 }), '{"q":1}');
  assert.equal(toolSummary(undefined), "undefined");
  assert.ok(toolSummary({ q: "x".repeat(500) }).length <= 120);
});

test("approvalBody shows what will run or be written, in full up to a limit", () => {
  assert.deepEqual(approvalBody("run_command", { command: "rm -rf build" }), {
    label: "Command",
    text: "rm -rf build",
  });
  assert.deepEqual(approvalBody("run_command", { command: "make", cwd: "api/src" }), {
    label: "Command in api/src",
    text: "make",
  });
  const w = approvalBody("write_file", { path: "a.txt", contents: "y".repeat(5000) });
  assert.equal(w?.label, "a.txt");
  assert.match(w?.text ?? "", /\[1000 more characters\]$/);
  assert.equal(approvalBody("other", { a: 1 }), null);
  assert.equal(approvalBody("run_command", null), null);
});

test("formatTokens and truncate", () => {
  assert.equal(formatTokens(999), "999");
  assert.equal(formatTokens(1234), "1.2k");
  assert.equal(formatTokens(45_600), "46k");
  assert.equal(formatTokens(2_500_000), "2.5M");
  assert.equal(truncate("abcdef", 4), "abc…");
  assert.equal(truncate("abc", 4), "abc");
});

function status(over: Partial<SecretsStatus> = {}): SecretsStatus {
  return {
    enabled: true,
    state: "unlocked",
    protection: "os-keychain",
    keychain: null,
    needsUnlock: false,
    refreshPending: false,
    providerOrder: ["anthropic", "local"],
    providers: {
      anthropic: view({ id: "anthropic", configured: true, hasKey: true }),
      local: view({ id: "local", auth: "none", configured: true }),
    },
    ...over,
  } as SecretsStatus;
}

function view(over: Partial<ProviderSecretView>): ProviderSecretView {
  return {
    name: "Anthropic",
    api: "anthropic-messages",
    auth: "api-key",
    builtin: true,
    configured: false,
    hasKey: false,
    keyHint: null,
    defaultBaseURL: "https://example.test",
    defaultModel: "default-model",
    models: [],
    ...over,
  } as ProviderSecretView;
}

test("attention: a ready provider needs nothing; a missing key, locked vault or bad URL does", () => {
  assert.equal(attention(status(), "anthropic").needed, false);
  assert.equal(attention(status(), "local").needed, false);

  const noKey = status({ providers: { anthropic: view({ id: "anthropic", configured: false }) } as never });
  assert.deepEqual(attention(noKey, "anthropic"), { needed: true, reason: "No anthropic key saved" });

  assert.equal(attention(status({ state: "locked", needsUnlock: true }), "anthropic").needed, true);

  const bad = status({
    providers: {
      anthropic: view({ id: "anthropic", configured: false, hasKey: true, problem: "bad base URL" }),
    } as never,
  });
  assert.equal(attention(bad, "anthropic").reason, "bad base URL");

  // A local endpoint stays fine even if the vault is locked, unless something else is wrong.
  assert.equal(attention(status({ state: "locked" }), "local").needed, false);
  assert.equal(attention(status({ configError: "bad json" }), "local").reason, "bad json");
});

test("forms are usable once the vault is open or will open on first save", () => {
  assert.equal(formsUsable(status()), true);
  assert.equal(formsUsable(status({ state: "uninitialized", protection: "os-keychain" })), true);
  assert.equal(formsUsable(status({ state: "uninitialized", protection: "passphrase" })), false);
  assert.equal(formsUsable(status({ state: "locked" })), false);
});

test("adding a provider is blocked while the vault is locked or broken", () => {
  assert.equal(addProviderBlock(status()), "");
  assert.match(addProviderBlock(status({ needsUnlock: true })), /Unlock/);
  assert.match(addProviderBlock(status({ error: "corrupt" })), /Fix the vault/);
});

test("provider badge and model suggestions", () => {
  assert.deepEqual(providerBadge(view({ hasKey: true })), { text: "encrypted", ok: true });
  assert.deepEqual(providerBadge(view({})), { text: "not configured", ok: false });
  assert.deepEqual(providerBadge(view({ auth: "none" })), { text: "no key needed", ok: true });
  assert.deepEqual(providerBadge(view({ hasKey: true, problem: "x" })), { text: "unusable", ok: false });
  assert.deepEqual(modelSuggestions(view({ model: "mine", models: [{ id: "a" }, { id: "default-model" }] })), [
    "mine",
    "default-model",
    "a",
  ]);
  assert.deepEqual(modelSuggestions(undefined), []);
});

test("the provider's own model list replaces the shipped one, but the override and default stay", () => {
  const v = view({ model: "mine", models: [{ id: "old-1" }, { id: "old-2" }] });
  assert.deepEqual(modelSuggestions(v, [{ id: "new-1" }, { id: "default-model" }]), ["mine", "default-model", "new-1"]);
  // Nothing listed (or not asked yet) falls back to the shipped list.
  assert.deepEqual(modelSuggestions(v, []), ["mine", "default-model", "old-1", "old-2"]);
  assert.deepEqual(modelSuggestions(v, undefined), ["mine", "default-model", "old-1", "old-2"]);
});

test("modelListNote says where the suggestions come from and warns when the model in use is not offered", () => {
  const ready = (ids: string[]): LiveModelsState => ({
    status: "ready",
    models: ids.map((id) => ({ id })),
    error: "",
  });
  assert.deepEqual(modelListNote(undefined, undefined), {});
  assert.match(modelListNote(view({ configured: false }), undefined).hint ?? "", /Save a key/);
  const configured = view({ configured: true, hasKey: true });
  assert.match(modelListNote(configured, undefined).hint ?? "", /Asking the provider/);
  assert.match(
    modelListNote(configured, { status: "loading", models: [], error: "" }).hint ?? "",
    /Asking the provider/,
  );

  const failed = modelListNote(configured, { status: "failed", models: [], error: "HTTP 401" });
  assert.equal(failed.hint, undefined);
  assert.match(failed.error ?? "", /HTTP 401/);

  assert.deepEqual(modelListNote(configured, ready(["default-model", "b"])), { hint: "2 models from the provider." });
  // The override wins over the default when both are set.
  const warned = modelListNote(view({ configured: true, model: "gone" }), ready(["default-model"]));
  assert.equal(warned.hint, undefined);
  assert.match(warned.error ?? "", /gone is not in the provider's list/);
  // An empty answer proves nothing about the model in use.
  assert.equal(modelListNote(configured, ready([])).error, undefined);
});

test("a model list is only reused for the key and address it was asked with", () => {
  assert.equal(liveModelsStamp(undefined), "");
  assert.equal(liveModelsStamp(view({ configured: false })), "");
  const keyed = view({ configured: true, hasKey: true, keyHint: "…abcd", baseURL: "https://a.example/v1" });
  assert.notEqual(liveModelsStamp(keyed), "");
  assert.equal(liveModelsStamp(keyed), liveModelsStamp({ ...keyed }));
  assert.notEqual(liveModelsStamp(keyed), liveModelsStamp({ ...keyed, keyHint: "…wxyz" }));
  assert.notEqual(liveModelsStamp(keyed), liveModelsStamp({ ...keyed, baseURL: "https://b.example/v1" }));
  // A provider that needs no key is askable at once, even with nothing to tell it apart by.
  assert.notEqual(liveModelsStamp(view({ auth: "none", configured: true, keyHint: null })), "");
});

const deepseekPreset: ProviderPreset = {
  id: "deepseek",
  name: "DeepSeek",
  api: "openai-completions",
  auth: "api-key",
  baseURL: "https://api.deepseek.com/v1",
  defaultModel: "deepseek-v4-flash",
  models: [{ id: "deepseek-v4-flash" }, { id: "deepseek-v4-pro" }],
  compat: { maxTokensField: "max_tokens" },
};

test("presets that are already added are not offered again", () => {
  const ollama = { ...deepseekPreset, id: "ollama", name: "Ollama" };
  assert.deepEqual(
    availablePresets([deepseekPreset, ollama], status()).map((p) => p.id),
    ["deepseek", "ollama"],
  );
  const added = status({ providers: { anthropic: view({ id: "anthropic" }), deepseek: view({ id: "deepseek" }) } });
  assert.deepEqual(
    availablePresets([deepseekPreset, ollama], added).map((p) => p.id),
    ["ollama"],
  );
  assert.deepEqual(availablePresets([], status()), []);
});

test("the preset payload names the preset and sends only what differs from it", () => {
  const same = { id: "deepseek", baseURL: "https://api.deepseek.com/v1", defaultModel: "deepseek-v4-flash" };
  assert.deepEqual(buildPresetProviderPayload(deepseekPreset, same), { preset: "deepseek" });
  // Blank and padded values are the preset's own.
  assert.deepEqual(
    buildPresetProviderPayload(deepseekPreset, { id: " ", baseURL: "", defaultModel: " deepseek-v4-flash " }),
    {
      preset: "deepseek",
    },
  );
  assert.deepEqual(
    buildPresetProviderPayload(deepseekPreset, {
      id: " deepseek-work ",
      baseURL: " https://proxy.example.com/v1 ",
      defaultModel: "deepseek-v4-pro",
    }),
    {
      preset: "deepseek",
      id: "deepseek-work",
      baseURL: "https://proxy.example.com/v1",
      defaultModel: "deepseek-v4-pro",
    },
  );
});

const customInput: CustomProviderInput = {
  id: " deepseek ",
  name: " ",
  api: "openai-completions",
  auth: "api-key",
  baseURL: " https://api.deepseek.com/v1 ",
  defaultModel: "deepseek-v4-flash",
  extraModels: " deepseek-v4-pro, ,deepseek-v4-flash ",
  openai: { maxTokensField: "max_tokens", usageInStreaming: true, nonNullContent: false, developerRole: false },
  anthropic: { thinkingMode: "none", eagerToolInput: false, fallbacks: false, promptCaching: true },
};

test("the custom provider payload is trimmed, de-duplicated, and carries only its wire API's compat", () => {
  assert.deepEqual(buildCustomProviderPayload(customInput), {
    id: "deepseek",
    api: "openai-completions",
    auth: "api-key",
    baseURL: "https://api.deepseek.com/v1",
    defaultModel: "deepseek-v4-flash",
    models: [{ id: "deepseek-v4-flash" }, { id: "deepseek-v4-pro" }],
    compat: {
      maxTokensField: "max_tokens",
      supportsUsageInStreaming: true,
      requiresNonNullAssistantContent: false,
      supportsDeveloperRole: false,
    },
  });
  const anthropic = buildCustomProviderPayload({ ...customInput, name: "DS", api: "anthropic-messages" });
  assert.equal(anthropic.name, "DS");
  assert.deepEqual(anthropic.compat, {
    thinkingMode: "none",
    supportsEagerToolInputStreaming: false,
    supportsFallbacks: false,
    supportsPromptCaching: true,
  });
  // Caching can be switched off for an endpoint that rejects cache_control.
  const uncached = buildCustomProviderPayload({
    ...customInput,
    api: "anthropic-messages",
    anthropic: { ...customInput.anthropic, promptCaching: false },
  });
  assert.equal((uncached.compat as Record<string, unknown>).supportsPromptCaching, false);
  // The cache lifetime is sent only when one is chosen.
  assert.equal("cacheTTL" in (anthropic.compat as Record<string, unknown>), false);
  const longCache = buildCustomProviderPayload({
    ...customInput,
    api: "anthropic-messages",
    anthropic: { ...customInput.anthropic, cacheTTL: "1h" },
  });
  assert.equal((longCache.compat as Record<string, unknown>).cacheTTL, "1h");
  // The key never travels with the provider definition.
  assert.equal("apiKey" in anthropic, false);

  const google = buildCustomProviderPayload({
    ...customInput,
    id: "gem",
    name: "Gemini",
    api: "google-generative-ai",
    baseURL: "https://generativelanguage.googleapis.com/v1beta",
    defaultModel: "gemini-2.5-pro",
    extraModels: "",
    contextWindow: " 1000000 ",
    google: { includeThoughts: true, thinkingLevel: "high" },
  });
  assert.equal(google.api, "google-generative-ai");
  assert.deepEqual(google.models, [{ id: "gemini-2.5-pro", contextWindow: 1_000_000 }]);
  assert.deepEqual(google.compat, { includeThoughts: true, thinkingLevel: "high" });
  // Explicit caching is off by default and omitted unless opted into.
  const googleUnchecked = buildCustomProviderPayload({
    ...customInput,
    id: "gem-off",
    api: "google-generative-ai",
    baseURL: "https://generativelanguage.googleapis.com/v1beta",
    defaultModel: "gemini-2.5-pro",
    extraModels: "",
    google: { includeThoughts: true, thinkingLevel: "", explicitCaching: false },
  });
  assert.deepEqual(googleUnchecked.compat, { includeThoughts: true });
  const googleCached = buildCustomProviderPayload({
    ...customInput,
    id: "gem-cached",
    api: "google-generative-ai",
    baseURL: "https://generativelanguage.googleapis.com/v1beta",
    defaultModel: "gemini-2.5-pro",
    extraModels: "",
    google: { includeThoughts: true, thinkingLevel: "", explicitCaching: true },
  });
  assert.deepEqual(googleCached.compat, { includeThoughts: true, explicitCaching: true });

  const responses = buildCustomProviderPayload({
    ...customInput,
    id: "resp",
    api: "openai-responses",
    responses: { store: false, includeEncryptedReasoning: true, reasoningEffort: "medium" },
  });
  assert.equal(responses.api, "openai-responses");
  assert.deepEqual(responses.compat, {
    store: false,
    includeEncryptedReasoning: true,
    reasoningEffort: "medium",
  });
  // The developer-message switch is sent only when turned on; left off, the server decides by endpoint.
  const developer = buildCustomProviderPayload({
    ...customInput,
    id: "resp-dev",
    api: "openai-responses",
    responses: { store: false, includeEncryptedReasoning: false, reasoningEffort: "", developerInstructions: true },
  });
  assert.deepEqual(developer.compat, { store: false, includeEncryptedReasoning: false, developerInstructions: true });
});

test("activeModelContextWindow and formatContextUsage show window percentage when available", () => {
  const st = status({
    providers: {
      gem: view({
        id: "gem",
        api: "google-generative-ai",
        models: [{ id: "gemini-2.5-pro", contextWindow: 200_000 }],
      }),
    } as never,
  });
  assert.equal(activeModelContextWindow(st, "gem", "gemini-2.5-pro"), 200_000);
  assert.equal(activeModelContextWindow(st, "gem", "other"), undefined);
  // What the provider reports fills in a window nobody configured, but never overrides a configured one.
  const live = [
    { id: "other", contextWindow: 1_000_000 },
    { id: "gemini-2.5-pro", contextWindow: 123 },
  ];
  assert.equal(activeModelContextWindow(st, "gem", "other", live), 1_000_000);
  assert.equal(activeModelContextWindow(st, "gem", "gemini-2.5-pro", live), 200_000);
  assert.equal(activeModelContextWindow(st, "gem", "unlisted", live), undefined);
  assert.equal(formatContextUsage(50_000, 200_000), "50k / 200k (25%)");
  assert.equal(formatContextUsage(50_000, undefined), "50k");
});

test("formatDuration picks the unit a person reads at a glance", () => {
  assert.equal(formatDuration(-5), "0ms");
  assert.equal(formatDuration(850), "850ms");
  assert.equal(formatDuration(2140), "2.1s");
  assert.equal(formatDuration(34_400), "34s");
  assert.equal(formatDuration(125_000), "2m 05s");
});

test("contextBar spans the window when known, otherwise the larger of the estimate and the trigger", () => {
  const parts = [
    { key: "system" as const, tokens: 2000 },
    { key: "user" as const, tokens: 8000, count: 3 },
  ];
  const withWindow = contextBar({ window: 100_000, trigger: 80_000, reported: 0, estimated: 10_000, parts });
  assert.equal(withWindow.ofWindow, true);
  assert.equal(withWindow.scale, 100_000);
  assert.equal(withWindow.usedPercent, 10);
  assert.equal(withWindow.triggerPercent, 80);
  assert.deepEqual(
    withWindow.segments.map((s) => s.percent),
    [2, 8],
  );
  assert.equal(withWindow.segments[1]?.count, 3);

  const noWindow = contextBar({ window: 0, trigger: 20_000, reported: 0, estimated: 10_000, parts });
  assert.equal(noWindow.ofWindow, false);
  assert.equal(noWindow.scale, 20_000);
  assert.equal(noWindow.usedPercent, undefined);
  assert.equal(noWindow.triggerPercent, 100);

  const tiny = contextBar({
    window: 1_000_000,
    trigger: 0,
    reported: 0,
    estimated: 10,
    parts: [{ key: "system", tokens: 10 }],
  });
  assert.equal(tiny.segments[0]?.percent, 0.4, "a non-empty slice stays visible");
  assert.equal(tiny.triggerPercent, undefined);
});

test("attention requires setup when no provider is selected", () => {
  const empty = attention(status({ state: "uninitialized" }), "");
  assert.equal(empty.needed, true);
  assert.match(empty.reason, /No keys saved/);

  const locked = attention(status({ state: "locked", protection: "passphrase", needsUnlock: true }), "");
  assert.equal(locked.needed, true);
  assert.match(locked.reason, /locked/i);

  const unlockedNone = attention(status({ state: "unlocked" }), "");
  assert.equal(unlockedNone.needed, true);
  assert.match(unlockedNone.reason, /No provider configured/);
});

test("validateProviderKeySave requires default model and thinking effort when saving an API key", () => {
  assert.equal(validateProviderKeySave({ apiKey: "", model: "", thinkingEffort: "" }), "");
  assert.match(
    validateProviderKeySave({ apiKey: "sk-test", model: "", thinkingEffort: "" }),
    /default model and thinking effort/i,
  );
  assert.match(validateProviderKeySave({ apiKey: "sk-test", model: "", thinkingEffort: "high" }), /default model/i);
  assert.match(validateProviderKeySave({ apiKey: "sk-test", model: "gpt-5", thinkingEffort: "" }), /thinking effort/i);
  assert.equal(validateProviderKeySave({ apiKey: "sk-test", model: "gpt-5", thinkingEffort: "high" }), "");
  assert.equal(validateProviderKeySave({ apiKey: "sk-test", model: "gpt-5", thinkingEffort: "default" }), "");

  for (const api of ["anthropic-messages", "google-generative-ai", "openai-completions", "openai-responses"] as const) {
    assert.ok(thinkingEffortOptions(api).some((o) => o.value === "default"));
    assert.ok(thinkingEffortOptions(api).some((o) => o.value === "xhigh"));
  }
  assert.ok(thinkingEffortOptions("openai-completions").some((o) => o.value === "minimal"));
  for (const api of ["anthropic-messages", "openai-completions", "openai-responses"] as const) {
    assert.ok(thinkingEffortOptions(api).some((o) => o.value === "max"));
  }
  assert.ok(!thinkingEffortOptions("google-generative-ai").some((o) => o.value === "max"));
});

test("a saved thinking effort that the list does not offer stays selectable", () => {
  // A `<select>` without an option for its value shows another one, and the form would look as if nothing was set.
  const values = (saved?: string) => thinkingEffortOptions("google-generative-ai", saved).map((o) => o.value);
  assert.ok(!values().includes("max"));
  assert.deepEqual(values("max"), [...values(), "max"]);
  assert.deepEqual(values("high"), values());
  assert.deepEqual(values(""), values());
});

test("selectableModels prefers fetched live models over static fallback", () => {
  assert.deepEqual(selectableModels(["gpt-5", "gpt-5-mini", "gpt-5"], undefined), ["gpt-5", "gpt-5-mini"]);
  assert.deepEqual(selectableModels(["gpt-5"], []), ["gpt-5"]);
  assert.deepEqual(selectableModels(["gpt-5"], [{ id: "qwen-max" }, { id: "deepseek-v3" }]), [
    "qwen-max",
    "deepseek-v3",
  ]);
});

test("fetchModelsBlock and probeModelNote reflect form readiness and fetch state", () => {
  assert.match(fetchModelsBlock({ auth: "api-key", hasKey: true, hasBaseURL: false }), /Base URL/i);
  assert.match(fetchModelsBlock({ auth: "api-key", hasKey: false, hasBaseURL: true }), /API key/i);
  assert.equal(fetchModelsBlock({ auth: "none", hasKey: false, hasBaseURL: true }), "");
  assert.equal(fetchModelsBlock({ auth: "api-key", hasKey: true, hasBaseURL: true }), "");
  const unsavedBaseBlock = fetchModelsBlock({
    auth: "api-key",
    hasKey: true,
    hasBaseURL: true,
    unsavedBaseURLWithoutNewKey: true,
  });
  assert.match(unsavedBaseBlock, /Save the new Base URL first/);
  assert.match(
    fetchModelsBlock({
      auth: "bearer",
      hasKey: true,
      hasBaseURL: true,
      unsavedBaseURLWithoutNewKey: true,
    }),
    /Save the new Base URL first/,
  );
  assert.equal(
    fetchModelsBlock({
      auth: "none",
      hasKey: false,
      hasBaseURL: true,
      unsavedBaseURLWithoutNewKey: true,
    }),
    "",
  );
  assert.deepEqual(probeModelNote(undefined, { canFetch: false, hasFallback: true, blockReason: unsavedBaseBlock }), {
    hint: `${unsavedBaseBlock}.`,
  });

  assert.match(probeModelNote(undefined, { canFetch: true, hasFallback: false }).hint ?? "", /Fetch models/);
  assert.match(
    probeModelNote({ status: "loading", models: [], error: "" }, { canFetch: true, hasFallback: true }).hint ?? "",
    /Fetching/,
  );
  assert.match(
    probeModelNote({ status: "failed", models: [], error: "HTTP 401" }, { canFetch: true, hasFallback: true }).error ??
      "",
    /HTTP 401/,
  );
  assert.deepEqual(
    probeModelNote(
      { status: "ready", models: [{ id: "m1" }, { id: "m2" }], error: "" },
      { canFetch: true, hasFallback: false, selected: "m1" },
    ),
    { hint: "2 models fetched from the provider." },
  );
  assert.match(
    probeModelNote(
      { status: "ready", models: [{ id: "m1" }], error: "" },
      { canFetch: true, hasFallback: true, selected: "stale" },
    ).error ?? "",
    /stale is not in the fetched model list/,
  );
});

test("thinkingEffortNote: says when an Anthropic-compatible provider leaves the effort out", () => {
  const view = {
    api: "anthropic-messages" as const,
    compat: { thinkingMode: "none" as const },
    models: [
      { id: "qwen-adaptive", compat: { thinkingMode: "adaptive" as const } },
      { id: "claude-off", compat: { thinkingMode: "none" as const } },
      { id: "qwen-plain" },
    ],
  };
  assert.match(thinkingEffortNote(view, "qwen3.8-flash", "high"), /not sent to qwen3\.8-flash/);
  assert.match(thinkingEffortNote(view, "qwen-plain", "low"), /"adaptive" in providers\.json/);
  // Turning thinking off has no form that works for every vendor, so "adaptive" would not help there.
  for (const id of ["qwen-plain", "qwen-adaptive"]) {
    assert.match(thinkingEffortNote(view, id, "none"), /"none" is not sent to .*may still think\.$/);
  }
  assert.equal(thinkingEffortNote(view, "claude-haiku-5-5", "none"), "");
  // Claude models get the effort either way, and a model's own setting goes first.
  assert.equal(thinkingEffortNote(view, "anthropic/claude-haiku-5-5", "high"), "");
  assert.equal(thinkingEffortNote(view, "qwen-adaptive", "high"), "");
  assert.match(thinkingEffortNote(view, "claude-off", "high"), /not sent/);
  // Claude takes a form of "none", so there "adaptive" does help.
  const claudeOff = { ...view, models: [{ id: "claude-haiku-5-5", compat: { thinkingMode: "none" as const } }] };
  assert.match(thinkingEffortNote(claudeOff, "claude-haiku-5-5", "none"), /"adaptive" in providers\.json/);
  // The kernel knows Claude models by version, and treats the rest like any other model.
  assert.match(thinkingEffortNote(view, "claude-3-7-sonnet-latest", "high"), /not sent/);
  // The kernel sends null for a provider without a model list.
  assert.match(thinkingEffortNote({ ...view, models: null as unknown as [] }, "qwen3.8-flash", "high"), /not sent/);
  // Nothing was picked, so nothing is lost.
  assert.equal(thinkingEffortNote(view, "qwen3.8-flash", "default"), "");
  assert.equal(thinkingEffortNote(view, "qwen3.8-flash", ""), "");
  assert.equal(thinkingEffortNote(view, "", "high"), "");
  assert.equal(thinkingEffortNote({ ...view, compat: { thinkingMode: "adaptive" } }, "qwen3.8-flash", "high"), "");
  assert.equal(thinkingEffortNote({ ...view, api: "openai-completions", compat: {} }, "qwen3.8-flash", "high"), "");
});

// The kernel's tests check the same table, so the two sides cannot drift apart on these models.
test("noneEffect agrees with the kernel", () => {
  const file = new URL("../../../runtime/testdata/effort-none.json", import.meta.url);
  const table: Record<string, Record<string, string[]>> = JSON.parse(readFileSync(file, "utf8"));
  assert.deepEqual(Object.keys(table).sort(), ["anthropic-messages", "google-generative-ai", "openai-completions"]);
  for (const [api, effects] of Object.entries(table)) {
    for (const [effect, models] of Object.entries(effects)) {
      for (const id of models) {
        assert.equal(noneEffect(api as WireApi, id), effect, `${api} ${id}`);
        // Both OpenAI APIs follow one rule in the kernel.
        if (api === "openai-completions") assert.equal(noneEffect("openai-responses", id), effect, id);
      }
    }
  }
});

test("noneEffortNote: says when none does not turn thinking off", () => {
  assert.match(noneEffortNote("openai-completions", "grok-4.7", "none"), /not sent to grok-4\.7, .*may still think\.$/);
  const lowest = [
    ["openai-responses", "gpt-6.3-astra"],
    ["anthropic-messages", "claude-opus-5-5"],
    ["google-generative-ai", "gemini-3.8-flash"],
  ] as const;
  for (const [api, id] of lowest) {
    assert.match(noneEffortNote(api, id, "none"), /is sent to .* as its lowest level, .*may still think\.$/, id);
    assert.equal(noneEffortNote(api, id, "low"), "", id);
  }
  assert.equal(noneEffortNote("openai-completions", "gpt-5.2", "none"), "");
  assert.equal(noneEffortNote("openai-completions", "", "none"), "");
  // A saved provider shows the same note.
  const view = { api: "google-generative-ai" as const, compat: {}, models: [] };
  assert.equal(
    thinkingEffortNote(view, "gemini-3.8-flash", "none"),
    noneEffortNote("google-generative-ai", "gemini-3.8-flash", "none"),
  );
});

test("editCounts counts the lines an edit adds and removes, not the context around them", () => {
  const edit = (old_string: string, new_string: string, more = {}) =>
    editCounts("edit_file", { path: "a.ts", old_string, new_string, ...more });
  assert.deepEqual(edit("a\nb\nc", "a\nB\nc"), { added: 1, removed: 1 });
  assert.deepEqual(edit("a\nb", "a\nb\nc\nd"), { added: 2, removed: 0 });
  assert.deepEqual(edit("a\nb\nc", "b"), { added: 0, removed: 2 });
  // Two changes with an unchanged line between them: that line is not counted.
  assert.deepEqual(edit("a\nkeep\nb", "A\nkeep\nB"), { added: 2, removed: 2 });
  // How often it applies is only known from the result.
  assert.equal(edit("a", "b", { replace_all: true }), null);
  // Lines at both ends may match the same line of the other side; each is counted once.
  assert.deepEqual(edit("a\nb\na", "a"), { added: 0, removed: 2 });
  assert.deepEqual(edit("x\ny\nz", "x\nq\nz"), { added: 1, removed: 1 });
  assert.equal(editCounts("write_file", { path: "a.ts", contents: "x" }), null);
  assert.equal(editCounts("edit_file", { path: "a.ts" }), null);
});

test("groupSummary names the files of a block of reads, and the tools of a mixed one", () => {
  const read = (path: string) => ({ name: "read_file", input: { path } });
  assert.deepEqual(groupSummary([read("src/a.ts"), read("src/ui/b.ts")]), {
    title: "Read 2 files",
    detail: "a.ts · b.ts",
  });
  assert.deepEqual(groupSummary([read("src/a.ts"), read("src/a.ts")]), { title: "Read 1 file", detail: "a.ts" });
  assert.deepEqual(groupSummary([read("a.ts"), { name: "grep", input: { pattern: "x" } }, read("b.ts")]), {
    title: "3 read-only calls",
    detail: "read_file · grep",
  });
});
