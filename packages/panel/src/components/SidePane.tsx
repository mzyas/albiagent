import { createEffect, createMemo, Match, on, Switch } from "solid-js";
import { activeId } from "../state/sessions.ts";
import { chat } from "../state/store.ts";
import { type PaneTab, paneTab, paneWide, setPaneOpen, setPaneTab, setPaneWide } from "../state/ui.ts";
import { changes, dataOf } from "../state/workspace.ts";
import { Button, Tabs } from "../ui/index.ts";
import { ActivityTab } from "./ActivityTab.tsx";
import { ChangesTab } from "./ChangesTab.tsx";
import { ContextTab } from "./ContextTab.tsx";
import { FilesTab } from "./FilesTab.tsx";
import { TimelineTab } from "./TimelineTab.tsx";

/** The right-hand pane: what changed, the workspace's files, and what the model is working with. */
export function SidePane() {
  const count = () => dataOf(changes())?.files.length ?? 0;
  const hasGit = () => dataOf(changes())?.git === true;

  createEffect(
    on(
      () => [activeId(), chat.workspaceMode] as const,
      ([, mode]) => {
        if (mode === "none") {
          setPaneTab("context");
        } else if (mode === "general") {
          setPaneTab("files");
        } else if (mode === "coding" && paneTab() === "context" && chat.cwd) {
          // Keep user's explicit context tab unless coming from a fresh session if desired.
        }
      },
    ),
  );

  const tabItems = createMemo(() => {
    const timeline = { id: "timeline" as PaneTab, label: "Timeline" };
    const activity = { id: "activity" as PaneTab, label: "Activity" };
    if (chat.workspaceMode === "none") {
      return [{ id: "context" as PaneTab, label: "Context" }, activity, timeline];
    }
    if (chat.workspaceMode === "general") {
      const items: { id: PaneTab; label: string; badge?: number }[] = [{ id: "files", label: "Files" }];
      if (hasGit()) {
        items.push({ id: "changes", label: "Changes", badge: count() > 0 ? count() : undefined });
      }
      items.push(timeline, { id: "context", label: "Context" }, activity);
      return items;
    }
    return [
      { id: "changes" as PaneTab, label: "Changes", badge: count() > 0 ? count() : undefined },
      { id: "files" as PaneTab, label: "Files" },
      timeline,
      { id: "context" as PaneTab, label: "Context" },
      activity,
    ];
  });

  const activeTab = createMemo<PaneTab>(() => {
    const items = tabItems();
    const cur = paneTab();
    if (items.some((t) => t.id === cur)) return cur;
    return items[0]?.id ?? "context";
  });

  return (
    <aside class="pane" data-wide={paneWide()} aria-label="Workspace">
      <Tabs
        items={tabItems()}
        value={activeTab()}
        onChange={setPaneTab}
        ariaLabel="Workspace views"
        panelId="pane-panel"
        trailing={
          <>
            <Button
              variant="ghost"
              aria-pressed={paneWide()}
              title={paneWide() ? "Make the pane narrower" : "Make the pane wider"}
              onClick={() => setPaneWide(!paneWide())}
            >
              {paneWide() ? "⇥" : "⇤"}
            </Button>
            <Button variant="ghost" aria-label="Close the pane" onClick={() => setPaneOpen(false)}>
              ×
            </Button>
          </>
        }
      >
        <Switch>
          <Match when={activeTab() === "changes"}>
            <ChangesTab />
          </Match>
          <Match when={activeTab() === "files"}>
            <FilesTab />
          </Match>
          <Match when={activeTab() === "timeline"}>
            <TimelineTab />
          </Match>
          <Match when={activeTab() === "context"}>
            <ContextTab />
          </Match>
          <Match when={activeTab() === "activity"}>
            <ActivityTab />
          </Match>
        </Switch>
      </Tabs>
    </aside>
  );
}
