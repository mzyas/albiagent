import type { ToolCapability } from "./policy.js";
import type { Risk } from "./tool.js";
import type { Message, ToolOutput, ToolSpec } from "./types.js";

export interface BeforeModelCallContext {
  provider: string;
  model: string;
  step: number;
  system: string;
  messages: readonly Message[];
  tools: readonly ToolSpec[];
  cwd?: string;
  signal: AbortSignal;
}

export interface BeforeModelCallResult {
  system?: string;
  messages?: Message[];
  tools?: ToolSpec[];
}

export interface BeforeToolCallContext {
  callId: string;
  name: string;
  input: unknown;
  risk: Risk;
  capabilities: readonly ToolCapability[];
  cwd?: string;
  signal: AbortSignal;
}

export type BeforeToolCallResult = { block: true; reason: string } | { block?: false; input?: unknown };

export interface AfterToolCallContext {
  callId: string;
  name: string;
  input: unknown;
  risk: Risk;
  capabilities: readonly ToolCapability[];
  output: ToolOutput;
  isError: boolean;
  cwd?: string;
  signal: AbortSignal;
}

export interface AfterToolCallResult {
  output?: ToolOutput;
  isError?: boolean;
  stopTurn?: boolean;
  notice?: string;
}

/**
 * Controlled lifecycle hooks around model requests and tool invocations.
 * Note: `beforeToolCall` can narrow or block a call, but it can never bypass `ApprovalPolicy`.
 */
export interface SessionHooks {
  beforeModelCall?(
    ctx: BeforeModelCallContext,
  ): BeforeModelCallResult | undefined | void | Promise<BeforeModelCallResult | undefined> | Promise<void>;
  beforeToolCall?(
    ctx: BeforeToolCallContext,
  ): BeforeToolCallResult | undefined | void | Promise<BeforeToolCallResult | undefined> | Promise<void>;
  afterToolCall?(
    ctx: AfterToolCallContext,
  ): AfterToolCallResult | undefined | void | Promise<AfterToolCallResult | undefined> | Promise<void>;
}
