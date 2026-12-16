import { For } from "solid-js";
import { thinkingEffortOptions } from "../lib/vault.ts";
import { Field, Select } from "../ui/index.ts";
import type { WireApi } from "../wire.ts";

export interface ThinkingEffortSelectProps {
  id: string;
  api: WireApi;
  /** Empty while nothing is chosen. */
  value: string;
  onChange: (value: string) => void;
  /** The stored value: it can be picked even where the API's own choices lack it. */
  saved?: string;
  hidden?: boolean;
}

/** Thinking-effort picker of the provider forms, next to their `ModelSelect`. */
export function ThinkingEffortSelect(props: ThinkingEffortSelectProps) {
  return (
    <Field id={props.id} label="Thinking effort" hidden={props.hidden}>
      <Select id={props.id} value={props.value} onChange={(e) => props.onChange(e.currentTarget.value)}>
        <option value="" selected={props.value === ""}>
          Select effort…
        </option>
        <For each={thinkingEffortOptions(props.api, props.saved)}>
          {(opt) => (
            <option value={opt.value} selected={opt.value === props.value}>
              {opt.label}
            </option>
          )}
        </For>
      </Select>
    </Field>
  );
}
