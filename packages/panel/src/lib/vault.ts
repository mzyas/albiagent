import type {
  LiveModel,
  PresetProviderBody,
  ProviderAuthMode,
  ProviderCompat,
  ProviderPreset,
  ProviderSecretView,
  SecretsStatus,
  ThinkingEffort,
  WireApi,
} from "../wire.ts";
import { formatTokens } from "./format.ts";

export function describeVault(s: SecretsStatus): string {
  if (s.error) return s.error;
  const holder = s.keychain ?? "your OS credential store";
  if (s.state === "uninitialized") {
    return s.protection === "os-keychain"
      ? `No keys saved yet. They will be encrypted with a key held by ${holder}.`
      : "No keys saved yet. No OS credential store is available here, so choose a passphrase (at least 8 characters) to protect them.";
  }
  if (s.state === "locked") return "The vault is locked. Enter its passphrase to use the saved keys.";
  return s.protection === "passphrase"
    ? "Keys are encrypted with your passphrase."
    : `Keys are encrypted with a key held by ${holder}.`;
}

/** True when keys can be saved right now (the vault is open, or will open on first save). */
export function formsUsable(s: SecretsStatus): boolean {
  return s.state === "unlocked" || (s.state === "uninitialized" && s.protection === "os-keychain");
}

/** Why a custom provider can't be added right now, or "" if it can. The server refuses these too. */
export function addProviderBlock(s: SecretsStatus): string {
  if (s.needsUnlock) return "Unlock the vault before adding a provider";
  if (s.error) return "Fix the vault before adding a provider: it can't be opened";
  return "";
}

/** Whether the active provider needs the user to do something, and a one-line reason. */
export function attention(s: SecretsStatus, currentProvider: string): { needed: boolean; reason: string } {
  if (!currentProvider) {
    const reason =
      s.configError ||
      s.error ||
      (s.state !== "unlocked" ? describeVault(s) : "No provider configured. Add an API key or provider in Settings.");
    return { needed: true, reason };
  }
  const current = s.providers[currentProvider];
  const needsVault = current?.auth !== "none";
  const needed =
    Boolean(s.error || s.configError || current?.problem) ||
    (needsVault && (s.state !== "unlocked" || !current?.configured));
  if (!needed) return { needed, reason: "" };
  const reason =
    s.configError ??
    current?.problem ??
    (s.state === "unlocked" ? `No ${currentProvider} key saved` : describeVault(s));
  return { needed, reason };
}

export interface ThinkingEffortOption {
  value: ThinkingEffort;
  label: string;
}

/**
 * Valid thinking effort choices for a provider wire API. A `saved` value that is not one of them (the kernel takes any
 * effort for any API) comes last, so that a form shows what is in effect.
 */
export function thinkingEffortOptions(api: WireApi, saved = ""): readonly ThinkingEffortOption[] {
  const offered = offeredThinkingEfforts(api);
  if (!saved || offered.some((o) => o.value === saved)) return offered;
  return [...offered, { value: saved as ThinkingEffort, label: `${saved} (saved)` }];
}

function offeredThinkingEfforts(api: WireApi): readonly ThinkingEffortOption[] {
  switch (api) {
    case "anthropic-messages":
      return [
        { value: "default", label: "Default (auto)" },
        { value: "none", label: "None (off)" },
        { value: "low", label: "Low" },
        { value: "medium", label: "Medium" },
        { value: "high", label: "High" },
        { value: "xhigh", label: "XHigh" },
        { value: "max", label: "Max" },
      ];
    case "google-generative-ai":
      return [
        { value: "default", label: "Default (auto)" },
        { value: "none", label: "None (off)" },
        { value: "minimal", label: "Minimal" },
        { value: "low", label: "Low" },
        { value: "medium", label: "Medium" },
        { value: "high", label: "High" },
        { value: "xhigh", label: "XHigh" },
      ];
    default:
      return [
        { value: "default", label: "Default (auto)" },
        { value: "none", label: "None (off)" },
        { value: "minimal", label: "Minimal" },
        { value: "low", label: "Low" },
        { value: "medium", label: "Medium" },
        { value: "high", label: "High" },
        { value: "xhigh", label: "XHigh" },
        { value: "max", label: "Max" },
      ];
  }
}

/**
 * What the kernel makes of the effort "none" for a model: thinking is "off", nothing is sent and the model may think
 * ("unsent"), or its "lowest" level is sent because it has no way to turn thinking off.
 */
export type NoneEffect = "off" | "unsent" | "lowest";

/**
 * Repeats the kernel's rules in `runtime/internal/provider/thinking.go`. Both sides are tested against
 * `runtime/testdata/effort-none.json`.
 */
export function noneEffect(api: WireApi, model: string): NoneEffect {
  const id = model.trim().toLowerCase().split("/").at(-1) ?? "";
  switch (api) {
    case "anthropic-messages":
      return claudeNoneEffect(id);
    case "google-generative-ai":
      if (/^gemini-(?:1[.-]|2\.0)/.test(id)) return "off";
      return id.startsWith("gemini-2.5") && !id.includes("pro") ? "off" : "lowest";
    default:
      return openAINoneEffect(id);
  }
}

const OPENAI_ALWAYS_THINKING = ["gpt-6-astra", "gpt-6.1-sol", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.3-astra"];

function openAINoneEffect(id: string): NoneEffect {
  if (OPENAI_ALWAYS_THINKING.includes(id.replace(/-\d{4}-\d{2}-\d{2}$/, ""))) return "lowest";
  // These never think.
  if (/^(?:gpt-[34]|chatgpt-4o|gpt-5-chat)/.test(id)) return "off";
  if (/^deepseek-(?:v(?:[4-9]|\d\d)|flash)/.test(id)) return "off";
  const [, major, minor] = /^gpt-(\d+)(?:\.(\d+))?(?:$|[-_])/.exec(id) ?? [];
  return Number(major) > 5 || (Number(major) === 5 && Number(minor ?? 0) >= 1) ? "off" : "unsent";
}

/** The Claude versions that can go without thinking. */
const CLAUDE_OFF: Record<string, string[]> = {
  opus: ["4.5", "4.6", "4.7", "4.8", "5.0"],
  sonnet: ["4.5", "4.6", "5.0", "5.5"],
  haiku: ["4.5", "5.5"],
};

/** "unsent" also means that the kernel does not know the model as a Claude. */
function claudeNoneEffect(id: string): NoneEffect {
  if (id.includes("claude-mythos-preview")) return "lowest";
  const [, family = "", major, minor] =
    /claude-(opus|sonnet|haiku|fable|mythos)-(\d+)(?:[-.](\d{1,2}))?(?:$|\D)/.exec(id) ?? [];
  const version = `${Number(major)}.${Number(minor ?? 0)}`;
  if (CLAUDE_OFF[family]?.includes(version)) return "off";
  const alwaysThinks = family === "opus" ? version === "5.5" : /^(?:fable|mythos)$/.test(family) && Number(major) === 5;
  return alwaysThinks ? "lowest" : "unsent";
}

/**
 * Says when the picked thinking effort does not do what it says for `model`, or "". An Anthropic-compatible provider
 * with thinkingMode "none" (what custom ones start with) gets thinking fields only for Claude models; a model's own
 * thinkingMode goes before the provider's. The kernel decides this in `resolveAnthropicThinkingEffort`.
 */
export function thinkingEffortNote(
  view: Pick<ProviderSecretView, "api" | "compat" | "models">,
  model: string,
  effort: string,
): string {
  if (view.api === "anthropic-messages" && model && effort && effort !== "default") {
    const claude = noneEffect(view.api, model) !== "unsent";
    const own = thinkingModeOf((view.models ?? []).find((m) => m.id === model)?.compat);
    const off = own ? own === "none" : thinkingModeOf(view.compat) === "none" && !claude;
    // For models other than Claude, "none" is not sent under "adaptive" either, so they get the note for "none".
    if (off && (claude || effort !== "none")) {
      return `Thinking effort is not sent to ${model}: its thinkingMode is "none", so the model uses its own default. If the endpoint takes thinking settings, set thinkingMode to "adaptive" in providers.json.`;
    }
  }
  return noneEffortNote(view.api, model, effort);
}

/** Says when the effort "none" does not turn thinking off for `model`, or "". */
export function noneEffortNote(api: WireApi, model: string, effort: string): string {
  if (effort !== "none" || !model) return "";
  switch (noneEffect(api, model)) {
    case "unsent":
      return `Thinking effort "none" is not sent to ${model}, so the model may still think.`;
    case "lowest":
      return `Thinking effort "none" is sent to ${model} as its lowest level, so the model may still think.`;
    default:
      return "";
  }
}

function thinkingModeOf(compat: ProviderCompat | undefined) {
  return compat && "thinkingMode" in compat ? compat.thinkingMode : undefined;
}

/**
 * Validates provider credential save: saving an API key requires an explicit default model and thinking effort
 * for that provider.
 */
export function validateProviderKeySave(input: { apiKey: string; model: string; thinkingEffort: string }): string {
  if (!input.apiKey.trim()) return "";
  const hasModel = input.model.trim() !== "";
  const hasEffort = input.thinkingEffort.trim() !== "";
  if (!hasModel && !hasEffort) {
    return "Set a default model and thinking effort before saving the API key.";
  }
  if (!hasModel) return "Set a default model before saving the API key.";
  if (!hasEffort) return "Select a thinking effort before saving the API key.";
  return "";
}

export function providerBadge(view: ProviderSecretView): { text: string; ok: boolean } {
  // Something other than the key keeps it from working, e.g. a base URL that fails the checks.
  if (view.problem) return { text: "unusable", ok: false };
  if (view.auth === "none") return { text: "no key needed", ok: true };
  return { text: view.hasKey ? "encrypted" : "not configured", ok: view.hasKey };
}

/**
 * Model IDs available to choose from in provider forms. When the provider's live model list has been fetched
 * (non-empty), it replaces the static fallback list so stale built-in defaults do not clutter proxy lists.
 */
export function selectableModels(fallback: readonly string[], live?: readonly LiveModel[]): string[] {
  const source = live && live.length > 0 ? live.map((m) => m.id) : fallback;
  const ids = new Set<string>();
  for (const id of source) {
    const trimmed = id.trim();
    if (trimmed) ids.add(trimmed);
  }
  return [...ids];
}

/** Why "Fetch models" is disabled for a provider form, or "" when it can probe right now. */
export function fetchModelsBlock(input: {
  auth: ProviderAuthMode;
  hasKey: boolean;
  hasBaseURL: boolean;
  unsavedBaseURLWithoutNewKey?: boolean;
}): string {
  if (!input.hasBaseURL) return "Enter a Base URL first";
  if (input.auth !== "none" && input.unsavedBaseURLWithoutNewKey) {
    return "Save the new Base URL first, or enter an API key to probe it";
  }
  if (input.auth !== "none" && !input.hasKey) return "Enter or save an API key first";
  return "";
}

/** Hint or error shown under the Default model picker based on live fetch status. */
export function probeModelNote(
  live: LiveModelsState | undefined,
  opts: { canFetch: boolean; hasFallback: boolean; selected?: string; blockReason?: string },
): { hint?: string; error?: string } {
  if (live?.status === "loading") return { hint: "Fetching models from the provider…" };
  if (live?.status === "failed") {
    return {
      error: opts.hasFallback
        ? `Could not fetch models (${live.error}). Showing built-in list.`
        : `Could not fetch models (${live.error}).`,
    };
  }
  if (live?.status === "ready") {
    if (live.models.length === 0) {
      return {
        hint: opts.hasFallback
          ? "Provider returned an empty model list. Showing built-in list."
          : "Provider returned an empty model list. Enter a model ID.",
      };
    }
    if (opts.selected && !live.models.some((m) => m.id === opts.selected)) {
      // Only a warning: not every endpoint lists all it serves, so the form keeps the ID.
      return { error: `${opts.selected} is not in the fetched model list. Pick a model from the list.` };
    }
    return { hint: `${live.models.length} models fetched from the provider.` };
  }
  if (opts.canFetch) {
    return {
      hint: opts.hasFallback
        ? "Click Fetch models to load the provider's live model list."
        : "Click Fetch models to load available models from this endpoint.",
    };
  }
  if (opts.blockReason?.startsWith("Save the new Base URL")) {
    return { hint: `${opts.blockReason}.` };
  }
  return {
    hint: opts.hasFallback
      ? "Enter an API key and click Fetch models to load the provider's live list."
      : "Enter Base URL and API key, then click Fetch models.",
  };
}

/**
 * Model IDs worth suggesting for a provider: its override, its default, then the models it lists. What the
 * provider itself reports (`live`) replaces the shipped list when there is any: that one may be stale.
 */
export function modelSuggestions(view: ProviderSecretView | undefined, live?: readonly LiveModel[]): string[] {
  if (!view) return [];
  const ids = new Set<string>();
  if (view.model) ids.add(view.model);
  if (view.defaultModel) ids.add(view.defaultModel);
  for (const m of live && live.length > 0 ? live : (view.models ?? [])) ids.add(m.id);
  return [...ids];
}

/** What the page knows about a provider's own model list: asked, answered, or refused. */
export interface LiveModelsState {
  status: "loading" | "ready" | "failed";
  models: LiveModel[];
  error: string;
}

/**
 * Changes when the key or address a provider's model list was asked with changes, and is empty while it cannot be
 * asked yet (no key). A list remembered under another stamp is out of date.
 */
export function liveModelsStamp(view: ProviderSecretView | undefined): string {
  return view?.configured ? `${view.keyHint ?? ""}|${view.baseURL ?? ""}` : "";
}

/**
 * The line under the model box, as the `hint` and `error` props of its field: where the suggestions come from,
 * and a warning when the list could not be had or does not offer the model in use.
 */
export function modelListNote(
  view: ProviderSecretView | undefined,
  live: LiveModelsState | undefined,
): { hint?: string; error?: string } {
  if (!view) return {};
  if (!view.configured) return { hint: "Save a key to see the provider's own model list." };
  if (!live || live.status === "loading") return { hint: "Asking the provider for its models…" };
  if (live.status === "failed") {
    return { error: `Could not get the provider's model list (${live.error}). These are built-in suggestions.` };
  }
  const inUse = view.model || view.defaultModel;
  if (inUse && live.models.length > 0 && !live.models.some((m) => m.id === inUse)) {
    return { error: `${inUse} is not in the provider's list. Pick one of the suggestions.` };
  }
  return { hint: `${live.models.length} models from the provider.` };
}

export interface CustomProviderInput {
  id: string;
  name: string;
  api: "openai-completions" | "openai-responses" | "anthropic-messages" | "google-generative-ai";
  auth: "api-key" | "bearer" | "none";
  baseURL: string;
  defaultModel: string;
  extraModels: string;
  contextWindow?: string;
  openai: { maxTokensField: string; usageInStreaming: boolean; nonNullContent: boolean; developerRole: boolean };
  anthropic: {
    thinkingMode: string;
    eagerToolInput: boolean;
    fallbacks: boolean;
    promptCaching: boolean;
    /** "" keeps the provider's default. */
    cacheTTL?: string;
  };
  responses?: {
    store: boolean;
    includeEncryptedReasoning: boolean;
    reasoningEffort: string;
    developerInstructions?: boolean;
  };
  google?: { includeThoughts: boolean; thinkingLevel: string; explicitCaching?: boolean };
}

/**
 * The `contextWindow` for `modelId` on `providerId`: the one configured for it, else the one the provider
 * reports (`live`), if either says.
 */
export function activeModelContextWindow(
  status: SecretsStatus | null | undefined,
  providerId: string,
  modelId: string,
  live?: readonly LiveModel[],
): number | undefined {
  if (!status || !providerId || !modelId) return undefined;
  return (
    status.providers[providerId]?.models.find((m) => m.id === modelId)?.contextWindow ??
    live?.find((m) => m.id === modelId)?.contextWindow
  );
}

/** Formats token usage, adding window limit and percentage when `contextWindow` is known. */
export function formatContextUsage(contextTokens: number, contextWindow: number | undefined): string {
  if (!contextWindow || contextWindow <= 0) return formatTokens(contextTokens);
  const pct = Math.min(999, Math.round((contextTokens / contextWindow) * 100));
  return `${formatTokens(contextTokens)} / ${formatTokens(contextWindow)} (${pct}%)`;
}

/** Presets that are not added yet. A preset whose ID is taken is hidden: a second copy needs another ID. */
export function availablePresets(presets: ProviderPreset[], status: SecretsStatus): ProviderPreset[] {
  return presets.filter((p) => !(p.id in status.providers));
}

/** What a provider ID may look like, as an HTML `pattern`. The same rule as `providerIDPattern` in the kernel's vault. */
export const PROVIDER_ID_PATTERN = "[a-z0-9][a-z0-9._\\-]{0,63}";

export interface PresetProviderInput {
  id: string;
  baseURL: string;
  defaultModel: string;
}

/**
 * Body of `POST /providers` for a preset. Only what differs from the preset is sent, so the server's copy of
 * it stays the source of the rest. The key is not part of it: it goes to `/secrets/provider` afterwards.
 */
export function buildPresetProviderPayload(preset: ProviderPreset, f: PresetProviderInput): PresetProviderBody {
  const body: PresetProviderBody = { preset: preset.id };
  for (const field of ["id", "baseURL", "defaultModel"] as const) {
    const value = f[field].trim();
    if (value && value !== preset[field]) body[field] = value;
  }
  return body;
}

/** Body of `POST /providers`. The key is not part of it: it goes to `/secrets/provider` afterwards. */
export function buildCustomProviderPayload(f: CustomProviderInput): Record<string, unknown> {
  const id = f.id.trim();
  const name = f.name.trim();
  const defaultModel = f.defaultModel.trim();
  const extra = f.extraModels
    .split(",")
    .map((m) => m.trim())
    .filter(Boolean);
  const modelIds = [...new Set([defaultModel, ...extra].filter(Boolean))];
  const cwRaw = f.contextWindow?.trim() ?? "";
  const cwNum = cwRaw ? Number(cwRaw) : undefined;
  const contextWindow = cwNum !== undefined && Number.isInteger(cwNum) && cwNum > 0 ? cwNum : undefined;

  let compat: Record<string, unknown>;
  switch (f.api) {
    case "anthropic-messages":
      compat = {
        thinkingMode: f.anthropic.thinkingMode,
        supportsEagerToolInputStreaming: f.anthropic.eagerToolInput,
        supportsFallbacks: f.anthropic.fallbacks,
        supportsPromptCaching: f.anthropic.promptCaching,
        ...(f.anthropic.cacheTTL ? { cacheTTL: f.anthropic.cacheTTL } : {}),
      };
      break;
    case "openai-responses":
      compat = {
        store: f.responses?.store ?? false,
        includeEncryptedReasoning: f.responses?.includeEncryptedReasoning ?? false,
        ...(f.responses?.reasoningEffort ? { reasoningEffort: f.responses.reasoningEffort } : {}),
        ...(f.responses?.developerInstructions ? { developerInstructions: true } : {}),
      };
      break;
    case "google-generative-ai":
      compat = {
        includeThoughts: f.google?.includeThoughts ?? true,
        ...(f.google?.thinkingLevel ? { thinkingLevel: f.google.thinkingLevel } : {}),
        ...(f.google?.explicitCaching ? { explicitCaching: true } : {}),
      };
      break;
    case "openai-completions":
      compat = {
        maxTokensField: f.openai.maxTokensField,
        supportsUsageInStreaming: f.openai.usageInStreaming,
        requiresNonNullAssistantContent: f.openai.nonNullContent,
        supportsDeveloperRole: f.openai.developerRole,
      };
      break;
  }

  return {
    id,
    ...(name ? { name } : {}),
    api: f.api,
    auth: f.auth,
    baseURL: f.baseURL.trim(),
    defaultModel,
    ...(modelIds.length > 0
      ? {
          models: modelIds.map((m) => ({
            id: m,
            ...(contextWindow !== undefined ? { contextWindow } : {}),
          })),
        }
      : {}),
    compat,
  };
}
