import { createEffect, createMemo, For, Show } from "solid-js";
import { formatTokens } from "../lib/format.ts";
import { activeModelContextWindow, formatContextUsage, liveModelsStamp } from "../lib/vault.ts";
import { formatBytes } from "../lib/workspace.ts";
import { liveModels, loadLiveModels } from "../state/models.ts";
import { vault } from "../state/secrets.ts";
import { activeSession, selectSession, sessions } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { openPane, setWorkspaceTask } from "../state/ui.ts";
import { changes, dataOf, openFile } from "../state/workspace.ts";
import { Badge, Button } from "../ui/index.ts";
import { ContextStack } from "./ContextStack.tsx";

/** What the model is working with: the workspace, the instructions it was given, and how much it has used. */
export function ContextTab() {
  const git = () => dataOf(changes());
  const contextWindow = createMemo(() =>
    activeModelContextWindow(vault(), chat.provider, chat.model, liveModels(chat.provider)?.models),
  );

  // A window nobody configured may still be known to the provider: ask, once there is a key to ask with.
  const stamp = createMemo(() => {
    const win = activeModelContextWindow(vault(), chat.provider, chat.model);
    return win ? "" : liveModelsStamp(vault()?.providers[chat.provider]);
  });
  createEffect(() => loadLiveModels(chat.provider, stamp()));
  const lineage = () => activeSession()?.forkedFrom;
  const parentTitle = () => {
    const origin = lineage();
    if (!origin) return "";
    const parent = sessions()?.sessions.find((s) => s.id === origin.sessionId);
    return parent?.title || origin.sessionId;
  };
  return (
    <div class="context">
      <Show when={lineage()}>
        {(origin) => (
          <section>
            <h3>Lineage</h3>
            <p class="muted">
              Forked from{" "}
              <Button variant="link" onClick={() => void selectSession(origin().sessionId)}>
                {parentTitle()}
              </Button>
            </p>
          </section>
        )}
      </Show>
      <section>
        <h3>Workspace</h3>
        <div class="pane-row">
          <Badge tone={chat.workspaceMode === "none" ? "neutral" : "working"}>
            {chat.workspaceMode === "none" ? "No workspace" : chat.workspaceMode === "general" ? "General" : "Coding"}
          </Badge>
          <Show when={chat.workspaceMode !== "coding"}>
            <Button
              size="sm"
              variant="ghost"
              disabled={chat.status === "running"}
              onClick={() => setWorkspaceTask(chat.workspaceMode === "none" ? "attach" : "upgrade")}
            >
              {chat.workspaceMode === "none" ? "+ Add workspace" : "Enable Coding mode"}
            </Button>
          </Show>
        </div>
        <For each={chat.roots} fallback={<p class="path">No local folder attached.</p>}>
          {(root, i) => (
            <>
              <p class="path" title={root.path}>
                {root.path}
              </p>
              <Show when={git()?.folders[i()]?.branch}>{(branch) => <p class="muted">on {branch()}</p>}</Show>
            </>
          )}
        </For>
        <Show when={chat.roots.length > 0}>
          <Button
            size="sm"
            variant="ghost"
            disabled={chat.status === "running"}
            onClick={() => setWorkspaceTask("add")}
          >
            + Add folder
          </Button>
        </Show>
      </section>

      <section>
        <h3>Instructions</h3>
        <Show
          when={chat.instructions.length > 0}
          fallback={
            <p class="muted">None loaded. Put an AGENTS.md at the workspace root to tell the agent how to work here.</p>
          }
        >
          <ul class="plain">
            <For each={chat.instructions}>
              {(file) => (
                <li>
                  <Button
                    variant="link"
                    onClick={() => {
                      openPane("files");
                      void openFile(file.path);
                    }}
                  >
                    {file.path}
                  </Button>
                  <span class="muted"> · {formatBytes(file.bytes)}</span>
                  <Show when={file.truncated}>
                    <p class="warn">Too long: only the first part reaches the model.</p>
                  </Show>
                </li>
              )}
            </For>
          </ul>
          <p class="muted">Sent to the model with every request, so they count against its context.</p>
        </Show>
      </section>

      <Show when={chat.skills.length > 0}>
        <section>
          <h3>Skills</h3>
          <ul class="plain">
            <For each={chat.skills}>
              {(skill) => (
                <li>
                  <strong>{skill.name}</strong>
                  <span class="muted"> · {skill.source}</span>
                  <p class="muted">{skill.description}</p>
                </li>
              )}
            </For>
          </ul>
        </section>
      </Show>

      <section>
        <h3>What the next request carries</h3>
        <ContextStack />
      </section>

      <section>
        <h3>Tokens</h3>
        <Show when={chat.usage.input + chat.usage.output > 0} fallback={<p class="muted">Nothing used yet.</p>}>
          <dl class="stats">
            <dt>Last request</dt>
            <dd title="Tokens the model was sent in its latest request, cached ones included">
              {formatContextUsage(chat.context, contextWindow())}
            </dd>
            <Show when={contextWindow()}>
              {(win) => (
                <>
                  <dt>Context window</dt>
                  <dd>{formatTokens(win())}</dd>
                </>
              )}
            </Show>
            <dt>Sent, in all</dt>
            <dd>{formatTokens(chat.usage.input)}</dd>
            <dt>Received, in all</dt>
            <dd>{formatTokens(chat.usage.output)}</dd>
            <Show when={chat.usage.cacheRead > 0}>
              <dt>Read from cache</dt>
              <dd>{formatTokens(chat.usage.cacheRead)}</dd>
            </Show>
          </dl>
          <p class="muted">
            "Last request" is how much of the model's context the conversation takes now. Totals count what this page
            has seen since it connected.
          </p>
        </Show>
      </section>
    </div>
  );
}
