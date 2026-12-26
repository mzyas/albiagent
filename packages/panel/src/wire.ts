// Wire types of the kernel's HTTP/SSE protocol, as the page sees them. Types only, no imports and no
// runtime code. The kernel is the Go runtime (`runtime/internal/types`, `runtime/internal/core`,
// `runtime/internal/vault` and `runtime/internal/server`); these declarations mirror what it sends,
// so a protocol change there means a change here (and in `protocol.ts` if the page's own commands move).

// ---- conversation -----------------------------------------------------------------------------

export type Risk = "read" | "write" | "exec";

/** Coarse capability tags the kernel's policy engine uses to gate tool execution. */
export type KnownCapability =
  | "fs.read"
  | "fs.write"
  | "exec"
  | "net.read"
  | "net.write"
  | "secret.use"
  | "external.write"
  | "agent.spawn"
  | "mcp.call";

export type ToolCapability = KnownCapability | (string & {});

export type StopReason = "end_turn" | "tool_use" | "max_tokens" | "refusal" | "other";

export interface Usage {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens?: number;
}

export type QueueKind = "steer" | "insert" | "follow_up";

export interface QueuedInput {
  id: string;
  kind: QueueKind;
  text: string;
  at: number;
  source?: string;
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

/** A workspace instruction file in the system prompt: names and sizes only, the text stays in the kernel. */
export interface InstructionInfo {
  /** Relative to the workspace root. */
  path: string;
  /** Size of the file on disk. */
  bytes: number;
  truncated: boolean;
}

/** A loaded domain skill: the catalog entry only. */
export interface SkillInfo {
  name: string;
  description: string;
  source: string;
  bytes: number;
}

/** One folder a session works in. */
export interface WorkspaceRoot {
  /** What paths in this folder start with when the session has several. */
  name: string;
  path: string;
}

export type WorkspaceMode = "none" | "general" | "coding";

/** Why the session asked the model: a step of a turn, or the summary of a compaction. */
export type RequestPurpose = "step" | "summary";
export type RequestOutcome = "ok" | "error" | "aborted";

/** The requests a session has finished since the kernel opened it, added up (`RequestTotals` in `events.go`). */
export interface RequestTotals {
  requests: number;
  /** Without the aborted ones. */
  failed: number;
  /** The user stopped the turn. */
  aborted: number;
  durationMs: number;
  /** The requests the model began to answer; `firstTokenMs` adds up their waits for the first token. */
  answered: number;
  firstTokenMs: number;
  /** Without `cacheReadTokens`, as in `Usage`. */
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
}

/** Events are what the page consumes: one per thing that happens in a session. */
export type KernelEvent =
  | { type: "user"; text: string; nodeId?: string; kind?: string; source?: string }
  | { type: "text_delta"; text: string }
  | { type: "reasoning_delta"; text: string }
  | {
      type: "assistant_end";
      text: string;
      nodeId?: string;
      stopReason: StopReason;
      usage: Usage;
      provider: string;
      model: string;
    }
  | { type: "tool_call"; id: string; name: string; input: unknown; risk: Risk | "unknown" }
  | { type: "tool_update"; id: string; name: string; text?: string; status?: string; progress?: number }
  | {
      type: "approval_request";
      id: string;
      name: string;
      input: unknown;
      risk: Risk;
      capabilities?: readonly ToolCapability[];
      reason?: string;
      scopeKey?: string;
    }
  | { type: "approval_resolved"; id: string; allow: boolean }
  | { type: "tool_result"; id: string; name: string; content: string; isError: boolean }
  | { type: "queue_changed"; steer: QueuedInput[]; insert?: QueuedInput[]; followUp: QueuedInput[] }
  | { type: "task_start"; task: BackgroundTaskState }
  | { type: "task_update"; id: string; progress?: string; text?: string }
  | { type: "task_end"; task: BackgroundTaskState }
  | { type: "history_reset"; reason: "compacted" | "cleared" | "branched"; snapshot: Snapshot }
  | { type: "provider_changed"; provider: string; model: string }
  | {
      type: "workspace_changed";
      cwd: string;
      roots: WorkspaceRoot[];
      workspaceMode: WorkspaceMode;
      instructions: InstructionInfo[];
      skills?: SkillInfo[];
    }
  /** `canRetry` is set when the session goes idle. */
  | { type: "status"; state: "idle" | "running"; canRetry?: boolean }
  /**
   * One request to the model begins (`step` counts from 0 and is sent for step requests only). `at` is Unix
   * milliseconds on the kernel's clock.
   */
  | {
      type: "request_start";
      id: string;
      purpose: RequestPurpose;
      step?: number;
      provider: string;
      model: string;
      at: number;
    }
  /** The model began to answer the request with that `id`: with text, reasoning or a tool call. */
  | { type: "request_first_token"; id: string; firstTokenMs: number }
  /**
   * The request with that `id` ended. It comes before the step's `assistant_end`. `firstTokenMs` is missing when
   * the model did not begin to answer; `usage` and `stopReason` are sent for an `ok` outcome only. `totals`
   * include this request.
   */
  | {
      type: "request_end";
      id: string;
      purpose: RequestPurpose;
      step?: number;
      outcome: RequestOutcome;
      durationMs: number;
      firstTokenMs?: number;
      usage?: Usage;
      stopReason?: StopReason;
      totals: RequestTotals;
    }
  | { type: "notice"; text: string }
  | { type: "error"; message: string };

export type LoggedEvent = KernelEvent & { seq: number };

export interface Snapshot {
  log: LoggedEvent[];
  /** The latest `request_*` events, oldest first; `log` has none. Missing before the first request. */
  requests?: LoggedEvent[];
  /** The step of the latest request since the last user message, from 0. Missing before it and between turns. */
  step?: number;
  live: { text: string; reasoning: string } | null;
  liveTools?: LiveToolState[];
  queues?: { steer: QueuedInput[]; insert?: QueuedInput[]; followUp: QueuedInput[] };
  tasks?: BackgroundTaskState[];
  status: "idle" | "running";
  provider: string;
  model: string;
  providers: string[];
  pending: Extract<KernelEvent, { type: "approval_request" }>[];
  /** The first of `roots`, or empty when running domain-agnostically. */
  cwd: string;
  roots: WorkspaceRoot[];
  workspaceMode?: WorkspaceMode;
  /** Instruction files in the system prompt (names and sizes only). */
  instructions: InstructionInfo[];
  /** Loaded domain skills (catalog names and descriptions only). */
  skills?: SkillInfo[];
  canRetry: boolean;
}

/** One slice of what the next request to the model is made of (`ContextPartKey` in `internal/core/breakdown.go`). */
export type ContextPartKey =
  | "system"
  | "toolPrompts"
  | "skills"
  | "instructions"
  | "tools"
  | "summary"
  | "user"
  | "assistant"
  | "toolCalls"
  | "toolResults"
  | "cleared";

export interface ContextPart {
  key: ContextPartKey;
  tokens: number;
  /** Messages (user, assistant, summary) or blocks (tool calls and results) in it; left out for the system prompt. */
  count?: number;
}

/** `GET /context?session=`: the next request's make-up, estimated the way automatic compaction estimates it. */
export interface ContextBreakdown {
  /** The model's context window in tokens; 0 when not configured. */
  window: number;
  /** Where automatic compaction starts; 0 when the session does not compact by itself. */
  trigger: number;
  /** The latest request as the provider counted it; 0 before the first reply and after a compaction. */
  reported: number;
  /** The sum of `parts`. */
  estimated: number;
  /** In a fixed order: the system prompt and tool definitions first, then the history. Empty parts are left out. */
  parts: ContextPart[];
}

// ---- vault ------------------------------------------------------------------------------------

/** Wire protocols a provider endpoint can speak. */
export type WireApi = "anthropic-messages" | "openai-completions" | "openai-responses" | "google-generative-ai";

/** How a provider endpoint authenticates HTTP requests. */
export type ProviderAuthMode = "api-key" | "bearer" | "none";

/** Extra HTTP headers for provider requests; `null` suppresses a default header. */
export type ProviderHeaders = Record<string, string | null>;

/** Compatibility toggles every wire API takes, set for the provider as a whole (never in a model's `compat`). */
export interface SharedCompat {
  /** Let the provider's credentials go over plain http:// to another machine. Off unless true. */
  allowPlaintextCredentials?: boolean;
}

/** Compatibility toggles for Anthropic Messages endpoints. */
export interface AnthropicCompat extends SharedCompat {
  supportsEagerToolInputStreaming?: boolean;
  supportsFallbacks?: boolean;
  /** Send `cache_control` so the provider can cache the prompt. On unless false. */
  supportsPromptCaching?: boolean;
  thinkingMode?: "adaptive" | "none";
  /** How long the provider keeps the cached system prompt and tools. Left out, the provider's default. */
  cacheTTL?: "5m" | "1h";
}

/** Compatibility toggles for OpenAI Chat Completions endpoints. */
export interface OpenAICompletionsCompat extends SharedCompat {
  maxTokensField?: "max_completion_tokens" | "max_tokens";
  supportsUsageInStreaming?: boolean;
  supportsDeveloperRole?: boolean;
  requiresNonNullAssistantContent?: boolean;
}

/** Compatibility toggles for OpenAI Responses endpoints. */
export interface OpenAIResponsesCompat extends SharedCompat {
  reasoningEffort?: "none" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max";
  reasoningSummary?: "auto" | "concise" | "detailed";
  store?: boolean;
  includeEncryptedReasoning?: boolean;
  /** Send the system prompt as a developer message. Left out: done for api.openai.com only. */
  developerInstructions?: boolean;
}

/** Compatibility toggles for Google Generative AI endpoints. */
export interface GoogleCompat extends SharedCompat {
  schemaField?: "parametersJsonSchema" | "parameters";
  includeThoughts?: boolean;
  thinkingBudget?: number;
  thinkingLevel?: "minimal" | "low" | "medium" | "high";
  /** Keep the start of the prompt in a `cachedContents` resource. Off unless true. */
  explicitCaching?: boolean;
}

export type ProviderCompat = AnthropicCompat | OpenAICompletionsCompat | OpenAIResponsesCompat | GoogleCompat;

export interface ProviderModelConfig {
  id: string;
  name?: string;
  maxTokens?: number;
  /** Maximum context window size (tokens), used by the page's context heuristics. */
  contextWindow?: number;
  headers?: ProviderHeaders;
  compat?: ProviderCompat;
}

export type ProviderId = string;

export type ThinkingEffort = "default" | "none" | "minimal" | "low" | "medium" | "high" | "xhigh" | "max";

export type VaultState = "uninitialized" | "locked" | "unlocked";

export type Protection = "os-keychain" | "passphrase";

/** What the page may see about one provider. Never the key itself. */
export interface ProviderSecretView {
  id: ProviderId;
  name: string;
  api: WireApi;
  auth: ProviderAuthMode;
  builtin: boolean;
  /** True when the provider is ready to make requests (`auth: "none"` needs no key). */
  configured: boolean;
  /** Why it can't make requests, when the reason is not a missing key: a base URL that fails the checks. */
  problem?: string;
  hasKey: boolean;
  keyHint: string | null;
  defaultBaseURL: string;
  defaultModel: string;
  /** Vault-level baseURL override, if set. Query values other than version selectors are masked. */
  baseURL?: string;
  /** Vault-level model override, if set. */
  model?: string;
  /** Vault-level thinking effort override, if set. */
  thinkingEffort?: ThinkingEffort;
  models: ProviderModelConfig[];
  headers?: ProviderHeaders;
  compat: ProviderCompat;
}

export interface SecretsStatus {
  enabled: true;
  state: VaultState;
  protection: Protection | "unknown";
  /** OS store holding the master key (os-keychain mode), e.g. "Windows DPAPI". */
  keychain: string | null;
  /** Problem that keeps the vault from opening, if any. */
  error?: string;
  /**
   * True when the vault is locked and unlocking it would fix that (passphrase mode). Adding and
   * deleting custom providers wait for it. A vault that can't be opened at all (`error`) blocks
   * adding a custom provider, not deleting one.
   */
  needsUnlock: boolean;
  /** Problem reading `providers.json`, if any (built-ins remain available). */
  configError?: string;
  /** True while a change waits for the running turn to finish before the session picks it up. */
  refreshPending: boolean;
  /** Ordered list of provider IDs: built-ins first, then custom providers. */
  providerOrder: ProviderId[];
  providers: Record<ProviderId, ProviderSecretView>;
  /** Scoped service secret key names and masked hints only (never plaintext). */
  services?: Record<string, Record<string, string>>;
}

/**
 * A ready-made provider for one vendor (`ProviderPreset` in `internal/vault/presets.go`). A template: adding
 * one stores an ordinary provider, and the model list is a set of suggestions, not a whitelist.
 */
export interface ProviderPreset {
  id: ProviderId;
  name: string;
  api: WireApi;
  auth: ProviderAuthMode;
  baseURL: string;
  defaultModel: string;
  models: ProviderModelConfig[];
  compat: ProviderCompat;
}

/** `GET /providers/presets`. */
export interface ProviderPresetsResponse {
  presets: ProviderPreset[];
}

/** One model the provider itself reports (`ModelInfo` in `internal/provider/models.go`). */
export interface LiveModel {
  id: string;
  /** Input window in tokens, when the provider says. */
  contextWindow?: number;
}

/** `GET /providers/<id>/models` or `POST /providers/models`: what the provider's own models endpoint lists now. */
export interface ProviderModelsResponse {
  provider?: ProviderId;
  models: LiveModel[];
}

/** Body of `POST /providers/models`: probes a provider's model list with unsaved connection details. */
export interface ProbeModelsBody {
  provider?: ProviderId;
  api?: WireApi;
  auth?: ProviderAuthMode;
  baseURL?: string;
  apiKey?: string;
}

/**
 * Body of `POST /providers` when adding from a preset. Only these can differ from the preset; a blank one
 * keeps the preset's value, and an `id` lets the same vendor be added twice.
 */
export interface PresetProviderBody {
  preset: string;
  id?: string;
  name?: string;
  baseURL?: string;
  defaultModel?: string;
}

// ---- workspace routes -------------------------------------------------------------------------

export type ChangeStatus = "modified" | "added" | "deleted" | "renamed" | "untracked" | "conflicted";

/**
 * Paths in the workspace routes have `/` separators. They are relative to the session's folder, or start with the
 * name of a folder when the session has several.
 */
export interface ChangedFile {
  path: string;
  /** For a rename: where the file was. */
  from?: string;
  status: ChangeStatus;
  staged: boolean;
  unstaged: boolean;
}

/** `GET /workspace/changes`: one entry for each of the session's `roots`, in their order. */
export interface Changes {
  folders: FolderChanges[];
}

export interface FolderChanges {
  name: string;
  /** False when `reason` says why there are no files. */
  git: boolean;
  /** `failed`: git could not answer for this folder, but did for another. */
  reason?: "no-git" | "no-repo" | "failed";
  branch?: string;
  detached?: boolean;
  files: ChangedFile[];
  /** More files changed than are listed. */
  truncated: boolean;
}

/** `GET /workspace/diff?path=&from=` */
export interface FileDiff {
  path: string;
  /** Unified diff against HEAD; empty when the file has no changes. */
  diff: string;
  truncated: boolean;
}

/** `GET /workspace/files?q=&limit=` */
export interface FileList {
  /** Best match first. */
  files: string[];
  /** How many files the workspace has in all. */
  total: number;
}

/** `GET /workspace/file?path=` */
export interface FilePreview {
  path: string;
  /** Empty for a binary file. */
  content: string;
  binary: boolean;
  /** Size on disk in bytes. */
  size: number;
  truncated: boolean;
}

/** Every workspace route answers `{ error, code }` with a 4xx status when it can't serve the request. */
export interface WorkspaceFailure {
  error: string;
  code?: "invalid" | "not_found";
}

// ---- sessions ---------------------------------------------------------------------------------

export interface ForkOrigin {
  sessionId: string;
  nodeId?: string;
  at: number;
}

/** One row of the session list: a session running in this server, or one saved on disk. */
export interface SessionSummary {
  id: string;
  /** The first thing the user said; empty before they have said anything. */
  title: string;
  /** The first of `roots`, or empty without a workspace. */
  cwd: string;
  roots: WorkspaceRoot[];
  workspaceMode?: WorkspaceMode;
  forkedFrom?: ForkOrigin;
  /** The project it is in, if any. */
  projectId?: string;
  provider: string;
  model: string;
  createdAt: number;
  updatedAt: number;
  messageCount: number;
  /** In memory in this server. A saved session that is not live is opened before it can be used. */
  live: boolean;
  /** Only live sessions run; the rest are idle. */
  status: "idle" | "running";
  /** Tool calls waiting for an answer (live sessions only). */
  pending: number;
}

/** A named set of folders, with the sessions that have its id as their `projectId`. */
export interface ProjectInfo {
  id: string;
  name: string;
  /** Absolute paths. The first is the primary one, where a session of the project starts. There may be none. */
  folders: string[];
  createdAt: number;
}

/** `POST /projects` makes a project, `POST /projects/:id` changes one. `DELETE /projects/:id` leaves its sessions. */
export interface ProjectBody {
  /** The name of the first folder if empty. */
  name: string;
  /** All the folders the project is to have. */
  folders: string[];
  /** For a new project: the sessions to move into it. */
  sessions?: string[];
}

/** The answer to `ProjectBody`. The warnings of `POST /sessions/:id/project` are the same. */
export interface ProjectResponse {
  project: ProjectInfo;
  /** Sessions that could not get every folder of the project, and why. */
  warnings: string[];
}

/** `GET /sessions` */
export interface SessionsResponse {
  /** Newest first. */
  sessions: SessionSummary[];
  /** Oldest first; null on a server that keeps none. */
  projects?: ProjectInfo[] | null;
  /** Workspaces the user has used, most recent first: a choice for a new session. */
  workspaces: string[];
  /** What a request without a `session` means; null when nothing is running. */
  primary: string | null;
  /** False when the server runs one fixed session and can't start or open others. */
  canCreate: boolean;
  /** The workspace of a new session unless told otherwise: what `POST /sessions` uses when the body names neither. */
  defaultFolders: string[];
  defaultWorkspaceMode: WorkspaceMode;
}

/** One folder of a `FolderList`. `name` is what to show for it. */
export interface Folder {
  name: string;
  path: string;
}

/** `GET /folders?path=`: the folders inside `path`; without one, the places to start looking from. */
export interface FolderList {
  /** Empty for the starting places. */
  path: string;
  /** Empty at a drive or filesystem root, which can't be a workspace itself. */
  parent: string;
  folders: Folder[];
  /** There are more folders than the answer holds. */
  truncated: boolean;
}

/** `POST /sessions`: every field is optional. */
export interface CreateSessionBody {
  /** One folder: short for `folders` with only that. */
  cwd?: string;
  /** Absolute paths. */
  folders?: string[];
  /** The project to start in: in its folders, if `folders` names none. */
  projectId?: string;
  workspaceMode?: WorkspaceMode;
  provider?: string;
  model?: string;
}

/** `POST /sessions/:id/workspace` */
export interface UpdateWorkspaceBody {
  /** One folder: short for `folders` with only that. */
  cwd?: string;
  /** All the folders the session is to work in: those it has, which can't be left out, and any to add. */
  folders?: string[];
  workspaceMode: WorkspaceMode;
}

/** `POST /sessions/:id/fork` */
export interface ForkSessionBody {
  targetNodeId?: string;
  /** Another folder than the source's. A session with several folders can only be forked in all of them. */
  cwd?: string;
  workspaceMode?: WorkspaceMode;
  provider?: string;
  model?: string;
}

/** `POST /sessions/:id/fork` response */
export interface ForkSessionResponse {
  session: SessionSummary;
  forkedFrom: ForkOrigin;
}

/** `POST /sessions/:id/rename` */
export interface RenameSessionBody {
  title: string;
}

/** `POST /sessions/:id/rename` response */
export interface RenameSessionResponse {
  session: SessionSummary;
}

export type RollbackScope = "conversation" | "workspace" | "both";
export type RollbackMode = "before" | "after";
export type SnapshotBackendKind = "git" | "file";

/** `POST /sessions/:id/rollback` and `POST /sessions/:id/rollback/preview` */
export interface RollbackBody {
  targetId?: string | null;
  mode?: RollbackMode;
  scope?: RollbackScope;
}

export interface RollbackFileChange {
  path: string;
  action: "restore" | "recreate" | "delete";
}

export interface RollbackPreview {
  targetHeadId: string | null;
  scope: RollbackScope;
  mode: RollbackMode;
  droppedMessages: number;
  workspaceAvailable: boolean;
  backend?: SnapshotBackendKind;
  partial?: boolean;
  warnings?: string[];
  files: RollbackFileChange[];
}

export interface RollbackResult {
  headId: string | null;
  scope: RollbackScope;
  mode: RollbackMode;
  restoredFiles: RollbackFileChange[];
  undoSnapshotId?: string;
  undoCheckpointNote?: string;
  warnings?: string[];
}

/** Every session route answers `{ error, code }` with a 4xx status when it can't do what was asked. */
export interface SessionFailure {
  error: string;
  code: "invalid" | "not_found" | "unsupported" | "conflict";
}

export interface CheckpointSummary {
  id: string;
  parentId: string | null;
  at: number;
  role: "user" | "assistant";
  kind: "message" | "insert" | "compaction" | "notice";
  preview: string;
  active: boolean;
  isBranchTip?: boolean;
  hasSnapshot?: boolean;
  snapshotBackend?: SnapshotBackendKind;
  snapshotPartial?: boolean;
  snapshotWarnings?: string[];
}

export interface CheckpointsResponse {
  headId: string | null;
  checkpoints: CheckpointSummary[];
}

// ---- desktop shell ----------------------------------------------------------------------------

/**
 * What the desktop app's window gives the page (the page is also opened in plain browsers, where there
 * is none). The Wails shell binds `PickDirectory`, and `desktop.ts` wraps it into this shape. Not an HTTP
 * route: nothing here reaches the file system except through the shell's own checks.
 */
export interface DesktopBridge {
  /**
   * Shows the system's folder picker and resolves to the folder chosen, or null if it was cancelled.
   * `startIn` (an absolute path) is where the picker opens.
   */
  pickDirectory(startIn?: string): Promise<string | null>;
}
