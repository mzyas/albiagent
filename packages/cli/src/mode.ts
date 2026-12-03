export type CliMode = "prompt" | "tui" | "web";

export interface CliModeInput {
  prompt?: string;
  tui: boolean;
  web: boolean;
  noPanel: boolean;
  port?: string;
}

export type CliModeResult = { ok: true; mode: CliMode } | { ok: false; message: string };

/**
 * Resolves the CLI execution mode from flags and terminal interactivity.
 * TTY sessions default to TUI unless `--web` or `--prompt` is given; non-TTY invocations
 * keep web serve mode by default so piped automation and existing callers remain unchanged.
 */
export function resolveCliMode(input: CliModeInput, isTTY: boolean): CliModeResult {
  if (input.tui && input.web) {
    return { ok: false, message: "--tui and --web cannot be used together" };
  }
  if (input.prompt !== undefined && input.tui) {
    return { ok: false, message: "--tui cannot be used together with --prompt" };
  }
  if (input.prompt !== undefined && input.web) {
    return { ok: false, message: "--web cannot be used together with --prompt" };
  }
  if (input.noPanel && input.web) {
    return { ok: false, message: "--no-panel and --web cannot be used together" };
  }
  if (input.noPanel && input.prompt === undefined) {
    return {
      ok: false,
      message: "--no-panel only makes sense together with --prompt (otherwise there is nothing to serve)",
    };
  }
  if (input.tui && !isTTY) {
    return { ok: false, message: "--tui requires an interactive terminal (TTY)" };
  }

  const mode: CliMode =
    input.prompt !== undefined ? "prompt" : input.web ? "web" : input.tui ? "tui" : isTTY ? "tui" : "web";

  if (mode === "tui" && input.port !== undefined) {
    return {
      ok: false,
      message: "--port cannot be used in TUI mode (pass --web to start the browser panel server)",
    };
  }

  return { ok: true, mode };
}
