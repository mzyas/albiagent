import {
  type Accessor,
  createEffect,
  createMemo,
  createSignal,
  For,
  type JSX,
  on,
  onCleanup,
  onMount,
  Show,
} from "solid-js";
import styles from "./VirtualList.module.css";
import { adjustScrollForResize, computeVirtualRange } from "./virtual.ts";

export interface VirtualListHandle {
  scrollToBottom: () => void;
  scrollToIndex: (index: number) => void;
}

export interface VirtualListProps<T> {
  items: readonly T[];
  estimateSize: number;
  overscan?: number;
  gap?: number;
  resetKey?: unknown;
  stickToBottom?: Accessor<boolean>;
  onStickChange?: (stuck: boolean) => void;
  onOverflowChange?: (overflowing: boolean) => void;
  scrollRef?: (handle: VirtualListHandle) => void;
  header?: JSX.Element;
  footer?: JSX.Element;
  empty?: JSX.Element;
  class?: string;
  innerClass?: string;
  children: (item: T, index: Accessor<number>) => JSX.Element;
}

export function VirtualList<T>(props: VirtualListProps<T>) {
  let scroller!: HTMLDivElement;
  let inner!: HTMLDivElement;

  let heights: number[] = [];
  let lastScrollTop = 0;
  let scrollFrame = 0;
  let pinFrame = 0;
  let lastKnownFirstVisible = 0;

  const [windowState, setWindowState] = createSignal({
    start: 0,
    end: 0,
    totalHeight: 0,
    offsetTop: 0,
  });

  const overscan = () => props.overscan ?? 8;

  function applyLayout(targetScrollTop?: number) {
    const count = props.items.length;
    if (heights.length > count) heights.length = count;
    const viewportHeight = scroller ? scroller.clientHeight : 0;
    const scrollTop = targetScrollTop ?? (scroller ? scroller.scrollTop : 0);
    const next = computeVirtualRange({
      count,
      scrollTop,
      viewportHeight,
      overscan: overscan(),
      heights,
      defaultHeight: props.estimateSize,
    });
    lastKnownFirstVisible = next.start;

    const prev = windowState();
    if (
      prev.start !== next.start ||
      prev.end !== next.end ||
      prev.totalHeight !== next.totalHeight ||
      prev.offsetTop !== next.offsetTop
    ) {
      setWindowState({
        start: next.start,
        end: next.end,
        totalHeight: next.totalHeight,
        offsetTop: next.offsetTop,
      });
    }
    if (scroller) {
      props.onOverflowChange?.(scroller.scrollHeight > scroller.clientHeight);
    }
  }

  function pinBottom() {
    if (!scroller) return;
    scroller.scrollTop = scroller.scrollHeight;
    lastScrollTop = scroller.scrollTop;
    applyLayout(scroller.scrollTop);
  }

  function schedulePinBottom() {
    if (pinFrame) return;
    pinFrame = requestAnimationFrame(() => {
      pinFrame = 0;
      if (props.stickToBottom?.()) pinBottom();
    });
  }

  function scrollToIndex(index: number) {
    if (!scroller || props.items.length === 0) return;
    const clamped = Math.min(Math.max(0, index), props.items.length - 1);
    const range = computeVirtualRange({
      count: props.items.length,
      scrollTop: scroller.scrollTop,
      viewportHeight: scroller.clientHeight,
      overscan: overscan(),
      heights,
      defaultHeight: props.estimateSize,
    });
    const top = range.offsets[clamped] ?? 0;
    scroller.scrollTop = top;
    lastScrollTop = scroller.scrollTop;
    applyLayout(scroller.scrollTop);
  }

  const rowObserver = new ResizeObserver((entries) => {
    let changed = false;
    const stuck = props.stickToBottom?.() === true;
    let scrollAdjust = 0;

    for (const entry of entries) {
      const el = entry.target as HTMLElement;
      const rawIdx = el.dataset.vindex;
      if (rawIdx === undefined) continue;
      const idx = Number(rawIdx);
      if (!Number.isInteger(idx) || idx < 0 || idx >= props.items.length) continue;

      const measured = Math.round(entry.borderBoxSize[0]?.blockSize ?? el.offsetHeight);
      if (measured <= 0) continue;

      const prev = heights[idx] ?? props.estimateSize;
      if (heights[idx] !== measured) {
        heights[idx] = measured;
        changed = true;
        scrollAdjust += adjustScrollForResize({
          stickToBottom: stuck,
          changedIndex: idx,
          firstVisibleIndex: lastKnownFirstVisible,
          deltaHeight: measured - prev,
        });
      }
    }

    if (changed) {
      if (scrollAdjust !== 0 && !stuck && scroller) {
        scroller.scrollTop += scrollAdjust;
        lastScrollTop = scroller.scrollTop;
      }
      applyLayout();
      if (stuck) schedulePinBottom();
    }
  });
  onCleanup(() => rowObserver.disconnect());

  onMount(() => {
    props.scrollRef?.({
      scrollToBottom: () => {
        pinBottom();
        schedulePinBottom();
      },
      scrollToIndex,
    });

    const containerObserver = new ResizeObserver(() => {
      applyLayout();
      if (props.stickToBottom?.()) schedulePinBottom();
    });
    containerObserver.observe(scroller);
    containerObserver.observe(inner);

    onCleanup(() => {
      containerObserver.disconnect();
      if (scrollFrame) cancelAnimationFrame(scrollFrame);
      if (pinFrame) cancelAnimationFrame(pinFrame);
    });

    applyLayout();
  });

  createEffect(
    on(
      () => props.resetKey,
      () => {
        heights = [];
        lastKnownFirstVisible = 0;
        if (scroller) {
          scroller.scrollTop = 0;
          lastScrollTop = 0;
        }
        applyLayout(0);
      },
      { defer: true },
    ),
  );

  createEffect(
    on(
      () => props.items.length,
      (len, prevLen) => {
        if (len === 0) {
          heights = [];
          lastKnownFirstVisible = 0;
          applyLayout(0);
          return;
        }
        const stuck = props.stickToBottom?.() === true;
        if (stuck && (prevLen === 0 || len > (prevLen ?? 0))) {
          // Jump straight toward the bottom range on initial load or append so top rows aren't mounted first.
          const estimatedTotal = len * props.estimateSize;
          const viewport = scroller ? scroller.clientHeight : 0;
          applyLayout(Math.max(0, estimatedTotal - viewport));
          schedulePinBottom();
        } else {
          applyLayout();
        }
      },
    ),
  );

  function onScroll() {
    if (!scroller) return;
    const currentTop = scroller.scrollTop;
    const dist = scroller.scrollHeight - currentTop - scroller.clientHeight;
    if (dist < 80) {
      props.onStickChange?.(true);
    } else if (currentTop < lastScrollTop) {
      props.onStickChange?.(false);
    }
    lastScrollTop = currentTop;

    if (!scrollFrame) {
      scrollFrame = requestAnimationFrame(() => {
        scrollFrame = 0;
        applyLayout();
      });
    }
  }

  const visibleIndices = createMemo(() => {
    const { start, end } = windowState();
    const out: number[] = [];
    for (let i = start; i < end; i++) out.push(i);
    return out;
  });

  return (
    <div ref={scroller} class={[styles.scroller, props.class].filter(Boolean).join(" ")} onScroll={onScroll}>
      <div ref={inner} class={[styles.inner, props.innerClass].filter(Boolean).join(" ")}>
        {props.header}
        <Show when={props.items.length > 0} fallback={props.empty}>
          <div class={styles.viewport} style={{ height: `${windowState().totalHeight}px` }}>
            <div class={styles.window} style={{ transform: `translateY(${windowState().offsetTop}px)` }}>
              <For each={visibleIndices()}>
                {(idx) => (
                  <div
                    data-vindex={idx}
                    class={styles.row}
                    style={props.gap ? { "padding-bottom": `${props.gap}px` } : undefined}
                    ref={(el) => {
                      rowObserver.observe(el);
                      onCleanup(() => rowObserver.unobserve(el));
                    }}
                  >
                    <Show when={props.items[idx]} keyed>
                      {(item) => props.children(item, () => idx)}
                    </Show>
                  </div>
                )}
              </For>
            </div>
          </div>
        </Show>
        {props.footer}
      </div>
    </div>
  );
}
