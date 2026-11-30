export interface RectBox {
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly bottom: number;
}

export function nextTabIndex(current: number, count: number, key: string): number | null {
  if (count <= 0) return null;
  if (key === "ArrowRight") return (current + 1) % count;
  if (key === "ArrowLeft") return (current - 1 + count) % count;
  if (key === "Home") return 0;
  if (key === "End") return count - 1;
  return null;
}

export function nextListboxIndex(current: number, count: number, key: string): number | null {
  if (count <= 0) return null;
  if (key === "ArrowDown") return (current + 1) % count;
  if (key === "ArrowUp") return (current - 1 + count) % count;
  return null;
}

export function clampWidth(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return min;
  return Math.min(Math.max(min, Math.round(value)), max);
}

export function clampPopoverPosition(opts: {
  anchor: RectBox;
  popover: { readonly width: number; readonly height: number };
  viewport: { readonly width: number; readonly height: number };
  align: "start" | "end";
  side: "bottom" | "top";
  gap?: number;
  margin?: number;
}): { top: number; left: number } {
  const gap = opts.gap ?? 6;
  const margin = opts.margin ?? 8;
  const rawLeft = opts.align === "end" ? opts.anchor.right - opts.popover.width : opts.anchor.left;
  const rawTop = opts.side === "top" ? opts.anchor.top - opts.popover.height - gap : opts.anchor.bottom + gap;

  const maxLeft = Math.max(margin, opts.viewport.width - opts.popover.width - margin);
  const maxTop = Math.max(margin, opts.viewport.height - opts.popover.height - margin);

  return {
    left: Math.min(Math.max(margin, rawLeft), maxLeft),
    top: Math.min(Math.max(margin, rawTop), maxTop),
  };
}
