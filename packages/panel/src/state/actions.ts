import { commandSender, postCommand } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import { insertNow } from "../lib/send.ts";
import { activeId, forkSession } from "./sessions.ts";
import { pushLocalError, setChat } from "./store.ts";

async function run(cmd: Parameters<typeof postCommand>[0]): Promise<boolean> {
  const error = await postCommand(cmd);
  if (error) pushLocalError(error);
  return error === null;
}

export async function sendMessage(text: string): Promise<void> {
  // The server's `status` event confirms it; setting it now keeps a second message from racing the first.
  setChat("status", "running");
  if (!(await run({ type: "send", text }))) setChat("status", "idle");
}

/** Runs the last turn again. The server's `status` events say when it starts and ends. */
export async function retryTurn(): Promise<void> {
  setChat("status", "running");
  setChat("canRetry", false);
  if (!(await run({ type: "retry" }))) setChat("status", "idle");
}

export function answerApproval(id: string, allow: boolean, remember?: "once" | "session"): void {
  void run({ type: "approve", id, allow, ...(remember ? { remember } : {}) });
}

export function abortTurn(): void {
  void run({ type: "abort" });
}

export function switchModel(provider: string, model: string): void {
  void run({ type: "switch", provider, ...(model ? { model } : {}) });
}

export function insertMessage(text: string): void {
  void run({ type: "insert", text });
}

export function followUpMessage(text: string): void {
  void run({ type: "follow_up", text });
}

export async function forkSessionById(sourceId: string, targetNodeId?: string): Promise<void> {
  if (!sourceId) return;
  const err = await forkSession(sourceId, targetNodeId ? { targetNodeId } : {});
  if (err) pushLocalError(err);
}

export async function forkActiveSession(targetNodeId?: string): Promise<void> {
  const sid = activeId();
  if (!sid) return;
  await forkSessionById(sid, targetNodeId);
}

export function branchSession(targetId: string | null): void {
  void run({ type: "branch", targetId });
}

export function cancelQueuedMessage(id: string): void {
  void run({ type: "cancel_queued", id });
}

/** Moves a queued follow-up to the next step (see `insertNow`); `restore` gets the text back if that fails. */
export function insertQueuedNow(item: { id: string; text: string }, restore: (text: string) => void): void {
  // Both commands go to the session showing now, even if another one is showing by the time of the second.
  const send = commandSender();
  const failed = (err: unknown) => {
    pushLocalError(errorMessage(err));
    return false;
  };
  void insertNow(item, {
    cancel: (id) => send<{ removed?: boolean }>({ type: "cancel_queued", id }).then((r) => r.removed === true, failed),
    insert: (text) => send({ type: "insert", text }).then(() => true, failed),
    restore,
  });
}

export function cancelTask(id: string): void {
  void run({ type: "cancel_task", id });
}

export function compactSession(instructions?: string): void {
  void run({ type: "compact", ...(instructions ? { instructions } : {}) });
}

export function clearSession(): void {
  void run({ type: "clear" });
}
