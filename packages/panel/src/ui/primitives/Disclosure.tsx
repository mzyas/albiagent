import { createEffect, createSignal, type JSX, Show } from "solid-js";
import styles from "./Disclosure.module.css";

export type DisclosureVariant = "card" | "subtle" | "plain";

export interface DisclosureProps {
  summary: JSX.Element;
  open?: boolean;
  defaultOpen?: boolean;
  onOpenChange?: (open: boolean) => void;
  unmountOnClose?: boolean;
  variant?: DisclosureVariant;
  class?: string;
  summaryClass?: string;
  bodyClass?: string;
  "data-phase"?: string;
  /** Set when the element should play its entrance (the page's styles decide what that is). */
  "data-enter"?: string;
  /** A short-lived mark of a state just reached, e.g. a tool that just finished. */
  "data-settled"?: string;
  children: JSX.Element;
}

const VARIANT_CLASS: Record<DisclosureVariant, string | undefined> = {
  card: styles.card,
  subtle: styles.subtle,
  plain: styles.plain,
};

export function Disclosure(props: DisclosureProps) {
  let details!: HTMLDetailsElement;
  const [internalOpen, setInternalOpen] = createSignal(props.defaultOpen ?? false);
  const controlled = () => props.open !== undefined;
  const isOpen = () => (controlled() ? Boolean(props.open) : internalOpen());
  const unmountOnClose = () => props.unmountOnClose ?? true;

  createEffect(() => {
    const want = isOpen();
    if (details.open !== want) details.open = want;
  });

  const classes = () => [styles.details, VARIANT_CLASS[props.variant ?? "card"], props.class].filter(Boolean).join(" ");
  const summaryClasses = () => [styles.summary, props.summaryClass].filter(Boolean).join(" ");

  return (
    <details
      ref={details}
      class={classes()}
      data-phase={props["data-phase"]}
      data-enter={props["data-enter"]}
      data-settled={props["data-settled"]}
      onToggle={(e) => {
        const next = e.currentTarget.open;
        if (!controlled()) setInternalOpen(next);
        if (props.onOpenChange && (!controlled() || next !== isOpen())) {
          props.onOpenChange(next);
        }
      }}
    >
      <summary class={summaryClasses()}>{props.summary}</summary>
      <Show when={!unmountOnClose() || isOpen()}>
        <div class={props.bodyClass}>{props.children}</div>
      </Show>
    </details>
  );
}
