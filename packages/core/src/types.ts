/**
 * Provider-neutral conversation model. Every provider adapter converts to and
 * from these types, so a session can switch providers between turns.
 */

export interface ImagePart {
  type: "image";
  mimeType: string;
  data: string;
}

export type ToolResultPart =
  | { type: "text"; text: string }
  | ImagePart
  | { type: "artifact_ref"; id: string; mimeType: string; summary: string; bytes?: number };

export interface ToolOutput {
  text: string;
  parts?: ToolResultPart[];
  details?: unknown;
}

export interface ToolUpdate {
  text?: string;
  status?: string;
  progress?: number;
}

export type QueueKind = "steer" | "follow_up";

export interface QueuedInput {
  id: string;
  kind: QueueKind;
  text: string;
  at: number;
}

export interface LiveToolState {
  id: string;
  name: string;
  text: string;
  status?: string;
  progress?: number;
}

export type BackgroundTaskKind = "subagent" | "background";
export type BackgroundTaskStatus = "running" | "completed" | "failed" | "cancelled";
export type TaskDeliveryMode = "follow_up" | "steer" | "none";

export interface BackgroundTaskState {
  id: string;
  kind: BackgroundTaskKind;
  label: string;
  status: BackgroundTaskStatus;
  startedAt: number;
  endedAt?: number;
  progress?: string;
  output?: string;
  error?: string;
  provider?: string;
  model?: string;
}

export type ContentPart =
  | { type: "text"; text: string }
  | ImagePart
  | { type: "tool_call"; id: string; name: string; input: unknown }
  | { type: "tool_result"; callId: string; content: string; isError?: boolean; parts?: ToolResultPart[] };

export interface Message {
  id?: string;
  role: "user" | "assistant";
  kind?: "message" | "compaction" | "notice";
  content: ContentPart[];
  /**
   * Provider-native replay payload (e.g. Anthropic content blocks including
   * thinking blocks, which must be passed back unchanged). Only valid for the
   * same provider, model AND wire API that produced it; adapters ignore it
   * otherwise and rebuild from `content`.
   */
  native?: { provider: string; model: string; api?: string; payload: unknown };
  /** Who produced an assistant message and how it ended. Set by the session. */
  meta?: MessageMeta;
}

export interface HistoryNode {
  id: string;
  parentId: string | null;
  at: number;
  message: Message;
  /** True for a compaction root node: active-branch reconstruction stops here instead of walking older ancestors. */
  resetBranch?: boolean;
}

export interface SessionTreeState {
  headId: string | null;
  nodes: HistoryNode[];
}

export interface CheckpointInfo {
  id: string;
  parentId: string | null;
  at: number;
  role: Message["role"];
  kind: NonNullable<Message["kind"]>;
  preview: string;
  active: boolean;
}

export type HistoryEvent =
  | { type: "message"; node: HistoryNode }
  | { type: "compaction"; node: HistoryNode; summary: string; kept: HistoryNode[] }
  | { type: "clear"; id: string; parentId: string | null; at: number }
  | { type: "branch"; targetId: string | null; at: number };

export type StopReason = "end_turn" | "tool_use" | "max_tokens" | "refusal" | "other";

export interface Usage {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens?: number;
}

export interface MessageMeta {
  provider: string;
  model: string;
  stopReason: StopReason;
  usage: Usage;
  /** Epoch milliseconds when the turn finished. */
  at: number;
}

export interface ToolSpec {
  name: string;
  description: string;
  /** JSON Schema for the tool input. */
  inputSchema: Record<string, unknown>;
}

export type StreamEvent = { type: "text_delta"; text: string } | { type: "reasoning_delta"; text: string };

export interface TurnRequest {
  model: string;
  system: string;
  messages: Message[];
  tools: ToolSpec[];
  signal?: AbortSignal;
  maxTokens?: number;
}

export interface TurnResult {
  message: Message;
  stopReason: StopReason;
  usage: Usage;
}

/** Supported wire protocols that provider adapters implement. */
export type WireApi = "anthropic-messages" | "openai-completions" | "openai-responses" | "google-generative-ai";

/** How a provider endpoint authenticates HTTP requests. */
export type ProviderAuthMode = "api-key" | "bearer" | "none";

/** Extra HTTP headers for provider requests; `null` suppresses an SDK default header. */
export type ProviderHeaders = Record<string, string | null>;

/** One model turn: stream deltas through `onEvent`, resolve with the full assistant message. */
export interface Provider {
  readonly id: string;
  readonly defaultModel: string;
  runTurn(req: TurnRequest, onEvent: (e: StreamEvent) => void): Promise<TurnResult>;
}
