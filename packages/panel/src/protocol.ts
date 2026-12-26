// What the page sends and receives. The kernel's own types live in `wire.ts`; this file re-exports them
// and adds the page's side of the protocol (commands, request bodies).
import type {
  BackgroundTaskState,
  ChangedFile,
  ChangeStatus,
  Changes,
  CheckpointSummary,
  CheckpointsResponse,
  ContextBreakdown,
  ContextPart,
  ContextPartKey,
  CreateSessionBody,
  DesktopBridge,
  FileDiff,
  FileList,
  FilePreview,
  Folder,
  FolderChanges,
  FolderList,
  ForkOrigin,
  ForkSessionBody,
  ForkSessionResponse,
  InstructionInfo,
  KernelEvent,
  LiveModel,
  LiveToolState,
  LoggedEvent,
  PresetProviderBody,
  ProbeModelsBody,
  ProjectBody,
  ProjectInfo,
  ProjectResponse,
  ProviderModelsResponse,
  ProviderPreset,
  ProviderPresetsResponse,
  ProviderSecretView,
  QueuedInput,
  QueueKind,
  RenameSessionBody,
  RenameSessionResponse,
  RequestOutcome,
  RequestPurpose,
  RequestTotals,
  Risk,
  RollbackBody,
  RollbackFileChange,
  RollbackMode,
  RollbackPreview,
  RollbackResult,
  RollbackScope,
  SecretsStatus,
  SessionSummary,
  SessionsResponse,
  SkillInfo,
  Snapshot,
  SnapshotBackendKind,
  StopReason,
  ThinkingEffort,
  UpdateWorkspaceBody,
  Usage,
  WorkspaceFailure,
  WorkspaceMode,
  WorkspaceRoot,
} from "./wire.ts";

export type {
  BackgroundTaskState,
  ChangedFile,
  ChangeStatus,
  Changes,
  CheckpointSummary,
  CheckpointsResponse,
  ContextBreakdown,
  ContextPart,
  ContextPartKey,
  CreateSessionBody,
  DesktopBridge,
  FileDiff,
  FileList,
  FilePreview,
  Folder,
  FolderChanges,
  FolderList,
  ForkOrigin,
  ForkSessionBody,
  ForkSessionResponse,
  InstructionInfo,
  KernelEvent,
  LiveModel,
  LiveToolState,
  PresetProviderBody,
  ProbeModelsBody,
  ProjectBody,
  ProjectInfo,
  ProjectResponse,
  ProviderModelsResponse,
  ProviderPreset,
  ProviderPresetsResponse,
  ProviderSecretView,
  QueuedInput,
  QueueKind,
  RenameSessionBody,
  RenameSessionResponse,
  RequestOutcome,
  RequestPurpose,
  RequestTotals,
  Risk,
  RollbackBody,
  RollbackFileChange,
  RollbackMode,
  RollbackPreview,
  RollbackResult,
  RollbackScope,
  SecretsStatus,
  SessionSummary,
  SessionsResponse,
  SkillInfo,
  SnapshotBackendKind,
  StopReason,
  ThinkingEffort,
  UpdateWorkspaceBody,
  Usage,
  WorkspaceFailure,
  WorkspaceMode,
  WorkspaceRoot,
};

export type ApprovalRequest = Extract<KernelEvent, { type: "approval_request" }>;
export type SnapshotEvent = { type: "snapshot" } & Snapshot;
/** `secrets_changed` and `sessions_changed` go to every open stream: re-fetch `/secrets` or `/sessions`. */
export type ServerEvent = SnapshotEvent | { type: "secrets_changed" } | { type: "sessions_changed" } | LoggedEvent;

/** `GET /secrets`: `enabled: false` when the server was started without a vault. */
export type SecretsResponse = SecretsStatus | { enabled: false };

/** What the page asks of the session it shows; the `session` field is added when it is sent. */
export type Command =
  | { type: "send"; text: string }
  | { type: "insert"; text: string; source?: string }
  | { type: "follow_up"; text: string }
  | { type: "cancel_queued"; id: string }
  | { type: "cancel_task"; id: string }
  | { type: "approve"; id: string; allow: boolean; remember?: "once" | "session" }
  | { type: "abort" }
  | { type: "retry" }
  | { type: "switch"; provider: string; model?: string }
  | { type: "compact"; instructions?: string; keepRecent?: number }
  | { type: "clear" }
  | { type: "branch"; targetId: string | null };

/** Body of `POST /secrets/provider`. Only fields the user actually changed are sent. */
export interface ProviderPatchBody {
  provider: string;
  apiKey?: string;
  clearApiKey?: boolean;
  baseURL?: string;
  model?: string;
  thinkingEffort?: ThinkingEffort | "";
}
