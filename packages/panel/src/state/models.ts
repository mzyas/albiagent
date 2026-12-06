import { createSignal, untrack } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import type { LiveModelsState } from "../lib/vault.ts";
import type { ProviderModelsResponse } from "../protocol.ts";

/** How long an answer is reused. The list changes when a vendor ships a model, not from one minute to the next. */
const FRESH_MS = 10 * 60 * 1000;

interface Entry extends LiveModelsState {
  at: number;
}

const [entries, setEntries] = createSignal<Record<string, Entry>>({});
const inFlight = new Map<string, Promise<void>>();

/** What the provider itself listed last time it was asked, or undefined if it never was. */
export function liveModels(providerId: string): LiveModelsState | undefined {
  return entries()[providerId];
}

function put(providerId: string, entry: Entry): void {
  setEntries((all) => ({ ...all, [providerId]: entry }));
}

/**
 * Asks the server for a provider's own model list (`GET /providers/<id>/models`; the server holds the key).
 * An answer is reused for a while; a refusal is not, so a key saved afterwards is tried at once. Never throws:
 * the outcome is in `liveModels`. What was listed before stays visible while a new answer is awaited or fails.
 */
export function loadLiveModels(providerId: string, force = false): Promise<void> {
  if (!providerId) return Promise.resolve();
  // Called from effects: reading the store here must not make them depend on it, or a refusal would re-run them
  // (and ask again) for ever.
  const current = untrack(entries)[providerId];
  if (!force && current?.status === "ready" && Date.now() - current.at < FRESH_MS) return Promise.resolve();
  const running = inFlight.get(providerId);
  if (running) return running;

  put(providerId, { status: "loading", models: current?.models ?? [], error: "", at: current?.at ?? 0 });
  const request = (async () => {
    try {
      const res = await api<ProviderModelsResponse>(`/providers/${encodeURIComponent(providerId)}/models`);
      put(providerId, { status: "ready", models: res.models, error: "", at: Date.now() });
    } catch (err) {
      put(providerId, { status: "failed", models: current?.models ?? [], error: errorMessage(err), at: 0 });
    } finally {
      inFlight.delete(providerId);
    }
  })();
  inFlight.set(providerId, request);
  return request;
}

/** Forgets what was listed, e.g. after a provider's key or address changed. */
export function forgetLiveModels(providerId: string): void {
  setEntries((all) => {
    const { [providerId]: _gone, ...rest } = all;
    return rest;
  });
}
