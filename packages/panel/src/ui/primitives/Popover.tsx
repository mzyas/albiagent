import { createEffect, type JSX, onCleanup, Show } from "solid-js";
import { clampPopoverPosition } from "./navigation.ts";
import styles from "./Popover.module.css";

export interface PopoverTriggerProps {
  readonly ref: (el: HTMLElement) => void;
  readonly onPointerDown: () => void;
  readonly onClick: () => void;
  readonly "aria-expanded": boolean;
  readonly "aria-haspopup": "dialog";
}

export interface PopoverProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  align?: "start" | "end";
  side?: "bottom" | "top";
  /** Where in the window to open instead of at the trigger: a context menu opens at the pointer. */
  at?: { x: number; y: number } | undefined;
  label: string;
  width?: string;
  class?: string;
  trigger: (triggerProps: PopoverTriggerProps) => JSX.Element;
  children: JSX.Element;
}

/** Whether any popover is open, which then takes Escape for itself. */
export function popoverOpen(): boolean {
  return document.querySelector("[popover]:popover-open") !== null;
}

export function Popover(props: PopoverProps) {
  let triggerEl: HTMLElement | undefined;
  let panel!: HTMLDivElement;
  let ignoreNextClick = false;

  function updatePosition() {
    if (!triggerEl || !panel.matches(":popover-open")) return;
    const anchor = props.at ? new DOMRect(props.at.x, props.at.y, 0, 0) : triggerEl.getBoundingClientRect();
    const box = panel.getBoundingClientRect();
    const pos = clampPopoverPosition({
      anchor,
      popover: { width: box.width, height: box.height },
      viewport: { width: window.innerWidth, height: window.innerHeight },
      align: props.at ? "start" : (props.align ?? "end"),
      side: props.side ?? "bottom",
    });
    panel.style.left = `${pos.left}px`;
    panel.style.top = `${pos.top}px`;
  }

  createEffect(() => {
    if (props.open) {
      if (!panel.matches(":popover-open")) panel.showPopover();
      updatePosition();
      // Content that arrives after opening changes the size, and a panel above its trigger has to move up.
      const observer = new ResizeObserver(updatePosition);
      observer.observe(panel);
      window.addEventListener("resize", updatePosition);
      onCleanup(() => {
        observer.disconnect();
        window.removeEventListener("resize", updatePosition);
      });
    } else if (panel.matches(":popover-open")) {
      panel.hidePopover();
    }
  });

  const classes = () => [styles.panel, props.class].filter(Boolean).join(" ");

  return (
    <>
      {props.trigger({
        ref: (el) => {
          triggerEl = el;
        },
        onPointerDown: () => {
          // Clicking the trigger while open causes popover="auto" light-dismiss on pointerdown;
          // suppress the matching click so it does not immediately reopen.
          ignoreNextClick = props.open;
        },
        onClick: () => {
          if (ignoreNextClick) {
            ignoreNextClick = false;
            return;
          }
          props.onOpenChange(!props.open);
        },
        "aria-expanded": props.open,
        "aria-haspopup": "dialog",
      })}
      <div
        ref={panel}
        popover="auto"
        role="dialog"
        aria-label={props.label}
        class={classes()}
        style={props.width ? { width: props.width } : undefined}
        onToggle={(e) => {
          const isOpen = e.newState === "open";
          if (isOpen !== props.open) props.onOpenChange(isOpen);
        }}
      >
        <Show when={props.open}>{props.children}</Show>
      </div>
    </>
  );
}
