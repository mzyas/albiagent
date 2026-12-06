import { createEffect, createSignal, For, on, Show } from "solid-js";
import { addProviderBlock, availablePresets, buildPresetProviderPayload, formsUsable } from "../lib/vault.ts";
import type { ProviderPreset, SecretsStatus } from "../protocol.ts";
import { addProvider, clearTick, presets } from "../state/secrets.ts";
import { Button, Disclosure, Field, Select } from "../ui/index.ts";
import { CustomProviderForm } from "./CustomProviderForm.tsx";

/** The picker's last entry: a provider that fits no preset, set up by hand. */
const CUSTOM = "custom";

/** A preset needs a key and nothing else; the endpoint and model are filled in and can be changed. */
function PresetFields(props: { preset: ProviderPreset; status: SecretsStatus; onSaved: () => void }) {
  // The picker mounts this again for another preset, so these start from the preset they were made for.
  const [id, setId] = createSignal(props.preset.id);
  const [baseURL, setBaseURL] = createSignal(props.preset.baseURL);
  const [model, setModel] = createSignal(props.preset.defaultModel);
  const [key, setKey] = createSignal("");
  createEffect(on(clearTick, () => setKey(""), { defer: true }));

  const blocked = () => addProviderBlock(props.status);
  const keyRowHidden = () => props.preset.auth === "none" || !formsUsable(props.status);
  const modelList = () => `ap-models-${props.preset.id}`;

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const payload = buildPresetProviderPayload(props.preset, { id: id(), baseURL: baseURL(), defaultModel: model() });
    const saved = await addProvider(payload, payload.id ?? props.preset.id, props.preset.auth === "none" ? "" : key());
    if (saved) props.onSaved();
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
        <Field id="ap-model" label="Model" value={model()} onInput={setModel} list={modelList()} required />
        <Field
          id="ap-id"
          label="Provider ID"
          value={id()}
          onInput={setId}
          pattern="[a-z0-9][a-z0-9._\-]{0,63}"
          hint="Only needs changing to add the same one twice."
          required
        />
      </div>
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
export function AddProviderForm(props: { status: SecretsStatus }) {
  const [open, setOpen] = createSignal(false);
  const [picked, setPicked] = createSignal("");

  const available = () => availablePresets(presets(), props.status);
  // What was picked while it is still on offer; otherwise the first preset, or custom when there are none.
  const choice = () =>
    picked() === CUSTOM || available().some((p) => p.id === picked()) ? picked() : (available()[0]?.id ?? CUSTOM);
  const preset = () => available().find((p) => p.id === choice());

  return (
    <Disclosure variant="plain" class="prov" open={open()} onOpenChange={setOpen} unmountOnClose summary="Add provider">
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
        <Show
          when={preset()}
          keyed
          fallback={<CustomProviderForm status={props.status} embedded onSaved={() => setOpen(false)} />}
        >
          {(p) => <PresetFields preset={p} status={props.status} onSaved={() => setOpen(false)} />}
        </Show>
      </div>
    </Disclosure>
  );
}
