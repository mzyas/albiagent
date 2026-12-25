import { createEffect, createMemo, createSignal, For, on, Show } from "solid-js";
import { formatTokens } from "../lib/format.ts";
import { liveModelsStamp, modelListNote, modelSuggestions } from "../lib/vault.ts";
import { switchModel } from "../state/actions.ts";
import { liveModels, loadLiveModels } from "../state/models.ts";
import { vault } from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import { ADD_PROVIDER_TARGET, openSettings, setSwitcherOpen, switcherOpen } from "../state/ui.ts";
import { Button, Dot, Popover, TextInput } from "../ui/index.ts";
import { ProviderTabs } from "./ProviderTabs.tsx";

/** The model chip under the message box, with horizontal provider tabs and a clickable model list. */
export function ModelSwitcher() {
  const open = switcherOpen;
  const setOpen = setSwitcherOpen;
  const [picked, setPicked] = createSignal("");
  const [query, setQuery] = createSignal("");

  const options = () => {
    const s = vault();
    return s?.providerOrder?.length ? s.providerOrder : chat.providers;
  };
  const selected = () => {
    const list = options();
    if (list.includes(picked())) return picked();
    if (chat.provider && list.includes(chat.provider)) return chat.provider;
    const providers = vault()?.providers;
    const firstConfigured = providers ? list.find((id) => providers[id]?.configured) : undefined;
    return firstConfigured ?? list[0] ?? "";
  };
  const view = () => vault()?.providers[selected()];
  const live = () => liveModels(selected());
  const suggestions = createMemo(() => modelSuggestions(view(), live()?.models));
  const contextWindows = createMemo(() => {
    const map = new Map<string, number>();
    for (const m of live()?.models ?? []) {
      if (m.contextWindow !== undefined) map.set(m.id, m.contextWindow);
    }
    for (const m of view()?.models ?? []) {
      if (m.contextWindow !== undefined) map.set(m.id, m.contextWindow);
    }
    return map;
  });
  const filteredModels = createMemo(() => {
    const q = query().trim().toLowerCase();
    const list = suggestions();
    return q ? list.filter((m) => m.toLowerCase().includes(q)) : list;
  });
  const note = createMemo(() => modelListNote(view(), live()));
  const stamp = createMemo(() => liveModelsStamp(view()));
  const running = () => chat.status === "running";

  function pickModel(modelId: string) {
    if (running() || !selected()) return;
    switchModel(selected(), modelId);
    setOpen(false);
  }

  // Opening the popover, picking another provider in it, or changing its key asks what it offers now.
  createEffect(() => {
    if (open()) loadLiveModels(selected(), stamp());
  });

  createEffect(
    on(open, (isOpen) => {
      if (isOpen) setQuery("");
    }),
  );

  // A switch (ours or another client's) resets the active provider tab and filter.
  createEffect(
    on(
      () => chat.provider,
      (p) => {
        setPicked(p);
        setQuery("");
      },
    ),
  );

  return (
    <div class="switcher">
      <Popover
        open={open()}
        onOpenChange={setOpen}
        align="end"
        side="top"
        label="Switch model"
        class="switcher-panel"
        trigger={(triggerProps) => (
          <Button
            {...triggerProps}
            variant="ghost"
            class="chip"
            disabled={!chat.ready}
            title={chat.provider ? `${chat.provider} · ${chat.model || "No model"}` : "Switch model"}
          >
            <Show when={chat.ready} fallback={<span class="chip-empty">…</span>}>
              <Show
                when={chat.provider}
                fallback={
                  <>
                    <Dot tone="attention" />
                    <span class="chip-empty">No model</span>
                  </>
                }
              >
                <span class="chip-model">{chat.model || "No model"}</span>
              </Show>
            </Show>
            <span aria-hidden="true">▾</span>
          </Button>
        )}
      >
        <ProviderTabs
          ids={options()}
          selected={selected()}
          providers={vault()?.providers}
          ariaLabel="Providers"
          onSelect={(id) => {
            setPicked(id);
            setQuery("");
          }}
          addAction={
            vault()
              ? {
                  label: "+",
                  title: "Add provider in Settings",
                  ariaLabel: "Add provider",
                  onClick: () => {
                    setOpen(false);
                    openSettings("providers", ADD_PROVIDER_TARGET);
                  },
                }
              : undefined
          }
        />

        <form
          class="stack"
          aria-label="Filter or enter custom model"
          onSubmit={(e) => {
            e.preventDefault();
            pickModel(query().trim());
          }}
        >
          <TextInput
            id="sw-model"
            aria-label="Model ID or filter"
            placeholder="Filter or type model ID, then Enter…"
            value={query()}
            onInput={(e) => setQuery(e.currentTarget.value)}
          />
        </form>

        <Show when={running()}>
          <p class="warn">Wait for the current turn to finish before switching.</p>
        </Show>

        <ul class="switcher-models" aria-label="Models">
          <For each={filteredModels()}>
            {(modelId) => {
              const isCurrent = () => selected() === chat.provider && modelId === chat.model;
              const cw = () => contextWindows().get(modelId);
              return (
                <li>
                  <Button
                    type="button"
                    variant="ghost"
                    class="switcher-model-btn"
                    data-active={isCurrent() ? "true" : undefined}
                    disabled={running()}
                    onClick={() => pickModel(modelId)}
                  >
                    <span>{modelId}</span>
                    <span class="switcher-model-meta">
                      <Show when={cw()}>{(n) => <span>{formatTokens(n())}</span>}</Show>
                      <Show when={isCurrent()}>
                        <span aria-hidden="true">✓</span>
                      </Show>
                    </span>
                  </Button>
                </li>
              );
            }}
          </For>
          <Show when={filteredModels().length === 0}>
            <li class="muted switcher-empty">
              {query().trim() ? `Press Enter to use "${query().trim()}"` : "No listed models"}
            </li>
          </Show>
        </ul>

        <Show when={note().error}>{(err) => <p class="form-error">{err()}</p>}</Show>
        <Show when={!note().error && note().hint}>
          {(hint) => (
            <div class="switcher-footer">
              <p class="muted">{hint()}</p>
              <Show when={view() && !view()?.configured}>
                <Button
                  type="button"
                  variant="link"
                  onClick={() => {
                    setOpen(false);
                    openSettings("providers", selected());
                  }}
                >
                  Configure in Settings
                </Button>
              </Show>
            </div>
          )}
        </Show>
      </Popover>
    </div>
  );
}
