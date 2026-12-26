import { createSignal } from "solid-js";
import { parseSendMode, type SendMode } from "../lib/send.ts";
import { clampWidth } from "../ui/primitives/navigation.ts";

/** 0 while the page has not been laid out yet (it says nothing then, so it counts as a wide screen). */
const viewportWidth = () => window.innerWidth;

/**
 * Whether the window is narrow, so the sidebar and the pane cover the conversation instead of sitting beside it.
 * Follows the window; the same width as SplitPane's and `.app`'s narrow rules.
 */
const narrowQuery = window.matchMedia("(min-width: 1px) and (max-width: 900px)");
const [narrowWindow, setNarrowWindow] = createSignal(narrowQuery.matches);
narrowQuery.addEventListener("change", (e) => setNarrowWindow(e.matches));
export const isNarrow = narrowWindow;

export type SettingsTab = "providers" | "appearance" | "vault" | "shortcuts";
export type ThemePreference = "system" | "zen" | "smoked" | "acrylic" | "candy";

const THEME_PREF = "albiagent.theme";

function readThemePref(): ThemePreference {
  try {
    const raw = localStorage.getItem(THEME_PREF);
    if (raw === "light") return "zen";
    if (raw === "dark") return "smoked";
    if (raw === "system" || raw === "zen" || raw === "smoked" || raw === "acrylic" || raw === "candy") return raw;
    return "system";
  } catch {
    return "system";
  }
}

export function applyTheme(pref: ThemePreference): void {
  if (typeof document === "undefined") return;
  document.documentElement.dataset.theme = pref;
}

const [themePrefSignal, setThemePrefSignal] = createSignal<ThemePreference>(readThemePref());
export const themePreference = themePrefSignal;

export function setThemePreference(pref: ThemePreference): void {
  setThemePrefSignal(pref);
  applyTheme(pref);
  try {
    localStorage.setItem(THEME_PREF, pref);
  } catch {
    // Storage can be blocked; theme resets to system default on reload.
  }
}

// ---- how a message typed while a turn runs is sent ----------------------------------------------

const SEND_PREF = "albiagent.send";

function readSendPref(): SendMode {
  try {
    return parseSendMode(localStorage.getItem(SEND_PREF));
  } catch {
    return parseSendMode(null);
  }
}

const [sendModeSignal, setSendModeSignal] = createSignal<SendMode>(readSendPref());
export const sendMode = sendModeSignal;

export function setSendMode(mode: SendMode): void {
  setSendModeSignal(mode);
  try {
    localStorage.setItem(SEND_PREF, mode);
  } catch {
    // Storage can be blocked; the preset goes back to Queue on reload.
  }
}

export const ADD_PROVIDER_TARGET = "__add__";

export const [settingsOpen, setSettingsOpen] = createSignal(false);
export const [settingsTab, setSettingsTab] = createSignal<SettingsTab>("providers");
export const [settingsProviderTarget, setSettingsProviderTarget] = createSignal<string | null>(null);

export function openSettings(tab: SettingsTab = "providers", providerTarget: string | null = null): void {
  setSettingsTab(tab);
  setSettingsProviderTarget(providerTarget);
  setSettingsOpen(true);
}

export function closeSettings(): void {
  setSettingsOpen(false);
}

/** Whether the conversation follows new output. The composer sets it when the user sends. */
export const [stickToBottom, setStickToBottom] = createSignal(true);

let composer: HTMLTextAreaElement | undefined;
export function registerComposer(el: HTMLTextAreaElement | undefined): void {
  composer = el;
}
/** True while the user has typed something into the message box, so nothing should steal focus. */
export function composerBusy(): boolean {
  return composer !== undefined && document.activeElement === composer && composer.value.trim() !== "";
}

// ---- the message box takes text from elsewhere ("Edit" on the last message) ---------------------

/** Each request has its own number, so asking for the same text twice still counts as a change. */
export const [composerRequest, setComposerRequest] = createSignal<{ text: string; n: number } | null>(null);
let requests = 0;
export function requestComposerText(text: string): void {
  setComposerRequest({ text, n: ++requests });
}

// ---- sessions sidebar and the "new session" dialog -----------------------------------------------

const SIDEBAR_PREF = "albiagent.sidebar";
const SIDEBAR_WIDTH_PREF = "albiagent.sidebar.width";

function readWidthPref(key: string, fallback: number, min: number, max: number): number {
  try {
    const raw = localStorage.getItem(key);
    if (!raw) return fallback;
    const n = Number(raw);
    return Number.isFinite(n) ? clampWidth(n, min, max) : fallback;
  } catch {
    return fallback;
  }
}

function writeWidthPref(key: string, value: number): void {
  try {
    localStorage.setItem(key, String(value));
  } catch {
    // Storage can be blocked; the layout just forgets custom widths on reload.
  }
}

const [sidebarWidthSignal, setSidebarWidthSignal] = createSignal(readWidthPref(SIDEBAR_WIDTH_PREF, 240, 200, 420));
export const sidebarWidth = sidebarWidthSignal;
export function setSidebarWidth(width: number): void {
  const clamped = clampWidth(width, 200, 420);
  setSidebarWidthSignal(clamped);
  writeWidthPref(SIDEBAR_WIDTH_PREF, clamped);
}

function readSidebarPref(): boolean | undefined {
  try {
    const raw = localStorage.getItem(SIDEBAR_PREF);
    return raw === "open" ? true : raw === "closed" ? false : undefined;
  } catch {
    return undefined;
  }
}

const [sidebar, setSidebar] = createSignal(readSidebarPref() ?? !isNarrow());
export const sidebarOpen = sidebar;
export function setSidebarOpen(value: boolean): void {
  setSidebar(value);
  try {
    localStorage.setItem(SIDEBAR_PREF, value ? "open" : "closed");
  } catch {
    // Storage can be blocked; the sidebar just forgets its state on reload.
  }
  if (value && narrow()) setOpen(false);
}

/** The "new session" dialog while it is open, and the project it is for, if any. */
export const [newSession, setNewSession] = createSignal<{ projectId?: string }>();

/** What the project dialog starts with: a project there is, by its `id`, or one to make, with sessions to put into it. */
export interface ProjectDraft {
  id?: string;
  name: string;
  folders: readonly string[];
  sessions?: string[];
}
export const [projectDraft, setProjectDraft] = createSignal<ProjectDraft>();

/** What the workspace dialog is open for: the first folders of a session, more of them, or Coding mode. */
export type WorkspaceTask = "attach" | "add" | "upgrade";
export const [workspaceTask, setWorkspaceTask] = createSignal<WorkspaceTask>();

// ---- model switcher (opened by `/model`) -------------------------------------------------------

export const [switcherOpen, setSwitcherOpen] = createSignal(false);

// ---- side pane ---------------------------------------------------------------------------------

export type PaneTab = "changes" | "files" | "timeline" | "context" | "activity";

const PREF = "albiagent.pane";
const PANE_WIDTH_PREF = "albiagent.pane.width";

function readPref(): { open?: boolean; wide?: boolean } {
  try {
    const raw = localStorage.getItem(PREF);
    const parsed: unknown = raw ? JSON.parse(raw) : null;
    return typeof parsed === "object" && parsed !== null ? (parsed as { open?: boolean; wide?: boolean }) : {};
  } catch {
    return {};
  }
}

function writePref(value: { open: boolean; wide: boolean }): void {
  try {
    localStorage.setItem(PREF, JSON.stringify(value));
  } catch {
    // Storage can be blocked; the pane just forgets its state on reload.
  }
}

const saved = readPref();
/** Open by default when there is room for it beside the conversation. */
const [open, setOpen] = createSignal(saved.open ?? (viewportWidth() === 0 || viewportWidth() >= 1100));
const [wide, setWide] = createSignal(saved.wide === true);

/** On a narrow screen the sidebar and the pane cover the conversation, so only one of them is open at a time. */
const narrow = isNarrow;

export const paneOpen = open;
export const paneWide = wide;
const [paneWidthSignal, setPaneWidthSignal] = createSignal(readWidthPref(PANE_WIDTH_PREF, 360, 280, 680));
export const paneWidth = paneWidthSignal;
export const [paneTab, setPaneTab] = createSignal<PaneTab>("changes");

export function setPaneOpen(value: boolean): void {
  setOpen(value);
  writePref({ open: value, wide: wide() });
  if (value && narrow()) setSidebarOpen(false);
}
export function setPaneWide(value: boolean): void {
  setWide(value);
  writePref({ open: open(), wide: value });
}
export function setPaneWidth(width: number): void {
  const clamped = clampWidth(width, 280, 680);
  setPaneWidthSignal(clamped);
  writeWidthPref(PANE_WIDTH_PREF, clamped);
  if (wide()) setPaneWide(false);
}
export function openPane(tab: PaneTab): void {
  setPaneTab(tab);
  setPaneOpen(true);
}
