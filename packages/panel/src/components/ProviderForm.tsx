import { createEffect, For, Show } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import {
  fetchModelsBlock,
  liveModelsStamp,
  probeModelNote,
  providerBadge,
  selectableModels,
  thinkingEffortOptions,
  validateProviderKeySave,
} from "../lib/vault.ts";
import type { ProviderPatchBody, ProviderSecretView, SecretsStatus, ThinkingEffort } from "../protocol.ts";
import { clearDraft, getDraft, setDraft } from "../state/drafts.ts";
import { createModelProbe, liveModelsAsked, loadLiveModels, seedLiveModels } from "../state/models.ts";
import { createSecretSignal, keysMsg, setSecrets } from "../state/secrets.ts";
import { Badge, Button, Field, Select } from "../ui/index.ts";
import { ModelSelect } from "./ModelSelect.tsx";

type Editable = "baseURL" | "model" | "thinkingEffort";

export function ProviderForm(props: {
  id: string;
  view: ProviderSecretView;
  /** Keys can be saved now (vault open, or it will open on first save). */
  usable: boolean;
  needsUnlock: boolean;
  active: boolean;
}) {
  const [key, setKey] = createSecretSignal();

  const saved = (field: Editable) => props.view[field] ?? "";
  const shown = (field: Editable) => getDraft(props.id)?.[field] ?? saved(field);
  function edit(field: Editable, value: string) {
    // Back to the saved value means "not edited": it must not be sent.
    setDraft(props.id, field, value === saved(field) ? undefined : value);
  }

  const badge = () => providerBadge(props.view);
  const noAuth = () => props.view.auth === "none";
  const title = () => (props.view.name === props.id ? props.id : `${props.view.name} (${props.id})`);
  const deleteBlock = () =>
    props.active
      ? "Switch to another provider before deleting"
      : props.needsUnlock
        ? "Unlock the vault before deleting, so the stored key is deleted too"
        : "";

  const savedStamp = () => liveModelsStamp(props.view);
  const hasUnsavedConn = () => key().trim() !== "" || getDraft(props.id)?.baseURL !== undefined;
  const effectiveBaseURL = () => shown("baseURL").trim() || props.view.defaultBaseURL;
  const probe = createModelProbe(() => `${props.id}|${key().trim()}|${effectiveBaseURL()}`);

  // When already configured (and no unsaved key/URL overrides are being typed), fetch the live model list
  // automatically so the Default model dropdown shows what the provider actually serves.
  createEffect(() => {
    if (props.usable && props.view.configured && !hasUnsavedConn()) {
      loadLiveModels(props.id, savedStamp());
    }
  });

  const live = () => (hasUnsavedConn() ? probe.current() : liveModelsAsked(props.id, savedStamp()));
  const fallbackModels = () => {
    const ids: string[] = [];
    if (props.view.model) ids.push(props.view.model);
    if (props.view.defaultModel) ids.push(props.view.defaultModel);
    for (const m of props.view.models ?? []) ids.push(m.id);
    return ids;
  };
  const modelOptions = () => selectableModels(fallbackModels(), live()?.models);
  const fetchBlock = () =>
    fetchModelsBlock({
      auth: props.view.auth,
      hasKey: key().trim() !== "" || props.view.hasKey,
      hasBaseURL: effectiveBaseURL() !== "",
      unsavedBaseURLWithoutNewKey:
        getDraft(props.id)?.baseURL !== undefined && key().trim() === "" && props.view.hasKey,
    });
  const note = () =>
    probeModelNote(live(), {
      canFetch: fetchBlock() === "",
      hasFallback: fallbackModels().length > 0,
      selected: shown("model").trim() || (props.view.hasKey ? props.view.defaultModel : ""),
      blockReason: fetchBlock(),
    });
  const fetching = () => live()?.status === "loading";

  function fetchModels() {
    if (fetchBlock() !== "") return;
    if (!hasUnsavedConn() && props.view.configured) {
      loadLiveModels(props.id, savedStamp(), true);
      return;
    }
    const baseDraft = getDraft(props.id)?.baseURL;
    void probe.run({
      provider: props.id,
      ...(key().trim() ? { apiKey: key().trim() } : {}),
      ...(baseDraft !== undefined ? { baseURL: baseDraft.trim() } : {}),
    });
  }

  async function save(patch: Omit<ProviderPatchBody, "provider">) {
    keysMsg("Saving…");
    const probed = probe.current();
    try {
      const next = await api<SecretsStatus>("/secrets/provider", { provider: props.id, ...patch });
      setSecrets(next);
      setKey("");
      if (probed?.status === "ready" && probed.models.length > 0) {
        seedLiveModels(props.id, liveModelsStamp(next.providers[props.id]), probed.models);
      }
      // Only a field that was sent and is unchanged since becomes clean: "Clear key", saving another
      // field, or edits typed while the save was in flight keep their unsaved edits.
      for (const field of ["baseURL", "model", "thinkingEffort"] as const) {
        const sent = patch[field];
        if (sent !== undefined && getDraft(props.id)?.[field]?.trim() === sent) setDraft(props.id, field, undefined);
      }
      keysMsg(next.refreshPending ? "Saved. It takes effect when the current turn ends." : "Saved.");
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  async function remove() {
    keysMsg(`Deleting ${props.id}…`);
    try {
      setSecrets(await api<SecretsStatus>(`/providers/${encodeURIComponent(props.id)}`, undefined, "DELETE"));
      clearDraft(props.id);
      keysMsg(`Deleted custom provider "${props.id}".`);
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  function submit(e: SubmitEvent) {
    e.preventDefault();
    const apiKey = key().trim();
    const effectiveModel = shown("model").trim();
    const effectiveEffort = shown("thinkingEffort").trim();
    const validationErr = validateProviderKeySave({
      apiKey,
      model: effectiveModel,
      thinkingEffort: effectiveEffort,
    });
    if (validationErr) {
      keysMsg(validationErr, true);
      return;
    }
    // Only send what the user changed, so saving a key or a model never rewrites an untouched
    // (and possibly masked) base URL. When saving an API key, also persist the chosen default
    // model and thinking effort for this provider.
    const patch: Omit<ProviderPatchBody, "provider"> = {};
    const d = getDraft(props.id);
    if (d?.baseURL !== undefined) patch.baseURL = d.baseURL.trim();
    if (d?.model !== undefined) patch.model = d.model.trim();
    if (d?.thinkingEffort !== undefined) patch.thinkingEffort = d.thinkingEffort.trim() as ThinkingEffort | "";
    if (apiKey) {
      patch.apiKey = apiKey;
      patch.model = effectiveModel;
      patch.thinkingEffort = effectiveEffort as ThinkingEffort;
    }
    if (Object.keys(patch).length === 0) {
      keysMsg("Nothing to save.");
      return;
    }
    void save(patch);
  }

  return (
    <form class="prov stack" onSubmit={submit}>
      <div class="prov-head">
        <h3>{title()}</h3>
        <Badge variant="pill">{props.view.api}</Badge>
        <Badge variant="pill" tone={badge().ok ? "working" : "neutral"} title={props.view.problem ?? ""}>
          {badge().text}
        </Badge>
        <span class="spacer" />
        <Show when={!props.view.builtin}>
          <Button
            variant="danger"
            disabled={props.active || props.needsUnlock}
            title={deleteBlock() || `Delete custom provider ${props.id}`}
            onClick={remove}
          >
            Delete
          </Button>
        </Show>
      </div>
      <Show when={props.usable}>
        <div class="stack">
          <Show when={!noAuth()}>
            <Field
              id={`prov-${props.id}-key`}
              label={props.view.auth === "bearer" ? "Bearer token" : "API key"}
              type="password"
              value={key()}
              onInput={setKey}
              placeholder={
                props.view.hasKey
                  ? `configured (${props.view.keyHint}) — leave blank to keep`
                  : props.view.auth === "bearer"
                    ? "paste bearer token"
                    : "paste API key"
              }
            />
          </Show>
          <Field
            id={`prov-${props.id}-base`}
            label="Base URL override (optional)"
            value={shown("baseURL")}
            onInput={(v) => edit("baseURL", v)}
            placeholder={props.view.defaultBaseURL}
          />
          <div class="model-effort-row">
            <ModelSelect
              id={`prov-${props.id}-model`}
              value={shown("model")}
              onChange={(v) => edit("model", v)}
              models={modelOptions()}
              placeholder={
                props.view.hasKey && !key().trim() && props.view.defaultModel
                  ? `Default (${props.view.defaultModel})`
                  : "Select model…"
              }
              manualPlaceholder={props.view.defaultModel}
              hint={note().hint}
              error={note().error}
              onFetch={fetchModels}
              fetching={fetching()}
              fetchDisabled={fetchBlock() !== ""}
              fetchTitle={fetchBlock() || "Queries the provider's /models endpoint using the current key and Base URL."}
            />
            <Field id={`prov-${props.id}-effort`} label="Thinking effort">
              <Select
                id={`prov-${props.id}-effort`}
                value={shown("thinkingEffort")}
                onChange={(e) => edit("thinkingEffort", e.currentTarget.value)}
              >
                <option value="" selected={shown("thinkingEffort") === ""}>
                  Select effort…
                </option>
                <For each={thinkingEffortOptions(props.view.api)}>
                  {(opt) => (
                    <option value={opt.value} selected={opt.value === shown("thinkingEffort")}>
                      {opt.label}
                    </option>
                  )}
                </For>
              </Select>
            </Field>
          </div>
          <div class="actions">
            <Button type="submit" variant="primary">
              Save
            </Button>
            <Show when={!noAuth() && props.view.hasKey}>
              <Button onClick={() => void save({ clearApiKey: true })}>Clear key</Button>
            </Show>
          </div>
        </div>
      </Show>
    </form>
  );
}
