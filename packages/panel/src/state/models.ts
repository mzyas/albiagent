import { createSignal, untrack } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import type { LiveModelsState } from "../lib/vault.ts";
import type { LiveModel, ProbeModelsBody, ProviderModelsResponse } from "../protocol.ts";

/** How long an answer is reused. The list changes when a vendor ships a model, not from one minute to the next. */
const FRESH_MS = 10 * 60 * 1000;

interface Entry extends LiveModelsState {
  /** The `liveModelsStamp` this was asked under: another one means the key or address has changed since. */
  stamp: string;
  /** When a `ready` answer arrived. */
  at: number;
}

const [entries, setEntries] = createSignal<Record<string, Entry>>({});

/** What the provider itself listed last time it was asked, or undefined if it never was. */
export function liveModels(providerId: string): LiveModelsState | undefined {
  return entries()[providerId];
}

/**
 * `liveModels`, but only an answer asked with this `stamp`: once the key or address changed, an older one is out of
 * date and counts as never asked.
 */
export function liveModelsAsked(providerId: string, stamp: string): LiveModelsState | undefined {
  const entry = entries()[providerId];
  return entry?.stamp === stamp ? entry : undefined;
}

function put(providerId: string, entry: Entry): void {
  setEntries((all) => ({ ...all, [providerId]: entry }));
}

/**
 * Asks the server for a provider's own model list (`GET /providers/<id>/models`; the server holds the key). An
 * answer is reused for a while, unless the key or address changed (`stamp`, from `liveModelsStamp`; empty means
 * there is nothing to ask with yet). A refusal is not reused, so asking again after fixing the cause works. The
 * outcome is in `liveModels`; what was listed under the same stamp stays visible while a new answer is awaited.
 * `force` asks again even when a fresh answer is held: the user pressed for a new one.
 *
 * Safe to call from an effect: it does not read the store reactively, so an answer does not re-run the caller.
 */
export function loadLiveModels(providerId: string, stamp: string, force = false): void {
  if (!providerId || !stamp) return;
  const current = untrack(entries)[providerId];
  const same = current?.stamp === stamp;
  if (
    same &&
    (current.status === "loading" || (!force && current.status === "ready" && Date.now() - current.at < FRESH_MS))
  ) {
    return;
  }

  const kept = same ? current.models : [];
  // A slow answer for an old stamp must not overwrite the newer one.
  const settle = (entry: Omit<Entry, "stamp">) => {
    if (untrack(entries)[providerId]?.stamp === stamp) put(providerId, { ...entry, stamp });
  };
  put(providerId, { status: "loading", models: kept, error: "", stamp, at: 0 });
  api<ProviderModelsResponse>(`/providers/${encodeURIComponent(providerId)}/models`)
    .then((res) => settle({ status: "ready", models: res.models, error: "", at: Date.now() }))
    .catch((err) => settle({ status: "failed", models: kept, error: errorMessage(err), at: 0 }));
}

/** Seeds the per-provider live models cache after an ephemeral probe whose credentials were then saved. */
export function seedLiveModels(providerId: string, stamp: string, models: LiveModel[]): void {
  if (!providerId || !stamp) return;
  put(providerId, { status: "ready", models, error: "", stamp, at: Date.now() });
}

/** Queries `POST /providers/models` with unsaved form values without persisting anything. */
export async function probeProviderModels(body: ProbeModelsBody): Promise<LiveModel[]> {
  const res = await api<ProviderModelsResponse>("/providers/models", body);
  return res.models;
}

/**
 * Reactive state for probing `POST /providers/models` in a form. Automatically invalidates stale results
 * whenever `stamp()` changes (e.g. when the user edits the API key, Base URL, wire API, or auth mode).
 */
export function createModelProbe(stamp: () => string) {
  const [state, setState] = createSignal<(LiveModelsState & { stamp: string }) | undefined>(undefined);

  const current = (): LiveModelsState | undefined => {
    const s = state();
    return s && s.stamp === stamp() ? s : undefined;
  };

  async function run(body: ProbeModelsBody): Promise<void> {
    const targetStamp = stamp();
    const prev = state();
    const kept = prev?.stamp === targetStamp ? prev.models : [];
    // Compared with the newest request, not with the form: `current` hides an answer while the form says something
    // else, and dropping it would leave this state "loading" for when the edit is undone.
    const settle = (next: LiveModelsState) => {
      if (state()?.stamp === targetStamp) setState({ ...next, stamp: targetStamp });
    };
    setState({ status: "loading", models: kept, error: "", stamp: targetStamp });
    try {
      settle({ status: "ready", models: await probeProviderModels(body), error: "" });
    } catch (err) {
      settle({ status: "failed", models: kept, error: errorMessage(err) });
    }
  }

  return { current, run };
}
