import { createUniqueId, type JSX, Show, splitProps } from "solid-js";
import styles from "./Field.module.css";

export interface TextInputProps extends JSX.InputHTMLAttributes<HTMLInputElement> {
  invalid?: boolean;
}

export function TextInput(props: TextInputProps) {
  const [local, rest] = splitProps(props, ["invalid", "class", "type", "autocomplete", "spellcheck"]);
  const classes = () =>
    [styles.input, local.invalid ? styles.invalid : undefined, local.class].filter(Boolean).join(" ");
  return (
    <input
      {...rest}
      type={local.type ?? "text"}
      autocomplete={local.autocomplete ?? "off"}
      spellcheck={local.spellcheck ?? false}
      aria-invalid={local.invalid ? "true" : rest["aria-invalid"]}
      class={classes()}
    />
  );
}

export interface SelectProps extends JSX.SelectHTMLAttributes<HTMLSelectElement> {
  invalid?: boolean;
}

export function Select(props: SelectProps) {
  const [local, rest] = splitProps(props, ["invalid", "class", "children"]);
  const classes = () =>
    [styles.select, local.invalid ? styles.invalid : undefined, local.class].filter(Boolean).join(" ");
  return (
    <select {...rest} aria-invalid={local.invalid ? "true" : rest["aria-invalid"]} class={classes()}>
      {local.children}
    </select>
  );
}

export interface CheckboxProps {
  id?: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  class?: string;
  children?: JSX.Element;
}

export function Checkbox(props: CheckboxProps) {
  const classes = () => [styles.check, props.class].filter(Boolean).join(" ");
  return (
    <label class={classes()}>
      <input
        id={props.id}
        type="checkbox"
        checked={props.checked}
        disabled={props.disabled}
        onChange={(e) => props.onChange(e.currentTarget.checked)}
      />
      {props.children}
    </label>
  );
}

export interface SwitchProps {
  id?: string;
  label: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  class?: string;
}

export function Switch(props: SwitchProps) {
  const fallbackId = createUniqueId();
  const id = () => props.id ?? fallbackId;
  const classes = () => [styles.switchRow, props.class].filter(Boolean).join(" ");
  return (
    <div class={classes()}>
      <label for={id()}>{props.label}</label>
      <button
        id={id()}
        type="button"
        role="switch"
        aria-checked={props.checked}
        disabled={props.disabled}
        class={styles.switch}
        onClick={() => props.onChange(!props.checked)}
      >
        <span class={styles.thumb} />
      </button>
    </div>
  );
}

export interface FieldProps {
  id: string;
  label: string;
  hint?: string;
  error?: string;
  hidden?: boolean;
  trailing?: JSX.Element;
  class?: string;
  children?: JSX.Element;
  type?: "text" | "password" | "url" | "search";
  value?: string;
  onInput?: (value: string) => void;
  placeholder?: string;
  required?: boolean;
  pattern?: string;
  list?: string;
  autocomplete?: string;
  inputRef?: (el: HTMLInputElement) => void;
}

export function Field(props: FieldProps) {
  const hintId = () => (props.hint ? `${props.id}-hint` : undefined);
  const errorId = () => (props.error ? `${props.id}-error` : undefined);
  const describedBy = () => [hintId(), errorId()].filter(Boolean).join(" ") || undefined;
  const classes = () => [styles.stack, props.class].filter(Boolean).join(" ");

  const control = () =>
    props.children ?? (
      <TextInput
        id={props.id}
        ref={props.inputRef}
        type={props.type ?? "text"}
        value={props.value ?? ""}
        placeholder={props.placeholder}
        required={props.required}
        pattern={props.pattern}
        list={props.list}
        autocomplete={props.autocomplete}
        invalid={Boolean(props.error)}
        aria-describedby={describedBy()}
        onInput={(e) => props.onInput?.(e.currentTarget.value)}
      />
    );

  return (
    <div class={classes()} hidden={props.hidden}>
      <label class={styles.label} for={props.id}>
        {props.label}
      </label>
      <Show when={props.trailing} fallback={control()}>
        <div class={styles.controlRow}>
          {control()}
          {props.trailing}
        </div>
      </Show>
      <Show when={props.hint}>
        <p id={hintId()} class={styles.hint}>
          {props.hint}
        </p>
      </Show>
      <Show when={props.error}>
        <p id={errorId()} class={styles.error} role="alert">
          {props.error}
        </p>
      </Show>
    </div>
  );
}
