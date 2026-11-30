import { createEffect, For, type JSX } from "solid-js";
import styles from "./Listbox.module.css";
import { nextListboxIndex } from "./navigation.ts";

export interface ListboxProps<T> {
  id: string;
  ariaLabel: string;
  items: readonly T[];
  selectedIndex: number;
  onSelect: (index: number) => void;
  onHighlight?: (index: number) => void;
  renderItem: (item: T, index: number, selected: boolean) => JSX.Element;
  optionIdPrefix?: string;
  placement?: "above" | "below";
  maxHeight?: string;
  class?: string;
}

export interface ComboboxKeyOptions {
  open: boolean;
  count: number;
  selected: number;
  typedInFull?: boolean;
  onHighlight: (index: number) => void;
  onAccept: (index: number) => void;
  onDismiss: () => void;
}

export function handleComboboxKeyDown(e: KeyboardEvent, opts: ComboboxKeyOptions): boolean {
  // keyCode 229 is a key press belonging to an IME (Safari reports it after composition ends).
  const composing = e.isComposing || e.keyCode === 229;
  if (!opts.open || composing) return false;

  const next = nextListboxIndex(opts.selected, opts.count, e.key);
  if (next !== null) {
    e.preventDefault();
    opts.onHighlight(next);
    return true;
  }
  if (e.key === "Escape") {
    e.preventDefault();
    opts.onDismiss();
    return true;
  }
  if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey && !opts.typedInFull)) {
    e.preventDefault();
    opts.onAccept(opts.selected);
    return true;
  }
  return false;
}

export function Listbox<T>(props: ListboxProps<T>) {
  const optionRefs: (HTMLDivElement | undefined)[] = [];

  createEffect(() => {
    const idx = props.selectedIndex;
    optionRefs[idx]?.scrollIntoView({ block: "nearest" });
  });

  const prefix = () => props.optionIdPrefix ?? `${props.id}-opt`;
  const classes = () =>
    [styles.menu, (props.placement ?? "above") === "above" ? styles.above : styles.below, props.class]
      .filter(Boolean)
      .join(" ");

  return (
    <div
      class={classes()}
      id={props.id}
      role="listbox"
      aria-label={props.ariaLabel}
      style={props.maxHeight ? { "max-height": props.maxHeight } : undefined}
    >
      <For each={props.items}>
        {(item, i) => (
          // biome-ignore lint/a11y/useFocusableInteractive: focus stays in the combobox input; options are chosen via keyboard navigation and pointer mirrors them
          <div
            ref={(el) => {
              optionRefs[i()] = el;
            }}
            class={styles.item}
            role="option"
            id={`${prefix()}-${i()}`}
            aria-selected={i() === props.selectedIndex}
            data-selected={i() === props.selectedIndex}
            // Pointer down, not click: a click would first blur the input and close the menu.
            onPointerDown={(e) => {
              e.preventDefault();
              props.onSelect(i());
            }}
            onPointerEnter={() => props.onHighlight?.(i())}
          >
            {props.renderItem(item, i(), i() === props.selectedIndex)}
          </div>
        )}
      </For>
    </div>
  );
}
