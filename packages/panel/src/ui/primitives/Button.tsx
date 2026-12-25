import { type JSX, Show, splitProps } from "solid-js";
import { Kbd } from "./Badge.tsx";
import styles from "./Button.module.css";

export type ButtonVariant = "default" | "primary" | "surface" | "ghost" | "danger" | "stop" | "link";
export type ButtonSize = "sm" | "md";

export interface ButtonProps extends JSX.ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  iconOnly?: boolean;
  shortcut?: string;
}

const VARIANT_CLASS: Record<ButtonVariant, string | undefined> = {
  default: undefined,
  primary: styles.primary,
  surface: styles.surface,
  ghost: styles.ghost,
  danger: styles.danger,
  stop: styles.stop,
  link: styles.link,
};

export function Button(props: ButtonProps) {
  const [local, rest] = splitProps(props, ["variant", "size", "iconOnly", "shortcut", "class", "type", "children"]);
  const classes = () => {
    const variant = local.variant ?? "default";
    return [
      styles.btn,
      VARIANT_CLASS[variant],
      local.size === "sm" ? styles.sm : undefined,
      local.iconOnly ? styles.iconOnly : undefined,
      local.class,
    ]
      .filter(Boolean)
      .join(" ");
  };

  return (
    <button {...rest} type={local.type ?? "button"} class={classes()}>
      {local.children}
      <Show when={local.shortcut}>{(s) => <Kbd>{s()}</Kbd>}</Show>
    </button>
  );
}
