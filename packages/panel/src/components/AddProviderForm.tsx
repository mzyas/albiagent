import { createSignal, For, Show } from "solid-js";
import {
  addProviderBlock,
  availablePresets,
  buildPresetProviderPayload,
  formsUsable,
  PROVIDER_ID_PATTERN,
  thinkingEffortOptions,
  validateProviderKeySave,
} from "../lib/vault.ts";
import type { ProviderPreset, SecretsStatus, ThinkingEffort } from "../protocol.ts";
import { addProvider, createSecretSignal, keysMsg, presets } from "../state/secrets.ts";
import { Button, Field, Select } from "../ui/index.ts";
import { CustomProviderForm } from "./CustomProviderForm.tsx";

/** The picker's last entry: a provider that fits no preset, set up by hand. */
const CUSTOM = "custom";

/** A preset needs a key and nothing else; the endpoint and model are filled in and can be changed. */
function PresetFields(props: { preset: ProviderPreset; status: SecretsStatus; onSaved: (savedId: string) => void }) {
  // The picker mounts this again for another preset, so these start from the preset they were made for.
  const [id, setId] = createSignal(props.preset.id);
  const [baseURL, setBaseURL] = createSignal(props.preset.baseURL);
  const [model, setModel] = createSignal(props.preset.defaultModel);
  const [thinkingEffort, setThinkingEffort] = createSignal("");
  const [key, setKey] = createSecretSignal();

  const blocked = () => addProviderBlock(props.status);
  const vaultUsable = () => formsUsable(props.status);
  const keyRowHidden = () => props.preset.auth === "none" || !vaultUsable();
  const modelList = () => `ap-models-${props.preset.id}`;

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const effectiveEffort = vaultUsable() ? thinkingEffort().trim() : "";
    const validationErr = validateProviderKeySave({
      apiKey: key(),
      model: model(),
      thinkingEffort: effectiveEffort,
    });
    if (validationErr) {
      keysMsg(validationErr, true);
      return;
    }
    const payload = buildPresetProviderPayload(props.preset, { id: id(), baseURL: baseURL(), defaultModel: model() });
    const savedId = payload.id ?? props.preset.id;
    // The key row is hidden for a preset that needs none, so the box is empty then.
    const saved = await addProvider(payload, savedId, key(), {
      model: model().trim(),
      thinkingEffort: effectiveEffort as ThinkingEffort | "",
    });
    if (saved) props.onSaved(savedId);
  }

  return (
    <form class="stack" onSubmit={submit}>
      <p class="muted">
        Speaks {props.preset.api}. The models listed are suggestions: any model ID the provider accepts works.
      </p>
      <Field
        id="ap-base"
        label="Base URL"
        type="url"
        value={baseURL()}
        onInput={setBaseURL}
        hint="Change it for a proxy or another region."
        required
      />
      <div class="grid2">
        <Field id="ap-model" label="Default model" value={model()} onInput={setModel} list={modelList()} required />
        <Field id="ap-effort" label="Thinking effort" hidden={!vaultUsable()}>
          <Select id="ap-effort" value={thinkingEffort()} onChange={(e) => setThinkingEffort(e.currentTarget.value)}>
            <option value="" selected={thinkingEffort() === ""}>
              Select thinking effort…
            </option>
            <For each={thinkingEffortOptions(props.preset.api)}>
              {(opt) => (
                <option value={opt.value} selected={opt.value === thinkingEffort()}>
                  {opt.label}
                </option>
              )}
            </For>
          </Select>
        </Field>
      </div>
      <Field
        id="ap-id"
        label="Provider ID"
        value={id()}
        onInput={setId}
        pattern={PROVIDER_ID_PATTERN}
        hint="Only needs changing to add the same one twice."
        required
      />
      <datalist id={modelList()}>
        <For each={props.preset.models}>{(m) => <option value={m.id} />}</For>
      </datalist>
      <Field
        id="ap-key"
        label="API key (optional — saved encrypted in vault)"
        type="password"
        value={key()}
        onInput={setKey}
        placeholder="leave blank to set later"
        hidden={keyRowHidden()}
      />
      <div class="actions">
        <Button type="submit" variant="primary" disabled={blocked() !== ""} title={blocked()}>
          Add {props.preset.name}
        </Button>
      </div>
    </form>
  );
}

/**
 * One place to add a provider: pick a vendor from the presets, or "Custom API" for anything else. Both end the
 * same way, as an ordinary entry in providers.json.
 */
export function AddProviderForm(props: { status: SecretsStatus; onSaved?: (savedId: string) => void }) {
  const [picked, setPicked] = createSignal("");

  const available = () => availablePresets(presets(), props.status);
  // What was picked while it is still on offer; otherwise the first preset, or custom when there are none.
  const choice = () =>
    picked() === CUSTOM || available().some((p) => p.id === picked()) ? picked() : (available()[0]?.id ?? CUSTOM);
  const preset = () => available().find((p) => p.id === choice());
  const notifySaved = (savedId: string) => props.onSaved?.(savedId);

  return (
    <div class="stack">
      <Field id="ap-vendor" label="Provider">
        <Select id="ap-vendor" value={choice()} onChange={(e) => setPicked(e.currentTarget.value)}>
          <For each={available()}>
            {(p) => (
              <option value={p.id} selected={p.id === choice()}>
                {p.name}
              </option>
            )}
          </For>
          <option value={CUSTOM} selected={choice() === CUSTOM}>
            Custom API (compatible mode)…
          </option>
        </Select>
      </Field>
      <Show when={preset()} keyed fallback={<CustomProviderForm status={props.status} onSaved={notifySaved} />}>
        {(p) => <PresetFields preset={p} status={props.status} onSaved={notifySaved} />}
      </Show>
    </div>
  );
}
