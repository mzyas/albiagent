import { createEffect, createMemo, createSignal, For, Show } from "solid-js";
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import { describeVault, formsUsable } from "../lib/vault.ts";
import type { SecretsStatus } from "../protocol.ts";
import { clearTick, createSecretSignal, keysMsg, setSecrets } from "../state/secrets.ts";
import { Badge, Button, Field, TextInput } from "../ui/index.ts";

export function UnlockForm(props: { status: SecretsStatus }) {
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

export function SettingsVault(props: { status: SecretsStatus }) {
  const [scope, setScope] = createSignal("");
  const [name, setName] = createSignal("");
  const [value, setValue] = createSecretSignal();

  const usable = () => formsUsable(props.status);
  const serviceRows = createMemo(() => {
    const out: { scope: string; name: string; hint: string }[] = [];
    for (const [sc, entries] of Object.entries(props.status.services ?? {})) {
      for (const [nm, hint] of Object.entries(entries)) {
        out.push({ scope: sc, name: nm, hint });
      }
    }
    return out;
  });

  async function lock() {
    try {
      setSecrets(await api<SecretsStatus>("/secrets/lock", {}));
      keysMsg("Vault locked.");
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  async function saveService(e: SubmitEvent) {
    e.preventDefault();
    const sc = scope().trim();
    const nm = name().trim();
    const val = value();
    if (!sc || !nm || !val) return;
    keysMsg(`Saving service secret ${sc}/${nm}…`);
    try {
      setSecrets(await api<SecretsStatus>("/secrets/service", { scope: sc, name: nm, value: val }));
      setScope("");
      setName("");
      setValue("");
      keysMsg(`Saved service secret ${sc}/${nm}.`);
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  async function removeService(sc: string, nm: string) {
    keysMsg(`Removing ${sc}/${nm}…`);
    try {
      setSecrets(
        await api<SecretsStatus>(
          `/secrets/service/${encodeURIComponent(sc)}/${encodeURIComponent(nm)}`,
          undefined,
          "DELETE",
        ),
      );
      keysMsg(`Removed service secret ${sc}/${nm}.`);
    } catch (err) {
      keysMsg(errorMessage(err), true);
    }
  }

  return (
    <div class="stack settings-stack">
      <div class="stack">
        <div class="field-label">Encrypted Vault</div>
        <p class="muted settings-copy">{describeVault(props.status)}</p>
        <Show when={!usable() && props.status.protection === "passphrase"}>
          <UnlockForm status={props.status} />
        </Show>
        <Show when={props.status.state === "unlocked" && props.status.protection === "passphrase"}>
          <div class="actions">
            <Button onClick={lock}>Lock vault</Button>
          </div>
        </Show>
      </div>

      <div class="stack">
        <div class="field-label">Scoped Service Secrets</div>
        <p class="muted settings-copy">
          Headers and tokens injected server-side for MCP servers or tools; plaintext never reaches the panel or model.
        </p>
        <Show when={serviceRows().length > 0} fallback={<p class="muted">No service secrets saved yet.</p>}>
          <div class="service-list">
            <For each={serviceRows()}>
              {(row) => (
                <div class="service-row">
                  <Badge tone="neutral">{row.scope}</Badge>
                  <span class="service-row-name">{row.name}</span>
                  <span class="service-row-hint">{row.hint}</span>
                  <Button
                    variant="ghost"
                    size="sm"
                    class="danger"
                    disabled={!usable()}
                    onClick={() => void removeService(row.scope, row.name)}
                  >
                    Delete
                  </Button>
                </div>
              )}
            </For>
          </div>
        </Show>

        <Show when={usable()}>
          <form class="stack" onSubmit={saveService}>
            <div class="grid2">
              <TextInput
                placeholder="Scope (e.g. mcp:github)"
                aria-label="Service scope"
                value={scope()}
                onInput={(e) => setScope(e.currentTarget.value)}
                required
              />
              <TextInput
                placeholder="Key name (e.g. token)"
                aria-label="Service key name"
                value={name()}
                onInput={(e) => setName(e.currentTarget.value)}
                required
              />
            </div>
            <div class="actions service-add-actions">
              <TextInput
                type="password"
                placeholder="Secret value"
                aria-label="Service secret value"
                value={value()}
                onInput={(e) => setValue(e.currentTarget.value)}
                required
              />
              <Button type="submit" variant="primary" class="btn-fixed">
                Save secret
              </Button>
            </div>
          </form>
        </Show>
      </div>
    </div>
  );
}
