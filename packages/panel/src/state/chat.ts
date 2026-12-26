// Pure chat state: the page is a function of the server's events. `applyEvent` mutates the state it
// is given, so the UI runs it inside a store's `produce` and the tests run it on a plain object.
import type {
  ApprovalRequest,
  BackgroundTaskState,
  InstructionInfo,
  QueuedInput,
  Risk,
  ServerEvent,
  SkillInfo,
  WorkspaceMode,
  WorkspaceRoot,
} from "../protocol.ts";

export interface ToolCall {
  id: string;
  name: string;
  input: unknown;
  risk: Risk | "unknown";
  live?: { text: string; status?: string; progress?: number };
  result?: { content: string; isError: boolean };
}

export type Item =
  | { kind: "user"; text: string; nodeId?: string; insertKind?: string; source?: string }
  | { kind: "assistant"; reasoning: string; text: string; live: boolean; nodeId?: string }
  /** Consecutive read-only calls share one block (`merge`); every other call is a block of its own. */
  | { kind: "tools"; merge: boolean; calls: ToolCall[] }
  | { kind: "notice"; text: string }
  | { kind: "error"; text: string };

export interface ChatState {
  connected: boolean;
  /** True once the first snapshot has arrived. */
  ready: boolean;
  status: "idle" | "running";
  provider: string;
  model: string;
  providers: string[];
  /** The first of `roots`, or empty without a workspace. */
  cwd: string;
  /** The folders the agent works in. */
  roots: WorkspaceRoot[];
  workspaceMode: WorkspaceMode;
  /** Instruction files (AGENTS.md) the kernel put in the system prompt. */
  instructions: InstructionInfo[];
  /** Domain skills loaded into this session (L0 metadata only). */
  skills: SkillInfo[];
  /** The last turn did not finish, so it can be run again (see Session.canRetry). */
  canRetry: boolean;
  items: Item[];
  pending: ApprovalRequest[];
  queues: { steer: QueuedInput[]; insert: QueuedInput[]; followUp: QueuedInput[] };
  tasks: BackgroundTaskState[];
  /** Token totals over the events this view has seen (the server keeps a bounded log). */
  usage: { input: number; output: number; cacheRead: number };
  /** Tokens the model was sent in its latest request: how full the context is. 0 before the first reply. */
  context: number;
}

const MAX_LIVE_TOOL_CHARS = 30_000;

export function createChatState(): ChatState {
  return {
    connected: false,
    ready: false,
    status: "idle",
    provider: "",
    model: "",
    providers: [],
    cwd: "",
    roots: [],
    workspaceMode: "none",
    instructions: [],
    skills: [],
    canRetry: false,
    items: [],
    pending: [],
    queues: { steer: [], insert: [], followUp: [] },
    tasks: [],
    usage: { input: 0, output: 0, cacheRead: 0 },
    context: 0,
  };
}

type AssistantItem = Extract<Item, { kind: "assistant" }>;

function lastItem(s: ChatState): Item | undefined {
  return s.items[s.items.length - 1];
}

/** The assistant message that is still streaming, started if there is none. */
function liveAssistant(s: ChatState): AssistantItem {
  const last = lastItem(s);
  if (last?.kind === "assistant" && last.live) return last;
  s.items.push({ kind: "assistant", reasoning: "", text: "", live: true });
  return lastItem(s) as AssistantItem;
}

/** A turn that ends without `assistant_end` (abort, error) leaves a live message behind: settle it. */
function closeLive(s: ChatState): void {
  const last = lastItem(s);
  if (last?.kind !== "assistant" || !last.live) return;
  if (!last.text && !last.reasoning) s.items.pop();
  else last.live = false;
}

function findCall(s: ChatState, id: string): ToolCall | undefined {
  for (let i = s.items.length - 1; i >= 0; i--) {
    const it = s.items[i];
    if (it?.kind !== "tools") continue;
    const call = it.calls.find((c) => c.id === id);
    if (call) return call;
  }
  return undefined;
}

function addPending(s: ChatState, req: ApprovalRequest): void {
  if (!s.pending.some((p) => p.id === req.id)) s.pending.push(req);
}

function upsertTask(s: ChatState, task: BackgroundTaskState): void {
  const index = s.tasks.findIndex((t) => t.id === task.id);
  const copy = { ...task };
  if (index >= 0) s.tasks[index] = copy;
  else s.tasks.push(copy);
}

export function applyEvent(s: ChatState, ev: ServerEvent): void {
  switch (ev.type) {
    case "text_delta":
      liveAssistant(s).text += ev.text;
      return;
    case "reasoning_delta":
      liveAssistant(s).reasoning += ev.text;
      return;
    case "tool_update": {
      const call = findCall(s, ev.id);
      if (!call || call.result) return;
      call.live ??= { text: "" };
      if (ev.text !== undefined) {
        const next = call.live.text + ev.text;
        call.live.text = next.length <= MAX_LIVE_TOOL_CHARS ? next : next.slice(-MAX_LIVE_TOOL_CHARS);
      }
      if (ev.status !== undefined) call.live.status = ev.status;
      if (ev.progress !== undefined) call.live.progress = ev.progress;
      return;
    }
    case "queue_changed":
      s.queues = {
        steer: ev.steer.map((q) => ({ ...q })),
        insert: (ev.insert ?? []).map((q) => ({ ...q })),
        followUp: ev.followUp.map((q) => ({ ...q })),
      };
      return;
    case "task_start":
      upsertTask(s, ev.task);
      return;
    case "task_update": {
      const task = s.tasks.find((t) => t.id === ev.id);
      if (task?.status !== "running") return;
      if (ev.progress !== undefined) {
        task.progress = ev.progress;
      } else if (ev.text !== undefined) {
        const next = `${task.progress ?? ""}${ev.text}`;
        task.progress = next.length <= 500 ? next : `…${next.slice(-500)}`;
      }
      return;
    }
    case "task_end":
      upsertTask(s, ev.task);
      return;
    case "history_reset":
      applyEvent(s, { type: "snapshot", ...ev.snapshot });
      // The messages a compaction keeps still carry the usage of the replies that were sent with the whole
      // conversation before it. The size of the next request is not that, so the meter waits for the next reply.
      if (ev.reason === "compacted") s.context = 0;
      return;
    case "snapshot": {
      s.items = [];
      s.pending = [];
      s.queues = { steer: [], insert: [], followUp: [] };
      s.tasks = [];
      s.usage = { input: 0, output: 0, cacheRead: 0 };
      s.context = 0;
      for (const e of ev.log) applyEvent(s, e);
      if (ev.live) {
        const a = liveAssistant(s);
        a.reasoning = ev.live.reasoning;
        a.text = ev.live.text;
      }
      for (const lt of ev.liveTools ?? []) {
        const call = findCall(s, lt.id);
        if (call && !call.result) {
          call.live = {
            text: lt.text,
            ...(lt.status !== undefined ? { status: lt.status } : {}),
            ...(lt.progress !== undefined ? { progress: lt.progress } : {}),
          };
        }
      }
      if (ev.queues) {
        s.queues = {
          steer: ev.queues.steer.map((q) => ({ ...q })),
          insert: (ev.queues.insert ?? []).map((q) => ({ ...q })),
          followUp: ev.queues.followUp.map((q) => ({ ...q })),
        };
      }
      if (ev.tasks) {
        s.tasks = ev.tasks.map((t) => ({ ...t }));
      }
      for (const p of ev.pending) addPending(s, p);
      s.status = ev.status;
      s.provider = ev.provider;
      s.model = ev.model;
      s.providers = ev.providers;
      s.cwd = ev.cwd ?? "";
      s.roots = ev.roots ?? [];
      s.workspaceMode = ev.workspaceMode ?? (s.cwd ? "coding" : "none");
      s.instructions = ev.instructions ?? [];
      s.skills = ev.skills ?? [];
      s.canRetry = ev.canRetry === true;
      s.connected = true;
      s.ready = true;
      return;
    }
    case "assistant_end": {
      const last = lastItem(s);
      if (last?.kind === "assistant" && last.live) {
        if (ev.nodeId) last.nodeId = ev.nodeId;
        closeLive(s);
      } else if (ev.text) {
        s.items.push({
          kind: "assistant",
          reasoning: "",
          text: ev.text,
          live: false,
          ...(ev.nodeId ? { nodeId: ev.nodeId } : {}),
        });
      }
      s.usage.input += ev.usage.inputTokens;
      s.usage.output += ev.usage.outputTokens;
      s.usage.cacheRead += ev.usage.cacheReadTokens ?? 0;
      s.context = ev.usage.inputTokens + (ev.usage.cacheReadTokens ?? 0);
      return;
    }
    case "secrets_changed":
      return;
    // Model requests are tracked in `activity.ts`. `request_end` comes before the step's `assistant_end`, so it
    // must not settle the answer that is streaming: `assistant_end` would then add it a second time.
    case "request_start":
    case "request_first_token":
    case "request_end":
      return;
  }

  // Every other event ends whatever assistant message was streaming.
  closeLive(s);
  switch (ev.type) {
    case "user":
      s.items.push({
        kind: "user",
        text: ev.text,
        ...(ev.nodeId ? { nodeId: ev.nodeId } : {}),
        ...(ev.kind ? { insertKind: ev.kind } : {}),
        ...(ev.source ? { source: ev.source } : {}),
      });
      return;
    case "tool_call": {
      const call: ToolCall = { id: ev.id, name: ev.name, input: ev.input, risk: ev.risk };
      const merge = ev.risk === "read";
      const last = lastItem(s);
      if (merge && last?.kind === "tools" && last.merge) last.calls.push(call);
      else s.items.push({ kind: "tools", merge, calls: [call] });
      return;
    }
    case "tool_result": {
      const call = findCall(s, ev.id);
      if (call) {
        delete call.live;
        call.result = { content: ev.content, isError: ev.isError };
      }
      return;
    }
    case "approval_request":
      addPending(s, ev);
      return;
    case "approval_resolved": {
      const i = s.pending.findIndex((p) => p.id === ev.id);
      if (i >= 0) s.pending.splice(i, 1);
      return;
    }
    case "provider_changed": {
      s.provider = ev.provider;
      s.model = ev.model;
      const label = !ev.provider ? "No model" : ev.model ? `${ev.provider} · ${ev.model}` : ev.provider;
      s.items.push({ kind: "notice", text: `Switched to ${label}` });
      return;
    }
    case "workspace_changed": {
      const prevMode = s.workspaceMode;
      const had = s.roots.length;
      s.cwd = ev.cwd ?? "";
      s.roots = ev.roots ?? [];
      s.workspaceMode = ev.workspaceMode;
      s.instructions = ev.instructions ?? [];
      s.skills = ev.skills ?? [];
      const where = s.roots.map((r) => r.path).join(", ");
      const upgraded = prevMode === "general" && ev.workspaceMode === "coding";
      let text = upgraded ? `Enabled Coding mode in ${where}` : `Attached workspace: ${where} (${ev.workspaceMode})`;
      // Folders are only ever added after the ones there are.
      if (had > 0 && s.roots.length > had) {
        const added = s.roots.slice(had).map((r) => r.path);
        const names = s.roots.map((r) => r.name);
        text = `Added to the workspace: ${added.join(", ")} (${ev.workspaceMode}). Paths now start with ${names.join(", ")}.`;
      }
      s.items.push({ kind: "notice", text });
      return;
    }
    case "status":
      s.status = ev.state;
      s.canRetry = ev.state === "idle" && ev.canRetry === true;
      return;
    case "notice":
      s.items.push({ kind: "notice", text: ev.text });
      return;
    case "error":
      s.items.push({ kind: "error", text: ev.message });
      return;
  }
}

/** The text of the most recent user message, if there is one. */
export function lastUserText(items: readonly Item[]): string | undefined {
  for (let i = items.length - 1; i >= 0; i--) {
    const it = items[i];
    if (it?.kind === "user") return it.text;
  }
  return undefined;
}
