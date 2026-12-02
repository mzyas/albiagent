import path from "node:path";
import { defaultVaultDir } from "@albiagent/vault";

/**
 * Where conversations are kept: beside the vault (in `dir`, the per-user config dir by default), never
 * inside a workspace. The command line and the desktop app both use this, so they see the same sessions.
 */
export function defaultSessionsDir(dir: string = defaultVaultDir()): string {
  return path.join(dir, "sessions");
}

/** Where offloaded artifacts are kept: sibling to `sessions/` under the user config dir. */
export function defaultArtifactsDir(dir: string = defaultVaultDir()): string {
  return path.join(dir, "artifacts");
}

/** Where user-level domain skills live: sibling to `sessions/` under the user config dir. */
export function defaultSkillsDir(dir: string = defaultVaultDir()): string {
  return path.join(dir, "skills");
}

/** Path to user-level `mcp.json` beside the vault (never loaded automatically from workspaces). */
export function defaultMcpConfigFile(dir: string = defaultVaultDir()): string {
  return path.join(dir, "mcp.json");
}
