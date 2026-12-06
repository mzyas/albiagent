import { createEffect, createSignal, For, Show } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import { describeVault, formsUsable } from "../lib/vault.ts";
import type { SecretsStatus } from "../protocol.ts";
import {
  clearTick,
  keysMessage,
  keysMsg,
  loadPresets,
  loadSecrets,
  setClearTick,
  setSecrets,
  vault,
} from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import { Button, Dialog, Field } from "../ui/index.ts";
import { AddProviderForm } from "./AddProviderForm.tsx";
import { ProviderForm } from "./ProviderForm.tsx";

function UnlockForm(props: { status: SecretsStatus }) {
  const [pass, setPass] = createSignal("");
  const [pass2, setPass2] = createSignal("");
  const creating = () => props.status.state === "uninitialized";
  createEffect(() => {
    clearTick();
    setPass("");
    setPass2("");
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const passphrase = pass();
    if (creating() && passphrase !== pass2()) {
      keysMsg("The passphrases do not match.", true);
      return;
    }
    try {
      setSecrets(await api<SecretsStatus>("/secrets/unlock", { passphrase }));
      setPass("");
      setPass2("");
      keysMsg("Unlocked.");
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  return (
    <form class="stack" onSubmit={submit}>
      <Field
        id="passphrase"
        label="Passphrase"
        type="password"
        value={pass()}
        onInput={setPass}
        autocomplete={creating() ? "new-password" : "current-password"}
        required
      />
      <Show when={creating()}>
        <Field
          id="passphrase2"
          label="Repeat passphrase"
          type="password"
          value={pass2()}
          onInput={setPass2}
          autocomplete="new-password"
          required
        />
      </Show>
      <div class="actions">
        <Button type="submit" variant="primary">
          {creating() ? "Create vault" : "Unlock"}
        </Button>
      </div>
    </form>
  );
}

function KeysBody(props: { status: SecretsStatus }) {
  const usable = () => formsUsable(props.status);
  const order = () => props.status.providerOrder ?? Object.keys(props.status.providers);

  async function lock() {
    try {
      setSecrets(await api<SecretsStatus>("/secrets/lock", {}));
      keysMsg("Locked.");
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  return (
    <>
      <p class="muted">{describeVault(props.status)}</p>
      <Show when={props.status.configError}>
        <p class="form-error">providers.json: {props.status.configError}</p>
      </Show>
      <Show when={!usable() && props.status.protection === "passphrase"}>
        <UnlockForm status={props.status} />
      </Show>
      <div>
        <For each={order()}>
          {(id) => (
            <Show when={props.status.providers[id]}>
              {(view) => (
                <ProviderForm
                  id={id}
                  view={view()}
                  usable={usable()}
                  needsUnlock={props.status.needsUnlock === true}
                  active={id === chat.provider}
                />
              )}
            </Show>
          )}
        </For>
      </div>
      <AddProviderForm status={props.status} />
      <Show when={props.status.state === "unlocked" && props.status.protection === "passphrase"}>
        <div class="actions">
          <Button onClick={lock}>Lock vault</Button>
        </div>
      </Show>
    </>
  );
}

export function KeysDialog(props: { open: boolean; onClose: () => void }) {
  createEffect(() => {
    if (props.open) {
      keysMsg("");
      void loadSecrets();
      void loadPresets();
    }
  });

  return (
    <Dialog
      open={props.open}
      onClose={() => {
        setClearTick((n) => n + 1);
        props.onClose();
      }}
      title="API Keys & Providers"
      size="lg"
      class="keys"
    >
      <Show when={vault()}>{(s) => <KeysBody status={s()} />}</Show>
      <p class="keys-msg" classList={{ error: keysMessage().error }} role="status">
        {keysMessage().text}
      </p>
    </Dialog>
  );
}
