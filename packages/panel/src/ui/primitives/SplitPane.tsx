import { type JSX, onCleanup, Show } from "solid-js";
import { clampWidth } from "./navigation.ts";
import styles from "./SplitPane.module.css";

export interface SplitPaneProps {
  leftOpen: boolean;
  left: JSX.Element;
  leftWidth: number;
  leftMin?: number;
  leftMax?: number;
  onLeftResize: (width: number) => void;
  rightOpen: boolean;
  right: JSX.Element;
  rightWidth: number;
  rightWide?: boolean;
  rightMin?: number;
  rightMax?: number;
  onRightResize: (width: number) => void;
  class?: string;
  children: JSX.Element;
}

const KEYBOARD_STEP = 16;

export function SplitPane(props: SplitPaneProps) {
  let shell!: HTMLDivElement;
  let leftEl: HTMLDivElement | undefined;
  let rightEl: HTMLDivElement | undefined;
  let cleanupDrag: (() => void) | undefined;

  onCleanup(() => cleanupDrag?.());

  const leftMin = () => props.leftMin ?? 200;
  const leftMax = () => props.leftMax ?? 420;
  const rightMin = () => props.rightMin ?? 280;
  const rightMax = () => props.rightMax ?? 680;

  function startDrag(side: "left" | "right", startEvent: PointerEvent) {
    if (startEvent.button !== 0) return;
    startEvent.preventDefault();
    cleanupDrag?.();

    const targetEl = side === "left" ? leftEl : rightEl;
    const min = side === "left" ? leftMin() : rightMin();
    const max = side === "left" ? leftMax() : rightMax();
    const cssVarName = side === "left" ? "--al-sidebar-w" : "--al-pane-w";
    const startWidth = targetEl
      ? targetEl.getBoundingClientRect().width
      : side === "left"
        ? props.leftWidth
        : props.rightWidth;
    const startX = startEvent.clientX;
    let latest = clampWidth(startWidth, min, max);
    let raf = 0;

    const handle = startEvent.currentTarget as HTMLElement;
    handle.setPointerCapture?.(startEvent.pointerId);

    const onMove = (e: PointerEvent) => {
      const dx = side === "left" ? e.clientX - startX : startX - e.clientX;
      latest = clampWidth(startWidth + dx, min, max);
      if (!raf) {
        raf = requestAnimationFrame(() => {
          raf = 0;
          shell.style.setProperty(cssVarName, `${latest}px`);
        });
      }
    };

    const finish = () => {
      cleanupDrag?.();
      cleanupDrag = undefined;
      shell.style.setProperty(cssVarName, `${latest}px`);
      if (side === "left") props.onLeftResize(latest);
      else props.onRightResize(latest);
    };

    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", finish);
    window.addEventListener("pointercancel", finish);

    cleanupDrag = () => {
      if (raf) cancelAnimationFrame(raf);
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", finish);
      window.removeEventListener("pointercancel", finish);
    };
  }

  function onHandleKeyDown(side: "left" | "right", e: KeyboardEvent) {
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
    e.preventDefault();
    const min = side === "left" ? leftMin() : rightMin();
    const max = side === "left" ? leftMax() : rightMax();
    const current = side === "left" ? props.leftWidth : (rightEl?.getBoundingClientRect().width ?? props.rightWidth);
    const dir = e.key === "ArrowRight" ? 1 : -1;
    const delta = side === "left" ? dir * KEYBOARD_STEP : -dir * KEYBOARD_STEP;
    const next = clampWidth(current + delta, min, max);
    if (side === "left") props.onLeftResize(next);
    else props.onRightResize(next);
  }

  const paneCssWidth = () => (props.rightWide ? "min(640px, 55vw)" : `${props.rightWidth}px`);

  return (
    <div
      ref={shell}
      class={[styles.shell, props.class].filter(Boolean).join(" ")}
      style={{
        "--al-sidebar-w": `${props.leftWidth}px`,
        "--al-pane-w": paneCssWidth(),
      }}
    >
      <Show when={props.leftOpen}>
        <div ref={leftEl} class={styles.left}>
          {props.left}
        </div>
        {/* biome-ignore lint/a11y/useSemanticElements: interactive WAI-ARIA window splitter uses a focusable separator control rather than a thematic <hr> break */}
        <div
          class={styles.handle}
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize sessions sidebar"
          aria-valuemin={leftMin()}
          aria-valuemax={leftMax()}
          aria-valuenow={props.leftWidth}
          tabindex={0}
          onPointerDown={(e) => startDrag("left", e)}
          onKeyDown={(e) => onHandleKeyDown("left", e)}
        />
      </Show>
      <div class={styles.center}>{props.children}</div>
      <Show when={props.rightOpen}>
        {/* biome-ignore lint/a11y/useSemanticElements: interactive WAI-ARIA window splitter uses a focusable separator control rather than a thematic <hr> break */}
        <div
          class={styles.handle}
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize workspace pane"
          aria-valuemin={rightMin()}
          aria-valuemax={rightMax()}
          aria-valuenow={props.rightWidth}
          tabindex={0}
          onPointerDown={(e) => startDrag("right", e)}
          onKeyDown={(e) => onHandleKeyDown("right", e)}
        />
        <div ref={rightEl} class={styles.right} data-wide={props.rightWide}>
          {props.right}
        </div>
      </Show>
    </div>
  );
}
