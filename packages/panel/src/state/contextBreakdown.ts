// What the next request to the model is made of (`GET /context`), for the context bar. It is asked for only
// while a view that shows it is mounted (`watchContextBreakdown`), and at most once per `THROTTLE_MS`: during a
// turn the events that change it come in bursts.
import { createSignal } from "solid-js";
import { api, forSession } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import type { ContextBreakdown, ServerEvent } from "../protocol.ts";
import type { Remote } from "./workspace.ts";

const THROTTLE_MS = 400;

export const [contextBreakdown, setContextBreakdown] = createSignal<Remote<ContextBreakdown>>({ state: "idle" });

let watchers = 0;
let stale = true;
let timer: ReturnType<typeof setTimeout> | undefined;
/** Newer requests win: an answer that arrives after a later request was made, or after a reset, is dropped. */
let generation = 0;

function schedule(): void {
  if (!stale || watchers === 0 || timer !== undefined) return;
  timer = setTimeout(() => {
    timer = undefined;
    void load();
  }, THROTTLE_MS);
}

async function load(): Promise<void> {
  if (!stale || watchers === 0) return;
  stale = false;
  const id = ++generation;
  const before = contextBreakdown();
  const data = before.state === "idle" ? undefined : before.data;
  setContextBreakdown(data ? { state: "loading", data } : { state: "loading" });
  try {
    const next = await api<ContextBreakdown>(forSession("/context"));
    if (id === generation) setContextBreakdown({ state: "ready", data: next });
  } catch (err) {
    if (id !== generation) return;
    stale = true; // the next view or event asks again; scheduling it here would retry for as long as it fails
    setContextBreakdown(
      data ? { state: "error", error: errorMessage(err), data } : { state: "error", error: errorMessage(err) },
    );
  }
}

/** Keeps the breakdown fresh while the caller is mounted; returns what stops that. Call it from `onMount`. */
export function watchContextBreakdown(): () => void {
  watchers++;
  schedule();
  let stopped = false;
  return () => {
    if (stopped) return;
    stopped = true;
    watchers--;
  };
}

/** Marks the breakdown out of date after an event that changes what the next request carries. */
export function noteContextEvent(ev: ServerEvent): void {
  switch (ev.type) {
    case "snapshot":
    case "history_reset":
    case "request_start":
    case "assistant_end":
    case "workspace_changed":
    case "provider_changed":
    case "secrets_changed": // also sent when a provider's configuration is saved, which holds the models' windows
      break;
    case "status":
      if (ev.state !== "idle") return;
      break;
    default:
      return;
  }
  stale = true;
  schedule();
}

/** Another session is about to be shown: forget this one's. */
export function resetContextBreakdown(): void {
  generation++;
  stale = true;
  if (timer !== undefined) {
    clearTimeout(timer);
    timer = undefined;
  }
  setContextBreakdown({ state: "idle" });
  schedule();
}
