import { createEffect, createMemo, createSignal, For, on, Show } from "solid-js";
import { Button, Field, Select, TextInput } from "../ui/index.ts";

const CUSTOM_SENTINEL = "__albiagent_custom_model__";

export interface ModelSelectProps {
  id: string;
  label?: string;
  value: string;
  onChange: (value: string) => void;
  /** Selectable model IDs (live fetched models when available, else built-in/preset defaults). */
  models: readonly string[];
  placeholder?: string;
  manualPlaceholder?: string;
  hint?: string;
  error?: string;
  required?: boolean;
  onFetch?: () => void;
  fetching?: boolean;
  fetchDisabled?: boolean;
  fetchTitle?: string;
  fetchLabel?: string;
}

/**
 * Default-model picker backed by a `<Select>` of the fetched/available model list, with a "Fetch models"
 * trigger right beside it and an optional manual-ID fallback for endpoints that do not expose `/models`.
 */
export function ModelSelect(props: ModelSelectProps) {
  const [manual, setManual] = createSignal(false);

  // When a live fetch populates models for a previously empty list (e.g. Custom API), switch straight to <Select>.
  // Not deferred: a deferred `on` does not remember the length it started with, so the first change of a list that
  // was never empty would look like this too and take the box away from someone typing an ID.
  createEffect(
    on(
      () => props.models.length,
      (len, prev) => {
        if (prev === 0 && len > 0) setManual(false);
      },
    ),
  );

  const hasList = () => props.models.length > 0;
  const useManualInput = () => manual() || !hasList();

  const options = createMemo(() => {
    const val = props.value.trim();
    if (val && !props.models.includes(val)) return [val, ...props.models];
    return props.models;
  });

  function handleSelectChange(next: string) {
    if (next === CUSTOM_SENTINEL) {
      setManual(true);
      return;
    }
    props.onChange(next);
  }

  const trailing = () => {
    const showBackToList = manual() && hasList();
    if (!showBackToList && !props.onFetch) return undefined;
    return (
      <>
        <Show when={showBackToList}>
          <Button type="button" size="sm" class="btn-fixed" onClick={() => setManual(false)}>
            List
          </Button>
        </Show>
        <Show when={props.onFetch}>
          <Button
            type="button"
            size="sm"
            class="btn-fixed"
            aria-label="Fetch models"
            disabled={props.fetchDisabled || props.fetching}
            title={props.fetchTitle}
            onClick={() => props.onFetch?.()}
          >
            {props.fetching ? "Fetching…" : (props.fetchLabel ?? "Fetch")}
          </Button>
        </Show>
      </>
    );
  };

  return (
    <Field
      id={props.id}
      label={props.label ?? "Default model"}
      hint={props.hint}
      error={props.error}
      trailing={trailing()}
    >
      <Show
        when={!useManualInput()}
        fallback={
          <TextInput
            id={props.id}
            value={props.value}
            placeholder={props.manualPlaceholder ?? "Enter model ID…"}
            required={props.required}
            invalid={Boolean(props.error)}
            onInput={(e) => props.onChange(e.currentTarget.value)}
          />
        }
      >
        <Select
          id={props.id}
          value={props.value}
          required={props.required}
          onChange={(e) => handleSelectChange(e.currentTarget.value)}
        >
          <option value="" selected={props.value === ""}>
            {props.placeholder ?? "Select model…"}
          </option>
          <For each={options()}>
            {(m) => (
              <option value={m} selected={m === props.value}>
                {m}
              </option>
            )}
          </For>
          <option value={CUSTOM_SENTINEL}>Custom model ID…</option>
        </Select>
      </Show>
    </Field>
  );
}
