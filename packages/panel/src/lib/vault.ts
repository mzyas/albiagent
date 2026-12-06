import type { LiveModel, PresetProviderBody, ProviderPreset, ProviderSecretView, SecretsStatus } from "../protocol.ts";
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

export function providerLabel(id: string, view: ProviderSecretView | undefined): string {
  return view && view.name.toLowerCase() !== id ? `${id} (${view.name})` : id;
}

export function providerBadge(view: ProviderSecretView): { text: string; ok: boolean } {
  // Something other than the key keeps it from working, e.g. a base URL that fails the checks.
  if (view.problem) return { text: "unusable", ok: false };
  if (view.auth === "none") return { text: "no key needed", ok: true };
  return { text: view.hasKey ? "encrypted" : "not configured", ok: view.hasKey };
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

/** One line under the model box: where the suggestions come from, and a warning when the model in use is not offered. */
export function modelListNote(
  view: ProviderSecretView | undefined,
  live: LiveModelsState | undefined,
): { text: string; warn: boolean } {
  if (!view) return { text: "", warn: false };
  if (!view.configured) return { text: "Save a key to see the provider's own model list.", warn: false };
  if (!live || live.status === "loading") return { text: "Asking the provider for its models…", warn: false };
  if (live.status === "failed") {
    return {
      text: `Could not get the provider's model list (${live.error}). These are built-in suggestions.`,
      warn: true,
    };
  }
  const inUse = view.model || view.defaultModel;
  if (inUse && live.models.length > 0 && !live.models.some((m) => m.id === inUse)) {
    return { text: `${inUse} is not in the provider's list. Pick one of the suggestions.`, warn: true };
  }
  return { text: `${live.models.length} models from the provider.`, warn: false };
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
  anthropic: { thinkingMode: string; eagerToolInput: boolean; fallbacks: boolean };
  responses?: { store: boolean; includeEncryptedReasoning: boolean; reasoningEffort: string };
  google?: { includeThoughts: boolean; thinkingLevel: string };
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
  const id = f.id.trim();
  if (id && id !== preset.id) body.id = id;
  const baseURL = f.baseURL.trim();
  if (baseURL && baseURL !== preset.baseURL) body.baseURL = baseURL;
  const defaultModel = f.defaultModel.trim();
  if (defaultModel && defaultModel !== preset.defaultModel) body.defaultModel = defaultModel;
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
      };
      break;
    case "openai-responses":
      compat = {
        store: f.responses?.store ?? false,
        includeEncryptedReasoning: f.responses?.includeEncryptedReasoning ?? false,
        ...(f.responses?.reasoningEffort ? { reasoningEffort: f.responses.reasoningEffort } : {}),
      };
      break;
    case "google-generative-ai":
      compat = {
        includeThoughts: f.google?.includeThoughts ?? true,
        ...(f.google?.thinkingLevel ? { thinkingLevel: f.google.thinkingLevel } : {}),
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
