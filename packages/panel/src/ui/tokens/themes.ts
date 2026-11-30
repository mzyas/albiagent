export interface SemanticTheme {
  readonly bg: {
    readonly canvas: string;
    readonly surface: string;
    readonly sunken: string;
  };
  readonly fg: {
    readonly primary: string;
    readonly muted: string;
    readonly onAccent: string;
    readonly onAttention: string;
  };
  readonly border: {
    readonly subtle: string;
    readonly strong: string;
  };
  readonly accent: {
    readonly working: string;
    readonly workingSoft: string;
    readonly attention: string;
    readonly attentionFg: string;
    readonly attentionSoft: string;
  };
  readonly status: {
    readonly danger: string;
    readonly success: string;
  };
  readonly shadow: {
    readonly popover: string;
    readonly floating: string;
    readonly backdrop: string;
  };
}

export const lightTheme = {
  bg: {
    canvas: "#f7f7f5",
    surface: "#ffffff",
    sunken: "#f0efec",
  },
  fg: {
    primary: "#1d1d1b",
    muted: "#6b6b66",
    onAccent: "#ffffff",
    onAttention: "#1d1d1b",
  },
  border: {
    subtle: "#e3e2dd",
    strong: "#6b6b66",
  },
  accent: {
    working: "#2f6fdb",
    workingSoft: "#e8f0fd",
    attention: "#e0a526",
    attentionFg: "#8a5a00",
    attentionSoft: "#fff6dd",
  },
  status: {
    danger: "#c0392b",
    success: "#2f855a",
  },
  shadow: {
    popover: "0 8px 24px rgb(0 0 0 / 0.18)",
    floating: "0 4px 14px rgb(0 0 0 / 0.2)",
    backdrop: "rgb(0 0 0 / 0.45)",
  },
} as const satisfies SemanticTheme;

export const darkTheme = {
  bg: {
    canvas: "#121214",
    surface: "#1a1a1d",
    sunken: "#222226",
  },
  fg: {
    primary: "#e8e8ea",
    muted: "#9a9aa3",
    onAccent: "#ffffff",
    onAttention: "#1d1d1b",
  },
  border: {
    subtle: "#2c2c32",
    strong: "#9a9aa3",
  },
  accent: {
    working: "#6ea2f0",
    workingSoft: "#1b2740",
    attention: "#f0b93a",
    attentionFg: "#f0c46a",
    attentionSoft: "#2c2411",
  },
  status: {
    danger: "#f07a6c",
    success: "#5fc08a",
  },
  shadow: {
    popover: "0 8px 24px rgb(0 0 0 / 0.18)",
    floating: "0 4px 14px rgb(0 0 0 / 0.2)",
    backdrop: "rgb(0 0 0 / 0.45)",
  },
} as const satisfies SemanticTheme;
