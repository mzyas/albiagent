import { For, Show } from "solid-js";
import type { ProviderSecretView } from "../protocol.ts";
import { nextTabIndex } from "../ui/primitives/navigation.ts";

export interface ProviderTabsProps {
  ids: readonly string[];
  selected: string;
  providers?: Readonly<Record<string, ProviderSecretView>>;
  ariaLabel: string;
  onSelect: (id: string) => void;
  addAction?: {
    label: string;
    title?: string;
    ariaLabel?: string;
    selected?: boolean;
    asTab?: boolean;
    onClick: () => void;
  };
}

export function ProviderTabs(props: ProviderTabsProps) {
  const tabRefs: (HTMLButtonElement | undefined)[] = [];
  const tabCount = () => (props.addAction?.asTab ? props.ids.length + 1 : props.ids.length);
  const hasSelectedTab = () => Boolean(props.addAction?.selected || props.ids.includes(props.selected));

  function handleTabKeyDown(index: number, e: KeyboardEvent) {
    const nextIdx = nextTabIndex(index, tabCount(), e.key);
    if (nextIdx === null) return;
    e.preventDefault();
    if (nextIdx < props.ids.length) {
      const targetId = props.ids[nextIdx];
      if (targetId !== undefined) props.onSelect(targetId);
    } else if (props.addAction?.asTab) {
      props.addAction.onClick();
    }
    tabRefs[nextIdx]?.focus();
  }

  return (
    <div class="provider-tabs" role="tablist" aria-label={props.ariaLabel}>
      <For each={props.ids}>
        {(id, index) => {
          const view = () => props.providers?.[id];
          const active = () => !props.addAction?.selected && id === props.selected;
          const focusable = () => active() || (!hasSelectedTab() && index() === 0);
          return (
            <button
              ref={(el) => {
                tabRefs[index()] = el;
              }}
              type="button"
              role="tab"
              class="provider-tab"
              aria-selected={active()}
              tabindex={focusable() ? 0 : -1}
              title={view()?.problem ?? id}
              onClick={() => props.onSelect(id)}
              onKeyDown={(e) => handleTabKeyDown(index(), e)}
            >
              <Show when={view()}>
                {(v) => <span class="provider-tab-dot" data-ready={v().configured ? "true" : undefined} />}
              </Show>
              <span>{view()?.name ?? id}</span>
            </button>
          );
        }}
      </For>
      <Show when={props.addAction}>
        {(add) => (
          <Show
            when={add().asTab}
            fallback={
              <button
                type="button"
                class="provider-tab provider-tab-add"
                title={add().title}
                aria-label={add().ariaLabel}
                onClick={() => add().onClick()}
              >
                {add().label}
              </button>
            }
          >
            <button
              ref={(el) => {
                tabRefs[props.ids.length] = el;
              }}
              type="button"
              role="tab"
              class="provider-tab provider-tab-add"
              aria-selected={add().selected === true}
              tabindex={add().selected ? 0 : -1}
              title={add().title}
              aria-label={add().ariaLabel}
              onClick={() => add().onClick()}
              onKeyDown={(e) => handleTabKeyDown(props.ids.length, e)}
            >
              {add().label}
            </button>
          </Show>
        )}
      </Show>
    </div>
  );
}
