import { createSignal } from "solid-js";
import { api, forSession } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import type { CheckpointsResponse, RollbackBody, RollbackMode, RollbackPreview, RollbackResult } from "../protocol.ts";
import { loadSessions } from "./sessions.ts";
import { type Remote, scheduleRefresh } from "./workspace.ts";

const idle = { state: "idle" } as const;

export const [checkpoints, setCheckpoints] = createSignal<Remote<CheckpointsResponse>>(idle);

let timelineRequests = 0;

export async function refreshTimeline(): Promise<void> {
  const id = ++timelineRequests;
  const prev = checkpoints();
  setCheckpoints({ state: "loading", data: prev.state === "idle" ? undefined : prev.data });
  try {
    const data = await api<CheckpointsResponse>(forSession("/checkpoints"));
    if (id !== timelineRequests) return;
    setCheckpoints({ state: "ready", data });
  } catch (err) {
    if (id !== timelineRequests) return;
    setCheckpoints({
      state: "error",
      error: errorMessage(err),
      data: prev.state === "idle" ? undefined : prev.data,
    });
  }
}

export function resetTimeline(): void {
  timelineRequests++;
  setCheckpoints(idle);
  setRollbackTarget(null);
}

export interface RollbackTarget {
  targetId: string | null;
  defaultMode: RollbackMode;
  previewText?: string;
  userTextToRestore?: string;
}

const [rollbackTargetSignal, setRollbackTarget] = createSignal<RollbackTarget | null>(null);
export const rollbackDialogTarget = rollbackTargetSignal;

export function openRollbackDialog(target: RollbackTarget): void {
  setRollbackTarget(target);
}

export function closeRollbackDialog(): void {
  setRollbackTarget(null);
}

export function previewRollback(sessionId: string, body: RollbackBody): Promise<RollbackPreview> {
  return api<RollbackPreview>(`/sessions/${encodeURIComponent(sessionId)}/rollback/preview`, body);
}

export async function applyRollback(sessionId: string, body: RollbackBody): Promise<RollbackResult> {
  const res = await api<RollbackResult>(`/sessions/${encodeURIComponent(sessionId)}/rollback`, body);
  void refreshTimeline();
  scheduleRefresh();
  void loadSessions();
  return res;
}
