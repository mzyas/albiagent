import { createEffect, createSignal, on } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import { attention } from "../lib/vault.ts";
import type {
  ProviderPatchBody,
  ProviderPreset,
  ProviderPresetsResponse,
  SecretsResponse,
  SecretsStatus,
  ThinkingEffort,
} from "../protocol.ts";

/** Latest `GET /secrets` answer; null until it has been fetched (or when the request failed). */
export const [secrets, setSecrets] = createSignal<SecretsResponse | null>(null);

/** The vault status, or null when the server has no vault. */
export function vault(): SecretsStatus | null {
  const s = secrets();
  return s?.enabled ? s : null;
}

/** Whether the active provider/vault needs user attention, and a one-line reason. */
export function vaultAttention(providerId: string): { needed: boolean; reason: string } {
  const s = vault();
  return s ? attention(s, providerId) : { needed: false, reason: "" };
}

export async function loadSecrets(): Promise<void> {
  try {
    setSecrets(await api<SecretsResponse>("/secrets"));
  } catch {
    setSecrets(null);
  }
}

/** The vendor presets the server offers (`GET /providers/presets`); empty until fetched. */
export const [presets, setPresets] = createSignal<ProviderPreset[]>([]);

/** The catalog is fixed for as long as the server runs, so it is asked for once; a failed ask is retried. */
export async function loadPresets(): Promise<void> {
  if (presets().length > 0) return;
  try {
    setPresets((await api<ProviderPresetsResponse>("/providers/presets")).presets);
  } catch {
    setPresets([]);
  }
}

// ---- state shared by the keys dialog and its forms ----

export const [keysMessage, setKeysMessage] = createSignal({ text: "", error: false });
export function keysMsg(text: string, error = false): void {
  setKeysMessage({ text, error });
}

/**
 * Saves a provider (`POST /providers`: custom or from a preset) and then its optional first key. Returns whether
 * the provider was saved. A key that fails does not undo that: it can be entered in the provider's own form.
 */
export async function addProvider(
  payload: object,
  providerId: string,
  apiKey: string,
  extras?: { model?: string; thinkingEffort?: ThinkingEffort | "" },
): Promise<boolean> {
  keysMsg("Saving provider…");
  try {
    setSecrets(await api<SecretsStatus>("/providers", payload));
  } catch (err) {
    keysMsg(errorMessage(err), true);
    return false;
  }
  const key = apiKey.trim();
  const effort = extras?.thinkingEffort ?? "";
  if (key !== "" || effort !== "") {
    const patch: ProviderPatchBody = { provider: providerId };
    if (key !== "") {
      patch.apiKey = key;
      if (extras?.model?.trim()) patch.model = extras.model.trim();
    }
    if (effort !== "") patch.thinkingEffort = effort;
    try {
      setSecrets(await api<SecretsStatus>("/secrets/provider", patch));
    } catch (err) {
      const what = key !== "" ? "its key" : "its thinking effort";
      keysMsg(`Saved provider "${providerId}", but not ${what}: ${errorMessage(err)}`, true);
      return true;
    }
  }
  keysMsg(`Saved provider "${providerId}".`);
  return true;
}

/** Bumped when the dialog closes; secret inputs clear themselves on it. */
export const [clearTick, setClearTick] = createSignal(0);

/** A signal for a typed secret: it empties itself when the dialog closes, so a key never outlives it. */
export function createSecretSignal() {
  const [value, setValue] = createSignal("");
  createEffect(on(clearTick, () => setValue(""), { defer: true }));
  return [value, setValue] as const;
}
