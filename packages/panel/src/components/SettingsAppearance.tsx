import { For, type JSX, Show } from "solid-js";
import { setThemePreference, type ThemePreference, themePreference } from "../state/ui.ts";
import { acrylicTheme, Badge, candyTheme, darkTheme, lightTheme, type SemanticTheme } from "../ui/index.ts";

type StyleId = Exclude<ThemePreference, "system">;

interface StyleCardSpec {
  id: StyleId;
  title: string;
  tag: string;
  desc: string;
  theme: SemanticTheme;
}

const STYLE_CARDS: readonly StyleCardSpec[] = [
  {
    id: "zen",
    title: "Tonal Zen (Style D)",
    tag: "Default Light",
    desc: "Borderless tonal surfaces with calm emerald & warm sand accents.",
    theme: lightTheme,
  },
  {
    id: "smoked",
    title: "Smoked Acrylic (Style C)",
    tag: "Default Dark",
    desc: "Translucent smoked slabs over midnight aurora & frosted iris.",
    theme: darkTheme,
  },
  {
    id: "acrylic",
    title: "Frosted Acrylic (Style A)",
    tag: "Light Option",
    desc: "Airy white glass islands floating over pastel aurora & soft peach.",
    theme: acrylicTheme,
  },
  {
    id: "candy",
    title: "Candy Tactile (Style B)",
    tag: "Light Option",
    desc: "Rounded plump borderless cards with gradient coral & lavender.",
    theme: candyTheme,
  },
];

function previewVars(t: SemanticTheme): JSX.CSSProperties {
  const flat = t.surface.gap === "0px";
  return {
    color: t.fg.primary,
    "background-color": t.bg.canvas,
    "background-image": t.surface.aurora === "none" ? undefined : t.surface.aurora,
    "border-color": flat ? t.border.subtle : "transparent",
    "--preview-gap": flat ? "0px" : "4px",
    "--preview-pad": flat ? "0px" : "5px",
    "--preview-side-bg": t.bg.sidebar,
    "--preview-side-border": t.border.panel === "transparent" ? "transparent" : t.border.panel,
    "--preview-side-radius": flat ? "0px" : "7px",
    "--preview-side-shadow": t.shadow.panel,
    "--preview-bubble": t.bg.userBubble,
    "--preview-attention": t.accent.attentionSoft,
    "--preview-cta": t.surface.ctaBg,
  };
}

export function SettingsAppearance() {
  const pref = themePreference;
  return (
    <div class="stack settings-stack">
      <div>
        <div class="field-label">Visual style</div>
        <p class="muted settings-intro">
          Follow your OS light/dark setting by default, or lock a visual style directly.
        </p>
      </div>

      <button
        type="button"
        class="theme-system-card"
        aria-pressed={pref() === "system"}
        onClick={() => setThemePreference("system")}
      >
        <div>
          <div class="theme-card-title">System (Follow OS)</div>
          <div class="theme-card-desc">Light: Tonal Zen (D) · Dark: Smoked Acrylic (C)</div>
        </div>
        <Show when={pref() === "system"}>
          <Badge variant="pill" tone="working">
            Active
          </Badge>
        </Show>
      </button>

      <div class="theme-grid">
        <For each={STYLE_CARDS}>
          {(card) => (
            <button
              type="button"
              class="theme-card"
              aria-pressed={pref() === card.id}
              onClick={() => setThemePreference(card.id)}
            >
              <div class="theme-preview" style={previewVars(card.theme)} aria-hidden="true">
                <div class="theme-preview-side">
                  <div class="theme-preview-bar" />
                  <div class="theme-preview-bar theme-preview-bar-short" />
                </div>
                <div class="theme-preview-main">
                  <div class="theme-preview-pill" />
                  <div class="theme-preview-chips">
                    <span class="theme-preview-chip-attention" />
                    <span class="theme-preview-chip-cta" />
                  </div>
                </div>
              </div>
              <div class="theme-card-head">
                <span class="theme-card-title">{card.title}</span>
                <Badge tone={pref() === card.id ? "working" : "neutral"}>{card.tag}</Badge>
              </div>
              <span class="theme-card-desc">{card.desc}</span>
            </button>
          )}
        </For>
      </div>
    </div>
  );
}
