import { type JSX, splitProps } from "solid-js";
import styles from "./Badge.module.css";

export type BadgeTone = "neutral" | "working" | "attention" | "danger" | "success";
export type BadgeVariant = "pill" | "solid" | "outline" | "count";

export interface BadgeProps extends JSX.HTMLAttributes<HTMLSpanElement> {
  tone?: BadgeTone;
  variant?: BadgeVariant;
  uppercase?: boolean;
}

const TONE_CLASS: Record<BadgeTone, string | undefined> = {
  neutral: styles["tone-neutral"],
  working: styles["tone-working"],
  attention: styles["tone-attention"],
  danger: styles["tone-danger"],
  success: styles["tone-success"],
};

const VARIANT_CLASS: Record<BadgeVariant, string | undefined> = {
  pill: styles.pill,
  solid: styles.solid,
  outline: styles.outline,
  count: styles.count,
};

export function Badge(props: BadgeProps) {
  const [local, rest] = splitProps(props, ["tone", "variant", "uppercase", "class", "children"]);
  const classes = () => {
    const tone = local.tone ?? "neutral";
    const variant = local.variant ?? "pill";
    return [
      styles.badge,
      VARIANT_CLASS[variant],
      TONE_CLASS[tone],
      local.uppercase ? styles.uppercase : undefined,
      local.class,
    ]
      .filter(Boolean)
      .join(" ");
  };
  return (
    <span {...rest} class={classes()}>
      {local.children}
    </span>
  );
}

export interface DotProps extends JSX.HTMLAttributes<HTMLSpanElement> {
  tone?: Exclude<BadgeTone, "neutral">;
  pulse?: boolean;
}

export function Dot(props: DotProps) {
  const [local, rest] = splitProps(props, ["tone", "pulse", "class"]);
  const classes = () => {
    const tone = local.tone ?? "working";
    return [styles.dot, TONE_CLASS[tone], local.pulse ? styles.pulse : undefined, local.class]
      .filter(Boolean)
      .join(" ");
  };
  return <span aria-hidden="true" {...rest} class={classes()} />;
}

export function Kbd(props: JSX.HTMLAttributes<HTMLElement>) {
  const [local, rest] = splitProps(props, ["class", "children"]);
  const classes = () => [styles.kbd, local.class].filter(Boolean).join(" ");
  return (
    <kbd {...rest} class={classes()}>
      {local.children}
    </kbd>
  );
}
