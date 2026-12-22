import { apiToken, apiUrl } from "../api.ts";
import { createEventBatcher } from "../engine/batcher.ts";
import type { ServerEvent } from "../protocol.ts";
import { noteContextEvent, resetContextBreakdown } from "./contextBreakdown.ts";
import { loadSecrets } from "./secrets.ts";
import { loadSessions } from "./sessions.ts";
import { dispatchBatch, resetChat, setChat } from "./store.ts";
import { refreshTimeline, resetTimeline } from "./timeline.ts";
import { noteEvent, resetWorkspace } from "./workspace.ts";

/**
 * Opens the event stream of one session, after forgetting what the last one showed. The first message
 * is a snapshot; after that every kernel event arrives in order. EventSource reconnects by itself, and
 * each reconnect begins with a fresh snapshot. Returns what closes the stream.
 */
export function connect(session: string): () => void {
  resetChat(session);
  resetWorkspace();
  resetTimeline();
  resetContextBreakdown();
  const batcher = createEventBatcher((events) => {
    dispatchBatch(events);
    let shouldRefreshTimeline = false;
    for (const ev of events) {
      noteEvent(ev);
      noteContextEvent(ev);
      if (ev.type === "snapshot") {
        void loadSecrets();
        shouldRefreshTimeline = true;
      } else if (
        ev.type === "history_reset" ||
        ev.type === "user" ||
        ev.type === "assistant_end" ||
        (ev.type === "status" && ev.state === "idle")
      ) {
        shouldRefreshTimeline = true;
      }
    }
    if (shouldRefreshTimeline) void refreshTimeline();
  });
  const es = new EventSource(
    apiUrl(`/events?session=${encodeURIComponent(session)}&token=${encodeURIComponent(apiToken())}`),
  );
  // `connected` flips true only when the server's initial (or post-reconnect) snapshot arrives, inside the
  // same batch that replaces stale chat and activity state; flipping it on `open` would briefly expose
  // pre-disconnect status and pending approvals before the fresh snapshot lands.
  es.onerror = () => {
    setChat("connected", false);
    // The server refused to reconnect (a 404: the session is gone). Find out what there is to show now.
    if (es.readyState === EventSource.CLOSED) void loadSessions();
  };
  es.onmessage = (e) => {
    let ev: ServerEvent;
    try {
      ev = JSON.parse(e.data) as ServerEvent;
    } catch {
      return;
    }
    // Vault, provider and session-list changes are not kernel events: re-fetch instead of reducing.
    if (ev.type === "secrets_changed") {
      void loadSecrets();
      noteContextEvent(ev);
      return;
    }
    if (ev.type === "sessions_changed") {
      void loadSessions();
      return;
    }
    batcher.push(ev);
  };
  return () => {
    batcher.dispose();
    es.close();
  };
}
