import { createSignal, For, Match, Switch } from "solid-js";
import {
  addProviderBlock,
  buildCustomProviderPayload,
  type CustomProviderInput,
  fetchModelsBlock,
  formsUsable,
  PROVIDER_ID_PATTERN,
  probeModelNote,
  selectableModels,
  thinkingEffortOptions,
  validateProviderKeySave,
} from "../lib/vault.ts";
import type { SecretsStatus, ThinkingEffort } from "../protocol.ts";
import { createModelProbe } from "../state/models.ts";
import { addProvider, createSecretSignal, keysMsg } from "../state/secrets.ts";
import { Button, Checkbox, Field, Select } from "../ui/index.ts";
import { ModelSelect } from "./ModelSelect.tsx";

/**
 * The form for a provider that fits no preset: the wire API, endpoint and compat toggles by hand. It lives in
 * the "Add provider" picker, which closes (and so discards this form's state) when `onSaved` is called.
 */
export function CustomProviderForm(props: { status: SecretsStatus; onSaved: (savedId: string) => void }) {
  const [id, setId] = createSignal("");
  const [name, setName] = createSignal("");
  const [wire, setWire] = createSignal<CustomProviderInput["api"]>("openai-completions");
  const [auth, setAuth] = createSignal<CustomProviderInput["auth"]>("api-key");
  const [baseURL, setBaseURL] = createSignal("");
  const [defaultModel, setDefaultModel] = createSignal("");
  const [extraModels, setExtraModels] = createSignal("");
  const [contextWindow, setContextWindow] = createSignal("");
  const [maxTokensField, setMaxTokensField] = createSignal("max_completion_tokens");
  const [usageInStreaming, setUsageInStreaming] = createSignal(true);
  const [nonNullContent, setNonNullContent] = createSignal(false);
  const [developerRole, setDeveloperRole] = createSignal(false);
  const [thinkingMode, setThinkingMode] = createSignal("none");
  const [eagerToolInput, setEagerToolInput] = createSignal(false);
  const [fallbacks, setFallbacks] = createSignal(false);
  const [promptCaching, setPromptCaching] = createSignal(true);
  const [cacheTTL, setCacheTTL] = createSignal("");
  const [developerInstructions, setDeveloperInstructions] = createSignal(false);
  const [respStore, setRespStore] = createSignal(false);
  const [respEncrypted, setRespEncrypted] = createSignal(false);
  const [respEffort, setRespEffort] = createSignal("");
  const [googleThoughts, setGoogleThoughts] = createSignal(true);
  const [googleThinkingLevel, setGoogleThinkingLevel] = createSignal("");
  const [googleExplicitCaching, setGoogleExplicitCaching] = createSignal(false);
  const [thinkingEffort, setThinkingEffort] = createSignal("");
  const [key, setKey] = createSecretSignal();

  const blocked = () => addProviderBlock(props.status);
  const vaultUsable = () => formsUsable(props.status);
  // The server refuses new providers while the vault is locked or can't be opened: a key stored under
  // the same ID before could not be cleared.
  const keyRowHidden = () => auth() === "none" || !vaultUsable();

  const effectiveKey = () => (auth() === "none" ? "" : key().trim());
  const probe = createModelProbe(() => `${wire()}|${auth()}|${baseURL().trim()}|${effectiveKey()}`);
  const modelOptions = () => selectableModels([], probe.current()?.models);
  const fetchBlock = () =>
    fetchModelsBlock({
      auth: auth(),
      hasKey: effectiveKey() !== "",
      hasBaseURL: baseURL().trim() !== "",
    });
  const modelNote = () =>
    probeModelNote(probe.current(), {
      canFetch: fetchBlock() === "",
      hasFallback: false,
      selected: defaultModel().trim(),
    });

  async function fetchModels() {
    if (fetchBlock() !== "") return;
    const fetched = await probe.run({
      api: wire(),
      auth: auth(),
      baseURL: baseURL().trim(),
      ...(effectiveKey() ? { apiKey: effectiveKey() } : {}),
    });
    if (
      fetched &&
      fetched.length > 0 &&
      defaultModel().trim() &&
      !fetched.some((m) => m.id === defaultModel().trim())
    ) {
      setDefaultModel("");
    }
  }

  function onWireChange(nextWire: CustomProviderInput["api"]) {
    setWire(nextWire);
    if (thinkingEffort() && !thinkingEffortOptions(nextWire).some((o) => o.value === thinkingEffort())) {
      setThinkingEffort("");
    }
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const apiKey = effectiveKey();
    const effectiveEffort = vaultUsable() ? thinkingEffort().trim() : "";
    const validationErr = validateProviderKeySave({
      apiKey,
      model: defaultModel(),
      thinkingEffort: effectiveEffort,
    });
    if (validationErr) {
      keysMsg(validationErr, true);
      return;
    }
    const payload = buildCustomProviderPayload({
      id: id(),
      name: name(),
      api: wire(),
      auth: auth(),
      baseURL: baseURL(),
      defaultModel: defaultModel(),
      extraModels: extraModels(),
      contextWindow: contextWindow(),
      openai: {
        maxTokensField: maxTokensField(),
        usageInStreaming: usageInStreaming(),
        nonNullContent: nonNullContent(),
        developerRole: developerRole(),
      },
      anthropic: {
        thinkingMode: thinkingMode(),
        eagerToolInput: eagerToolInput(),
        fallbacks: fallbacks(),
        promptCaching: promptCaching(),
        cacheTTL: cacheTTL(),
      },
      responses: {
        store: respStore(),
        includeEncryptedReasoning: respEncrypted(),
        reasoningEffort: respEffort(),
        developerInstructions: developerInstructions(),
      },
      google: {
        includeThoughts: googleThoughts(),
        thinkingLevel: googleThinkingLevel(),
        explicitCaching: googleExplicitCaching(),
      },
    });
    // A key typed before switching the authentication to "none" is not sent.
    const savedId = String(payload.id);
    const saved = await addProvider(payload, savedId, apiKey, {
      model: defaultModel().trim(),
      thinkingEffort: effectiveEffort as ThinkingEffort | "",
    });
    if (saved) props.onSaved(savedId);
  }

  return (
    <form class="stack" onSubmit={submit}>
      <div class="grid2">
        <Field
          id="cp-id"
          label="Provider ID"
          value={id()}
          onInput={setId}
          placeholder="e.g. deepseek, ollama"
          pattern={PROVIDER_ID_PATTERN}
          required
        />
        <Field
          id="cp-name"
          label="Display name (optional)"
          value={name()}
          onInput={setName}
          placeholder="e.g. DeepSeek"
        />
      </div>
      <div class="grid2">
        <Field id="cp-api" label="Wire API">
          <Select
            id="cp-api"
            value={wire()}
            onChange={(e) => onWireChange(e.currentTarget.value as CustomProviderInput["api"])}
          >
            <option value="openai-completions">openai-completions</option>
            <option value="openai-responses">openai-responses</option>
            <option value="anthropic-messages">anthropic-messages</option>
            <option value="google-generative-ai">google-generative-ai</option>
          </Select>
        </Field>
        <Field id="cp-auth" label="Authentication">
          <Select
            id="cp-auth"
            value={auth()}
            onChange={(e) => setAuth(e.currentTarget.value as CustomProviderInput["auth"])}
          >
            <option value="api-key">API key (vault)</option>
            <option value="bearer">Bearer token (vault)</option>
            <option value="none">None (local endpoint)</option>
          </Select>
        </Field>
      </div>
      <Field
        id="cp-base"
        label="Base URL"
        type="url"
        value={baseURL()}
        onInput={setBaseURL}
        placeholder="https://api.deepseek.com/v1"
        required
      />
      <Field
        id="cp-key"
        label="API key (optional — saved encrypted in vault)"
        type="password"
        value={key()}
        onInput={setKey}
        placeholder="leave blank to set later"
        hidden={keyRowHidden()}
      />
      <div class="model-effort-row" data-single={!vaultUsable() ? "true" : undefined}>
        <ModelSelect
          id="cp-model"
          value={defaultModel()}
          onChange={setDefaultModel}
          models={modelOptions()}
          manualPlaceholder="Fetch models or enter model ID…"
          hint={modelNote().hint}
          error={modelNote().error}
          required
          onFetch={() => void fetchModels()}
          fetching={probe.current()?.status === "loading"}
          fetchDisabled={fetchBlock() !== ""}
          fetchTitle={fetchBlock() || "Queries the endpoint's /models list using the Base URL and API key above."}
        />
        <Field id="cp-effort" label="Thinking effort" hidden={!vaultUsable()}>
          <Select id="cp-effort" value={thinkingEffort()} onChange={(e) => setThinkingEffort(e.currentTarget.value)}>
            <option value="" selected={thinkingEffort() === ""}>
              Select effort…
            </option>
            <For each={thinkingEffortOptions(wire())}>
              {(opt) => (
                <option value={opt.value} selected={opt.value === thinkingEffort()}>
                  {opt.label}
                </option>
              )}
            </For>
          </Select>
        </Field>
      </div>
      <div class="grid2">
        <Field
          id="cp-models"
          label="Extra models (comma-separated)"
          value={extraModels()}
          onInput={setExtraModels}
          placeholder="e.g. deepseek-v4-pro"
        />
        <Field
          id="cp-context-window"
          label="Context window (optional tokens)"
          value={contextWindow()}
          onInput={setContextWindow}
          placeholder="e.g. 200000"
          pattern="[1-9][0-9]*"
        />
      </div>
      <Switch>
        <Match when={wire() === "anthropic-messages"}>
          <div class="stack">
            <Field id="cp-thinking" label="Thinking mode">
              <Select id="cp-thinking" value={thinkingMode()} onChange={(e) => setThinkingMode(e.currentTarget.value)}>
                <option value="none">none (compatible default)</option>
                <option value="adaptive">adaptive</option>
              </Select>
            </Field>
            <Checkbox checked={eagerToolInput()} onChange={setEagerToolInput}>
              Eager tool input streaming (beta)
            </Checkbox>
            <Checkbox checked={fallbacks()} onChange={setFallbacks}>
              Enable Anthropic fallbacks
            </Checkbox>
            <Checkbox checked={promptCaching()} onChange={setPromptCaching}>
              Prompt caching (send cache_control; turn off if the endpoint rejects it)
            </Checkbox>
            <Field id="cp-cache-ttl" label="Cache lifetime of the system prompt (optional)">
              <Select id="cp-cache-ttl" value={cacheTTL()} onChange={(e) => setCacheTTL(e.currentTarget.value)}>
                <option value="">provider default</option>
                <option value="5m">5 minutes</option>
                <option value="1h">1 hour (cache writes cost more)</option>
              </Select>
            </Field>
          </div>
        </Match>
        <Match when={wire() === "openai-responses"}>
          <div class="stack">
            <Field id="cp-resp-effort" label="Reasoning effort (optional)">
              <Select id="cp-resp-effort" value={respEffort()} onChange={(e) => setRespEffort(e.currentTarget.value)}>
                <option value="">endpoint default</option>
                <option value="low">low</option>
                <option value="medium">medium</option>
                <option value="high">high</option>
              </Select>
            </Field>
            <Checkbox checked={respStore()} onChange={setRespStore}>
              Persist responses server-side (store)
            </Checkbox>
            <Checkbox checked={respEncrypted()} onChange={setRespEncrypted}>
              Include encrypted reasoning for multi-turn ZDR replay
            </Checkbox>
            <Checkbox checked={developerInstructions()} onChange={setDeveloperInstructions}>
              Send the system prompt as a developer message (api.openai.com does this by itself)
            </Checkbox>
          </div>
        </Match>
        <Match when={wire() === "google-generative-ai"}>
          <div class="stack">
            <Field id="cp-google-thinking" label="Thinking level (optional)">
              <Select
                id="cp-google-thinking"
                value={googleThinkingLevel()}
                onChange={(e) => setGoogleThinkingLevel(e.currentTarget.value)}
              >
                <option value="">model default</option>
                <option value="minimal">minimal</option>
                <option value="low">low</option>
                <option value="medium">medium</option>
                <option value="high">high</option>
              </Select>
            </Field>
            <Checkbox checked={googleThoughts()} onChange={setGoogleThoughts}>
              Include thought summaries
            </Checkbox>
            <Checkbox checked={googleExplicitCaching()} onChange={setGoogleExplicitCaching}>
              Explicit context caching (cachedContents; billed for storage, off by default)
            </Checkbox>
          </div>
        </Match>
        <Match when={wire() === "openai-completions"}>
          <div class="stack">
            <Field id="cp-max-tokens" label="Max tokens parameter">
              <Select
                id="cp-max-tokens"
                value={maxTokensField()}
                onChange={(e) => setMaxTokensField(e.currentTarget.value)}
              >
                <option value="max_completion_tokens">max_completion_tokens (default)</option>
                <option value="max_tokens">max_tokens (legacy / DeepSeek / local)</option>
              </Select>
            </Field>
            <Checkbox checked={usageInStreaming()} onChange={setUsageInStreaming}>
              Request usage in streaming (stream_options)
            </Checkbox>
            <Checkbox checked={nonNullContent()} onChange={setNonNullContent}>
              Send empty string instead of null for tool-only assistant turns
            </Checkbox>
            <Checkbox checked={developerRole()} onChange={setDeveloperRole}>
              Send system prompt as developer role
            </Checkbox>
          </div>
        </Match>
      </Switch>
      <div class="actions">
        <Button type="submit" variant="primary" disabled={blocked() !== ""} title={blocked()}>
          Save custom provider
        </Button>
      </div>
    </form>
  );
}
