// Wire types shared with @albiagent/server. They come straight from the kernel and the vault
// (type-only imports, erased at build time), so a protocol change breaks `tsc -b` here.
import type {
  BackgroundTaskState,
  InstructionInfo,
  KernelEvent,
  LiveToolState,
  LoggedEvent,
  QueuedInput,
  SkillInfo,
  Snapshot,
} from "@albiagent/core";
import type {
  ChangedFile,
  ChangeStatus,
  Changes,
  CheckpointSummary,
  CheckpointsResponse,
  CreateSessionBody,
  DesktopBridge,
  FileDiff,
  FileList,
  FilePreview,
  SessionSummary,
  SessionsResponse,
  WorkspaceFailure,
} from "@albiagent/server/protocol";
import type { ProviderSecretView, SecretsStatus } from "@albiagent/vault";

export type {
  BackgroundTaskState,
  ChangedFile,
  ChangeStatus,
  Changes,
  CheckpointSummary,
  CheckpointsResponse,
  CreateSessionBody,
  DesktopBridge,
  FileDiff,
  FileList,
  FilePreview,
  InstructionInfo,
  KernelEvent,
  LiveToolState,
  ProviderSecretView,
  QueuedInput,
  SecretsStatus,
  SessionSummary,
  SessionsResponse,
  SkillInfo,
  WorkspaceFailure,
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
  | { type: "steer"; text: string }
  | { type: "follow_up"; text: string }
  | { type: "cancel_queued"; id: string }
  | { type: "cancel_task"; id: string }
  | { type: "approve"; id: string; allow: boolean; remember?: "once" | "session" }
  | { type: "abort" }
  | { type: "retry" }
  | { type: "switch"; provider: string; model?: string }
  | { type: "compact"; instructions?: string; keepRecent?: number }
  | { type: "clear" }
  | { type: "branch"; targetId: string };

/** Body of `POST /secrets/provider`. Only fields the user actually changed are sent. */
export interface ProviderPatchBody {
  provider: string;
  apiKey?: string;
  clearApiKey?: boolean;
  baseURL?: string;
  model?: string;
}
