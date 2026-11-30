export interface VirtualRangeInput {
  readonly count: number;
  readonly scrollTop: number;
  readonly viewportHeight: number;
  readonly overscan: number;
  readonly heights: readonly number[];
  readonly defaultHeight: number;
}

export interface VirtualRange {
  readonly start: number;
  readonly end: number;
  readonly totalHeight: number;
  readonly offsetTop: number;
  readonly offsets: readonly number[];
}

export function computeVirtualRange(opts: VirtualRangeInput): VirtualRange {
  const { count, scrollTop, viewportHeight, overscan, heights, defaultHeight } = opts;
  const offsets = new Array<number>(count + 1);
  offsets[0] = 0;

  let acc = 0;
  for (let i = 0; i < count; i++) {
    const measured = heights[i];
    const size = measured !== undefined && measured > 0 ? measured : defaultHeight;
    acc += size;
    offsets[i + 1] = acc;
  }

  if (count === 0) {
    return { start: 0, end: 0, totalHeight: 0, offsetTop: 0, offsets };
  }

  const clampedTop = Math.max(0, scrollTop);
  let lo = 0;
  let hi = count;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    const bottom = offsets[mid + 1] ?? 0;
    if (bottom <= clampedTop) lo = mid + 1;
    else hi = mid;
  }
  const visibleStart = Math.min(lo, count - 1);

  const limit = clampedTop + Math.max(0, viewportHeight);
  let elo = visibleStart;
  let ehi = count;
  while (elo < ehi) {
    const mid = (elo + ehi) >>> 1;
    const top = offsets[mid] ?? 0;
    if (top < limit) elo = mid + 1;
    else ehi = mid;
  }
  const visibleEnd = Math.max(visibleStart + 1, elo);

  const safeOverscan = Math.max(0, overscan);
  const start = Math.max(0, visibleStart - safeOverscan);
  const end = Math.min(count, visibleEnd + safeOverscan);
  const offsetTop = offsets[start] ?? 0;

  return {
    start,
    end,
    totalHeight: acc,
    offsetTop,
    offsets,
  };
}

export function adjustScrollForResize(opts: {
  readonly stickToBottom: boolean;
  readonly changedIndex: number;
  readonly firstVisibleIndex: number;
  readonly deltaHeight: number;
}): number {
  if (opts.stickToBottom || opts.deltaHeight === 0) return 0;
  if (opts.changedIndex < opts.firstVisibleIndex) return opts.deltaHeight;
  return 0;
}
