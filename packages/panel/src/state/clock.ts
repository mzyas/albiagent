import { createEffect, createSignal, on, onCleanup, untrack } from "solid-js";

/**
 * `Date.now()` as a signal, refreshed every `ms` while `active()` holds and left alone otherwise, so an idle page
 * runs no timer. For elapsed-time labels. The kernel stamps request starts with its own clock; it runs on this
 * machine (the server listens on loopback, the desktop app runs it in-process), so the two clocks agree.
 */
export function createNow(active: () => boolean, ms = 250): () => number {
  const [now, setNow] = createSignal(Date.now());
  createEffect(() => {
    if (!active()) return;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), ms);
    onCleanup(() => clearInterval(timer));
  });
  return now;
}

/**
 * `source` as it stands when the next frame is painted. Discrete events are reduced one at a time, so a fast tool
 * passes through "running tools" and back inside one frame: no paint shows it, but a keyed view would rebuild and
 * restart its entrance animation for a state nobody saw. This follows only what a paint would show.
 */
export function createPerFrame<T>(source: () => T, equals: (a: T, b: T) => boolean): () => T {
  const [value, setValue] = createSignal(untrack(source), { equals });
  let frame: number | undefined;
  createEffect(
    on(
      source,
      () => {
        if (frame !== undefined) return;
        frame = requestAnimationFrame(() => {
          frame = undefined;
          setValue(() => untrack(source));
        });
      },
      { defer: true },
    ),
  );
  onCleanup(() => {
    if (frame !== undefined) cancelAnimationFrame(frame);
  });
  return value;
}
