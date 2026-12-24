export interface SemanticTheme {
  readonly bg: {
    readonly canvas: string;
    readonly surface: string;
    readonly sunken: string;
    readonly topbar: string;
    readonly sidebar: string;
    readonly pane: string;
    readonly composer: string;
    readonly active: string;
    readonly userBubble: string;
    readonly insertBubble: string;
    readonly tool: string;
    readonly stopBg: string;
  };
  readonly fg: {
    readonly primary: string;
    readonly muted: string;
    readonly onAccent: string;
    /** The label on `surface.ctaBg`, which can be far lighter than an accent. */
    readonly onCta: string;
    readonly onAttention: string;
  };
  readonly border: {
    readonly subtle: string;
    readonly strong: string;
    readonly panel: string;
    readonly attention: string;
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
    readonly panel: string;
    readonly attention: string;
    readonly cta: string;
  };
  readonly surface: {
    readonly gap: string;
    readonly radius: string;
    readonly blur: string;
    readonly ctaBg: string;
    readonly aurora: string;
  };
}

/** Style D: Tonal Zen (Default Light — quiet borderless zone separation). */
export const lightTheme = {
  bg: {
    canvas: "#ffffff",
    surface: "#ffffff",
    sunken: "#f4f5f8",
    topbar: "#ffffff",
    sidebar: "#f2f3f6",
    pane: "#f7f8fa",
    composer: "#f3f4f7",
    active: "#e4e6ec",
    userBubble: "#f1f3f6",
    insertBubble: "#e6f4f0",
    tool: "#f4f5f8",
    stopBg: "#fcecec",
  },
  fg: {
    primary: "#18181b",
    muted: "#646975",
    onAccent: "#ffffff",
    onCta: "#ffffff",
    onAttention: "#ffffff",
  },
  border: {
    subtle: "#e4e6ec",
    strong: "#646975",
    panel: "transparent",
    attention: "transparent",
  },
  accent: {
    working: "#147d64",
    workingSoft: "#e6f4f0",
    attention: "#c66e35",
    attentionFg: "#8c4e22",
    attentionSoft: "#f6efe8",
  },
  status: {
    danger: "#b91c1c",
    success: "#16a34a",
  },
  shadow: {
    popover: "0 10px 28px rgb(15 23 42 / 0.12)",
    floating: "0 4px 16px rgb(15 23 42 / 0.12)",
    backdrop: "rgb(15 23 42 / 0.36)",
    panel: "none",
    attention: "none",
    cta: "none",
  },
  surface: {
    gap: "0px",
    radius: "0px",
    blur: "0px",
    ctaBg: "#147d64",
    aurora: "none",
  },
} as const satisfies SemanticTheme;

/** Style C: Smoked Acrylic (Default Dark — translucent dark slabs over subtle midnight aurora). */
export const darkTheme = {
  bg: {
    canvas: "#0d1017",
    surface: "#171b26",
    sunken: "rgb(255 255 255 / 0.07)",
    topbar: "rgb(23 27 38 / 0.78)",
    sidebar: "rgb(23 27 38 / 0.74)",
    pane: "rgb(23 27 38 / 0.74)",
    composer: "rgb(27 32 45 / 0.86)",
    active: "rgb(31 42 64 / 0.9)",
    userBubble: "rgb(30 43 69 / 0.88)",
    insertBubble: "rgb(18 45 58 / 0.9)",
    tool: "rgb(255 255 255 / 0.06)",
    stopBg: "rgb(59 24 32 / 0.92)",
  },
  fg: {
    primary: "#f1f5f9",
    muted: "#94a3b8",
    onAccent: "#ffffff",
    onCta: "#ffffff",
    onAttention: "#141413",
  },
  border: {
    subtle: "rgb(255 255 255 / 0.11)",
    strong: "#94a3b8",
    panel: "rgb(255 255 255 / 0.11)",
    attention: "rgb(167 139 250 / 0.38)",
  },
  accent: {
    working: "#60a5fa",
    workingSoft: "#1e3a5f",
    attention: "#c4b5fd",
    attentionFg: "#ddd6fe",
    attentionSoft: "rgb(35 26 56 / 0.84)",
  },
  status: {
    danger: "#fca5a5",
    success: "#34d399",
  },
  shadow: {
    popover: "0 16px 40px rgb(0 0 0 / 0.52)",
    floating: "0 8px 24px rgb(0 0 0 / 0.45)",
    backdrop: "rgb(0 0 0 / 0.58)",
    panel: "0 14px 36px rgb(0 0 0 / 0.45)",
    attention: "0 10px 28px rgb(0 0 0 / 0.36)",
    cta: "0 4px 14px rgb(37 99 235 / 0.32)",
  },
  surface: {
    gap: "10px",
    radius: "18px",
    blur: "20px",
    ctaBg: "#2563eb",
    aurora:
      "radial-gradient(62% 55% at 12% 8%, rgb(29 78 216 / 0.22), transparent 65%), radial-gradient(54% 52% at 88% 12%, rgb(109 40 217 / 0.18), transparent 64%), radial-gradient(55% 48% at 50% 96%, rgb(14 116 144 / 0.16), transparent 65%)",
  },
} as const satisfies SemanticTheme;

/** Style A: Frosted Acrylic (Optional Light — translucent white glass islands over soft pastel mesh). */
export const acrylicTheme = {
  bg: {
    canvas: "#edf2fb",
    surface: "#ffffff",
    sunken: "rgb(255 255 255 / 0.62)",
    topbar: "rgb(255 255 255 / 0.74)",
    sidebar: "rgb(255 255 255 / 0.72)",
    pane: "rgb(255 255 255 / 0.72)",
    composer: "rgb(255 255 255 / 0.86)",
    active: "rgb(227 238 255 / 0.88)",
    userBubble: "rgb(223 235 253 / 0.9)",
    insertBubble: "rgb(224 244 255 / 0.9)",
    tool: "rgb(255 255 255 / 0.68)",
    stopBg: "rgb(254 242 242 / 0.92)",
  },
  fg: {
    primary: "#0f172a",
    muted: "#5b687a",
    onAccent: "#ffffff",
    onCta: "#ffffff",
    onAttention: "#ffffff",
  },
  border: {
    subtle: "rgb(15 23 42 / 0.08)",
    strong: "#5b687a",
    panel: "rgb(255 255 255 / 0.88)",
    attention: "rgb(244 165 130 / 0.44)",
  },
  accent: {
    working: "#2563eb",
    workingSoft: "#dceaff",
    attention: "#e8764b",
    attentionFg: "#b04a26",
    attentionSoft: "rgb(255 241 235 / 0.86)",
  },
  status: {
    danger: "#dc2626",
    success: "#16a34a",
  },
  shadow: {
    popover: "0 12px 32px rgb(28 48 88 / 0.14)",
    floating: "0 8px 22px rgb(28 48 88 / 0.12)",
    backdrop: "rgb(15 23 42 / 0.28)",
    panel: "0 10px 28px rgb(28 48 88 / 0.08)",
    attention: "0 8px 22px rgb(180 83 45 / 0.1)",
    cta: "0 4px 12px rgb(37 99 235 / 0.24)",
  },
  surface: {
    gap: "10px",
    radius: "18px",
    blur: "20px",
    ctaBg: "#2563eb",
    aurora:
      "radial-gradient(58% 52% at 10% 8%, rgb(141 186 255 / 0.38), transparent 65%), radial-gradient(54% 50% at 88% 12%, rgb(200 184 255 / 0.32), transparent 64%), radial-gradient(56% 52% at 52% 94%, rgb(255 202 182 / 0.32), transparent 65%)",
  },
} as const satisfies SemanticTheme;

/** Style B: Candy Tactile (Optional Light — rounded plump borderless cards with gradient coral CTAs). */
export const candyTheme = {
  bg: {
    canvas: "#f8f7fc",
    surface: "#ffffff",
    sunken: "#f4f2fc",
    topbar: "rgb(255 255 255 / 0.96)",
    sidebar: "rgb(255 255 255 / 0.96)",
    pane: "rgb(255 255 255 / 0.96)",
    composer: "#ffffff",
    active: "#efeaff",
    userBubble: "#ecebff",
    insertBubble: "#e3faf0",
    tool: "#f2f1fa",
    stopBg: "#fff0f3",
  },
  fg: {
    primary: "#231f4e",
    muted: "#6f6b8e",
    onAccent: "#ffffff",
    onCta: "#231f4e",
    onAttention: "#ffffff",
  },
  border: {
    subtle: "rgb(88 76 158 / 0.1)",
    strong: "#6f6b8e",
    panel: "transparent",
    attention: "transparent",
  },
  accent: {
    working: "#e13662",
    workingSoft: "#ffe6ee",
    attention: "#8b5cf6",
    attentionFg: "#6d28d9",
    attentionSoft: "#f3eeff",
  },
  status: {
    danger: "#e11d48",
    success: "#10b981",
  },
  shadow: {
    popover: "0 12px 32px rgb(88 76 158 / 0.14)",
    floating: "0 8px 22px rgb(88 76 158 / 0.12)",
    backdrop: "rgb(35 31 78 / 0.28)",
    panel: "0 8px 26px rgb(88 76 158 / 0.07)",
    attention: "0 8px 22px rgb(124 58 237 / 0.12)",
    cta: "inset 0 1.5px 2px rgb(255 255 255 / 0.55), 0 4px 14px rgb(255 91 127 / 0.28)",
  },
  surface: {
    gap: "10px",
    radius: "22px",
    blur: "0px",
    ctaBg: "linear-gradient(135deg, #ff5b7f, #ff865b)",
    aurora:
      "radial-gradient(56% 50% at 10% 8%, rgb(255 212 224 / 0.34), transparent 65%), radial-gradient(54% 50% at 88% 12%, rgb(214 209 255 / 0.34), transparent 64%), radial-gradient(52% 48% at 52% 95%, rgb(255 230 191 / 0.28), transparent 65%)",
  },
} as const satisfies SemanticTheme;
