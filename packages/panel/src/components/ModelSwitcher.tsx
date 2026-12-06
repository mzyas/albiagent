import { createEffect, createSignal, For, on } from "solid-js";
import { modelListNote, modelSuggestions, providerLabel } from "../lib/vault.ts";
import { switchModel } from "../state/actions.ts";
import { liveModels, loadLiveModels } from "../state/models.ts";
import { vault } from "../state/secrets.ts";
import { chat } from "../state/store.ts";
import { setSwitcherOpen, switcherOpen } from "../state/ui.ts";
import { Button, Field, Popover, Select, TextInput } from "../ui/index.ts";

/** The provider · model chip in the top bar, with a small popover to switch between turns. */
export function ModelSwitcher() {
  const open = switcherOpen;
  const setOpen = setSwitcherOpen;
  const [picked, setPicked] = createSignal("");
  const [model, setModel] = createSignal("");

  const options = () => {
    const s = vault();
    return s?.providerOrder?.length ? s.providerOrder : chat.providers;
  };
  const selected = () => (options().includes(picked()) ? picked() : chat.provider);
  const suggestions = () => modelSuggestions(vault()?.providers[selected()], liveModels(selected())?.models);
  const note = () => modelListNote(vault()?.providers[selected()], liveModels(selected()));

  // Opening the popover, or picking another provider in it, asks that provider what it offers now.
  createEffect(() => {
    if (open() && vault()?.providers[selected()]?.configured) void loadLiveModels(selected());
  });

  // A switch (ours or another client's) resets the form to what is now active.
  createEffect(
    on(
      () => chat.provider,
      (p) => {
        setPicked(p);
        setModel("");
      },
    ),
  );

  return (
    <div class="switcher">
      <Popover
        open={open()}
        onOpenChange={setOpen}
        align="end"
        side="bottom"
        label="Switch model"
        trigger={(triggerProps) => (
          <Button {...triggerProps} class="chip" disabled={!chat.ready}>
            <span class="chip-provider">{chat.provider || "…"}</span>
            <span class="chip-model">{chat.model}</span>
          </Button>
        )}
      >
        <form
          class="stack"
          aria-label="Switch model"
          onSubmit={(e) => {
            e.preventDefault();
            switchModel(selected(), model().trim());
            setOpen(false);
          }}
        >
          <Field id="sw-provider" label="Provider">
            <Select id="sw-provider" value={selected()} onChange={(e) => setPicked(e.currentTarget.value)}>
              <For each={options()}>
                {(id) => (
                  <option value={id} selected={id === selected()}>
                    {providerLabel(id, vault()?.providers[id])}
                  </option>
                )}
              </For>
            </Select>
          </Field>
          <Field
            id="sw-model"
            label="Model"
            hint={note().warn ? undefined : note().text}
            error={note().warn ? note().text : undefined}
          >
            <TextInput
              id="sw-model"
              list="sw-models"
              placeholder="provider default"
              value={model()}
              onInput={(e) => setModel(e.currentTarget.value)}
            />
          </Field>
          <datalist id="sw-models">
            <For each={suggestions()}>{(m) => <option value={m} />}</For>
          </datalist>
          <Button type="submit" variant="primary" disabled={chat.status === "running"}>
            {chat.status === "running" ? "Wait for the turn to end" : "Switch"}
          </Button>
        </form>
      </Popover>
    </div>
  );
}
