import { COMMANDS, type ParsedCommand, resolveModelArgs } from "../lib/commands.ts";
import { clearSession, compactSession, forkActiveSession, insertMessage, retryTurn, switchModel } from "./actions.ts";
import { sessions } from "./sessions.ts";
import { chat, pushLocalError, pushLocalNotice } from "./store.ts";
import { openPane, openSettings, setNewSessionOpen, setSwitcherOpen } from "./ui.ts";

function helpText(): string {
  return [
    "Commands:",
    ...COMMANDS.map((c) => `${c.usage ?? `/${c.name}`} — ${c.summary}`),
    "@ in a message mentions a file.",
  ].join("\n");
}

/** Runs a slash command. Commands never reach the model; their answers are lines of the panel's own. */
export function runSlashCommand(cmd: ParsedCommand): void {
  switch (cmd.name) {
    case "model": {
      const request = resolveModelArgs(cmd.args, chat.providers, chat.provider);
      if ("error" in request) pushLocalError(request.error);
      else if (request.open) setSwitcherOpen(true);
      else switchModel(request.provider, request.model);
      return;
    }
    case "new":
      if (sessions()?.canCreate === false) pushLocalNotice("This server runs a single session.");
      else setNewSessionOpen(true);
      return;
    case "fork": {
      if (sessions()?.canCreate === false) {
        pushLocalNotice("This server runs a single session.");
        return;
      }
      if (cmd.args.length > 1) {
        pushLocalError("Usage: /fork [checkpointId]");
        return;
      }
      void forkActiveSession(cmd.args[0] || undefined);
      return;
    }
    case "insert": {
      const msg = cmd.args.join(" ").trim();
      if (!msg) pushLocalError("Usage: /insert <text>");
      else insertMessage(msg);
      return;
    }
    case "retry":
      if (chat.canRetry) void retryTurn();
      else pushLocalNotice("There is nothing to retry: the last turn finished.");
      return;
    case "changes":
    case "files":
    case "timeline":
    case "context":
      openPane(cmd.name);
      return;
    case "settings":
    case "keys":
      openSettings("providers");
      return;
    case "compact":
      if (chat.status === "running") pushLocalNotice("Cannot compact while a turn is running.");
      else compactSession(cmd.args.length > 0 ? cmd.args.join(" ") : undefined);
      return;
    case "clear":
      if (chat.status === "running") pushLocalNotice("Cannot clear while a turn is running.");
      else if (cmd.args.length > 0) pushLocalError("Usage: /clear");
      else clearSession();
      return;
    case "help":
      pushLocalNotice(helpText());
      return;
  }
}
