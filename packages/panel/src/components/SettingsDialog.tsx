import { createEffect, createMemo, createSignal, For, Match, on, Show, Switch } from "solid-js";
import { describeVault, formsUsable } from "../lib/vault.ts";
import type { SecretsStatus } from "../protocol.ts";
import { keysMessage, keysMsg, loadPresets, loadSecrets, setClearTick, vault } from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import {
  ADD_PROVIDER_TARGET,
  type SettingsTab,
  setSettingsProviderTarget,
  setSettingsTab,
  settingsProviderTarget,
  settingsTab,
} from "../state/ui.ts";
import { Dialog } from "../ui/index.ts";
import { nextTabIndex } from "../ui/primitives/navigation.ts";
import { AddProviderForm } from "./AddProviderForm.tsx";
import { ProviderForm } from "./ProviderForm.tsx";
import { ProviderTabs } from "./ProviderTabs.tsx";
import { SettingsAppearance } from "./SettingsAppearance.tsx";
import { SettingsShortcuts } from "./SettingsShortcuts.tsx";
import { SettingsVault, UnlockForm } from "./SettingsVault.tsx";

function ProvidersPanel(props: { status: SecretsStatus; open: boolean }) {
  const [picked, setPicked] = createSignal<string>("");

  const usable = () => formsUsable(props.status);
  const order = () => props.status.providerOrder ?? Object.keys(props.status.providers);

  // Honor deep-link targets (e.g. "+" from ModelSwitcher) when the dialog opens.
  createEffect(
    on(
      () => [props.open, settingsProviderTarget()] as const,
      ([isOpen, target]) => {
        if (!isOpen || !target) return;
        setPicked(target);
        setSettingsProviderTarget(null);
      },
    ),
  );

  const selectedTab = createMemo(() => {
    const p = picked();
    if (p === ADD_PROVIDER_TARGET) return ADD_PROVIDER_TARGET;
    const list = order();
    if (p && list.includes(p)) return p;
    if (chat.provider && list.includes(chat.provider)) return chat.provider;
    return list[0] ?? ADD_PROVIDER_TARGET;
  });

  const isAdding = () => selectedTab() === ADD_PROVIDER_TARGET;
  const activeProviderId = () => (isAdding() ? undefined : selectedTab());

  return (
    <div class="stack settings-stack">
      <p class="muted settings-copy">{describeVault(props.status)}</p>
      <Show when={props.status.configError}>
        <p class="form-error">providers.json: {props.status.configError}</p>
      </Show>
      <Show when={!usable() && props.status.protection === "passphrase"}>
        <UnlockForm status={props.status} />
      </Show>

      <ProviderTabs
        ids={order()}
        selected={selectedTab()}
        providers={props.status.providers}
        ariaLabel="Configured providers"
        onSelect={setPicked}
        addAction={{
          label: "+ Add",
          selected: isAdding(),
          asTab: true,
          onClick: () => setPicked(ADD_PROVIDER_TARGET),
        }}
      />

      <div class="settings-prov-pane" role="tabpanel">
        <Show
          when={activeProviderId()}
          keyed
          fallback={
            <AddProviderForm
              status={props.status}
              onSaved={(savedId) => {
                setPicked(savedId);
              }}
            />
          }
        >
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
        </Show>
      </div>
    </div>
  );
}

const SETTINGS_TABS: readonly { id: SettingsTab; label: string }[] = [
  { id: "providers", label: "Providers" },
  { id: "appearance", label: "Appearance" },
  { id: "vault", label: "Vault & Services" },
  { id: "shortcuts", label: "Shortcuts" },
];

export function SettingsDialog(props: { open: boolean; onClose: () => void }) {
  const navRefs: (HTMLButtonElement | undefined)[] = [];

  createEffect(() => {
    if (props.open) {
      keysMsg("");
      void loadSecrets();
      void loadPresets();
    }
  });

  const activeTab = settingsTab;

  function handleNavKeyDown(index: number, e: KeyboardEvent) {
    const mapped = e.key === "ArrowUp" ? "ArrowLeft" : e.key === "ArrowDown" ? "ArrowRight" : e.key;
    const nextIdx = nextTabIndex(index, SETTINGS_TABS.length, mapped);
    if (nextIdx === null) return;
    const target = SETTINGS_TABS[nextIdx];
    if (!target) return;
    e.preventDefault();
    setSettingsTab(target.id);
    navRefs[nextIdx]?.focus();
  }

  return (
    <Dialog
      open={props.open}
      onClose={() => {
        setClearTick((n) => n + 1);
        props.onClose();
      }}
      title="Settings"
      size="lg"
      class="settings-dialog"
    >
      <div class="settings-shell">
        <div class="settings-nav" role="tablist" aria-label="Settings categories">
          <For each={SETTINGS_TABS}>
            {(tab, index) => (
              <button
                ref={(el) => {
                  navRefs[index()] = el;
                }}
                type="button"
                role="tab"
                class="settings-nav-btn"
                aria-selected={activeTab() === tab.id}
                tabindex={activeTab() === tab.id ? 0 : -1}
                onClick={() => setSettingsTab(tab.id)}
                onKeyDown={(e) => handleNavKeyDown(index(), e)}
              >
                <span>{tab.label}</span>
              </button>
            )}
          </For>
        </div>

        <div class="settings-content">
          <Switch>
            <Match when={activeTab() === "providers"}>
              <Show
                when={vault()}
                fallback={<p class="muted">This server was started without an encrypted provider vault.</p>}
              >
                {(s) => <ProvidersPanel status={s()} open={props.open} />}
              </Show>
            </Match>
            <Match when={activeTab() === "appearance"}>
              <SettingsAppearance />
            </Match>
            <Match when={activeTab() === "vault"}>
              <Show when={vault()} fallback={<p class="muted">This server was started without an encrypted vault.</p>}>
                {(s) => <SettingsVault status={s()} />}
              </Show>
            </Match>
            <Match when={activeTab() === "shortcuts"}>
              <SettingsShortcuts />
            </Match>
          </Switch>

          <Show when={keysMessage().text}>
            <p class="keys-msg" classList={{ error: keysMessage().error }} role="status">
              {keysMessage().text}
            </p>
          </Show>
        </div>
      </div>
    </Dialog>
  );
}
