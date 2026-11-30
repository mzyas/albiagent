import { createMemo, Match, Switch } from "solid-js";
import { type PaneTab, paneTab, paneWide, setPaneOpen, setPaneTab, setPaneWide } from "../state/ui.ts";
import { changes, dataOf } from "../state/workspace.ts";
import { Button, Tabs } from "../ui/index.ts";
import { ChangesTab } from "./ChangesTab.tsx";
import { ContextTab } from "./ContextTab.tsx";
import { FilesTab } from "./FilesTab.tsx";

const TABS: readonly { id: PaneTab; label: string }[] = [
  { id: "changes", label: "Changes" },
  { id: "files", label: "Files" },
  { id: "context", label: "Context" },
];

/** The right-hand pane: what changed, the workspace's files, and what the model is working with. */
export function SidePane() {
  const count = () => dataOf(changes())?.files.length ?? 0;
  const tabItems = createMemo(() =>
    TABS.map((t) => ({
      id: t.id,
      label: t.label,
      badge: t.id === "changes" && count() > 0 ? count() : undefined,
    })),
  );
  return (
    <aside class="pane" data-wide={paneWide()} aria-label="Workspace">
      <Tabs
        items={tabItems()}
        value={paneTab()}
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
          <Match when={paneTab() === "changes"}>
            <ChangesTab />
          </Match>
          <Match when={paneTab() === "files"}>
            <FilesTab />
          </Match>
          <Match when={paneTab() === "context"}>
            <ContextTab />
          </Match>
        </Switch>
      </Tabs>
    </aside>
  );
}
