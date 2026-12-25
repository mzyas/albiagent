export const palette = {
  space: {
    0: "0px",
    1: "4px",
    2: "8px",
    3: "12px",
    4: "16px",
    5: "20px",
    6: "24px",
    8: "32px",
  },
  radius: {
    sm: "4px",
    md: "8px",
    lg: "10px",
    xl: "14px",
    full: "999px",
  },
  font: {
    sans: '"Google Sans Flex", system-ui, -apple-system, "Segoe UI", "PingFang SC", "Microsoft YaHei", "Noto Sans CJK SC", sans-serif',
    mono: '"Google Sans Code", ui-monospace, SFMono-Regular, Menlo, Consolas, "Cascadia Mono", monospace',
  },
  text: {
    xs: "11px",
    sm: "12px",
    base: "13px",
    md: "14px",
    body: "14px",
    lg: "16px",
    xl: "22px",
  },
  leading: {
    none: "1",
    tight: "1.2",
    snug: "1.3",
    normal: "1.5",
    body: "1.55",
  },
  motion: {
    fast: "120ms",
    normal: "180ms",
    slow: "320ms",
  },
  easing: {
    /** Settles quickly without overshoot: entrances, width changes. */
    standard: "cubic-bezier(0.2, 0, 0, 1)",
    /** A small overshoot for confirmations (a check that pops). */
    emphasized: "cubic-bezier(0.34, 1.56, 0.64, 1)",
  },
  layout: {
    column: "720px",
    sidebar: "240px",
    pane: "360px",
    paneWide: "640px",
    header: "36px",
  },
  z: {
    menu: "5",
    drawer: "6",
    popover: "10",
  },
} as const;

export type Palette = typeof palette;
