import { createEffect, createUniqueId, For, type JSX, Show } from "solid-js";
import { Badge } from "./Badge.tsx";
import { nextTabIndex } from "./navigation.ts";
import styles from "./Tabs.module.css";

export interface TabItem<T extends string = string> {
  readonly id: T;
  readonly label: string;
  readonly badge?: number | string;
}

export interface TabsProps<T extends string = string> {
  items: readonly TabItem<T>[];
  value: T;
  onChange: (id: T) => void;
  ariaLabel: string;
  panelId?: string;
  trailing?: JSX.Element;
  class?: string;
  headerClass?: string;
  panelClass?: string;
  children: JSX.Element;
}

export function Tabs<T extends string>(props: TabsProps<T>) {
  const baseId = createUniqueId();
  const tabRefs: (HTMLButtonElement | undefined)[] = [];
  const tabId = (id: T) => `${baseId}-tab-${id}`;
  const panelId = () => props.panelId ?? `${baseId}-panel`;

  // The selected tab may be one that the list has scrolled out of sight, if something else than a click chose it.
  createEffect(() => {
    const selected = props.items.findIndex((t) => t.id === props.value);
    tabRefs[selected]?.scrollIntoView({ block: "nearest", inline: "nearest" });
  });

  return (
    <div class={[styles.root, props.class].filter(Boolean).join(" ")}>
      <div class={[styles.header, props.headerClass].filter(Boolean).join(" ")}>
        <div class={styles.list} role="tablist" aria-label={props.ariaLabel}>
          <For each={props.items}>
            {(tab, index) => (
              <button
                ref={(el) => {
                  tabRefs[index()] = el;
                }}
                type="button"
                role="tab"
                id={tabId(tab.id)}
                class={styles.tab}
                aria-selected={props.value === tab.id}
                aria-controls={panelId()}
                tabindex={props.value === tab.id ? 0 : -1}
                onClick={() => props.onChange(tab.id)}
                onKeyDown={(e) => {
                  const nextIdx = nextTabIndex(index(), props.items.length, e.key);
                  if (nextIdx === null) return;
                  const target = props.items[nextIdx];
                  if (!target) return;
                  e.preventDefault();
                  props.onChange(target.id);
                  tabRefs[nextIdx]?.focus();
                }}
              >
                {tab.label}
                <Show when={tab.badge !== undefined}>
                  <Badge variant="count" tone="working">
                    {tab.badge}
                  </Badge>
                </Show>
              </button>
            )}
          </For>
        </div>
        <Show when={props.trailing}>
          <div class={styles.trailing}>{props.trailing}</div>
        </Show>
      </div>
      <div
        class={[styles.panel, props.panelClass].filter(Boolean).join(" ")}
        role="tabpanel"
        id={panelId()}
        aria-labelledby={tabId(props.value)}
      >
        {props.children}
      </div>
    </div>
  );
}
