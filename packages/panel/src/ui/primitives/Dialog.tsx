import { createEffect, createUniqueId, type JSX, Show } from "solid-js";
import { Button } from "./Button.tsx";
import styles from "./Dialog.module.css";

export type DialogSize = "sm" | "md" | "lg";

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title: string;
  size?: DialogSize;
  unmountOnClose?: boolean;
  class?: string;
  children: JSX.Element;
}

const SIZE_CLASS: Record<DialogSize, string | undefined> = {
  sm: styles.sm,
  md: styles.md,
  lg: styles.lg,
};

export function Dialog(props: DialogProps) {
  let dialog!: HTMLDialogElement;
  const titleId = createUniqueId();
  const unmountOnClose = () => props.unmountOnClose ?? true;

  createEffect(() => {
    if (props.open && !dialog.open) {
      dialog.showModal();
    } else if (!props.open && dialog.open) {
      dialog.close();
    }
  });

  const classes = () => [styles.dialog, SIZE_CLASS[props.size ?? "md"], props.class].filter(Boolean).join(" ");

  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: closing on a backdrop click is a mouse convenience; Escape and the Close button already close the dialog
    <dialog
      ref={dialog}
      class={classes()}
      aria-labelledby={titleId}
      onClose={() => {
        if (props.open) props.onClose();
      }}
      onClick={(e) => {
        if (e.target === dialog) dialog.close();
      }}
    >
      <div class={styles.inner}>
        <div class={styles.head}>
          <h2 id={titleId}>{props.title}</h2>
          <Button variant="ghost" aria-label="Close" onClick={() => dialog.close()}>
            ×
          </Button>
        </div>
        <Show when={!unmountOnClose() || props.open}>{props.children}</Show>
      </div>
    </dialog>
  );
}
