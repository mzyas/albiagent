import type { ServerEvent } from "../protocol.ts";

export type FrameScheduler = (cb: () => void) => () => void;

export interface EventBatcher {
  push(ev: ServerEvent): void;
  flush(): void;
  dispose(): void;
}

const defaultSchedule: FrameScheduler = (cb) => {
  const id = requestAnimationFrame(cb);
  return () => cancelAnimationFrame(id);
};

export function createEventBatcher(
  onFlush: (events: ServerEvent[]) => void,
  schedule: FrameScheduler = defaultSchedule,
): EventBatcher {
  let buffer: ServerEvent[] = [];
  let cancelScheduled: (() => void) | undefined;
  let disposed = false;

  function clearSchedule() {
    if (cancelScheduled) {
      cancelScheduled();
      cancelScheduled = undefined;
    }
  }

  function flush() {
    clearSchedule();
    if (disposed || buffer.length === 0) return;
    const batch = buffer;
    buffer = [];
    onFlush(batch);
  }

  function push(ev: ServerEvent) {
    if (disposed) return;

    if (ev.type === "snapshot") {
      clearSchedule();
      buffer = [];
      onFlush([ev]);
      return;
    }

    if (ev.type === "text_delta" || ev.type === "reasoning_delta") {
      const last = buffer[buffer.length - 1];
      if (last && last.type === ev.type) {
        last.text += ev.text;
      } else {
        buffer.push({ ...ev });
      }
      if (!cancelScheduled) {
        cancelScheduled = schedule(flush);
      }
      return;
    }

    if (ev.type === "tool_update") {
      const last = buffer[buffer.length - 1];
      if (last && last.type === "tool_update" && last.id === ev.id) {
        if (ev.text !== undefined) last.text = (last.text ?? "") + ev.text;
        if (ev.status !== undefined) last.status = ev.status;
        if (ev.progress !== undefined) last.progress = ev.progress;
      } else {
        buffer.push({ ...ev });
      }
      if (!cancelScheduled) {
        cancelScheduled = schedule(flush);
      }
      return;
    }

    if (ev.type === "task_update") {
      const last = buffer[buffer.length - 1];
      if (last && last.type === "task_update" && last.id === ev.id) {
        if (ev.progress !== undefined) last.progress = ev.progress;
        if (ev.text !== undefined) last.text = (last.text ?? "") + ev.text;
      } else {
        buffer.push({ ...ev });
      }
      if (!cancelScheduled) {
        cancelScheduled = schedule(flush);
      }
      return;
    }

    buffer.push(ev);
    flush();
  }

  function dispose() {
    disposed = true;
    clearSchedule();
    buffer = [];
  }

  return { push, flush, dispose };
}
