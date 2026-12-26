// The projects the server keeps: named sets of folders with the sessions that belong together. Which there are, and which
// session is in which, comes with the session list (see sessions.ts); this is what changes them.
import { api } from "../api.ts";
import { errorMessage } from "../lib/format.ts";
import type { ProjectBody, ProjectInfo, ProjectResponse } from "../protocol.ts";
import { loadSessions, sessions, setSessionError } from "./sessions.ts";

/** Undefined where there is nothing to do with projects: the server keeps none, or its list is not here yet. */
export function projects(): readonly ProjectInfo[] | undefined {
  const list = sessions();
  return list?.canCreate ? (list.projects ?? undefined) : undefined;
}

export const projectById = (id: string | undefined): ProjectInfo | undefined => projects()?.find((p) => p.id === id);

/** What did not work out for some of the sessions is shown where the sessions are: the change itself was made. */
async function changed(warnings: readonly string[] = []): Promise<void> {
  await loadSessions();
  if (warnings.length > 0) setSessionError(warnings.join("\n"));
}

/** Changes the project with `id`, or makes one without. Resolves to the reason when it can't. */
export async function saveProject(id: string | undefined, body: ProjectBody): Promise<string | null> {
  setSessionError("");
  try {
    const path = id === undefined ? "/projects" : `/projects/${encodeURIComponent(id)}`;
    const { warnings } = await api<ProjectResponse>(path, body);
    void changed(warnings);
    return null;
  } catch (err) {
    return errorMessage(err);
  }
}

/** Removes a project. Its sessions and folders stay. Resolves to the reason when it can't. */
export async function removeProject(id: string): Promise<string | null> {
  setSessionError("");
  try {
    await api(`/projects/${encodeURIComponent(id)}`, undefined, "DELETE");
    void changed();
    return null;
  } catch (err) {
    return errorMessage(err);
  }
}

/** Puts a session into a project, or takes it out of the one it is in with null. */
export async function moveSession(sessionId: string, projectId: string | null): Promise<void> {
  setSessionError("");
  try {
    const { warnings } = await api<{ warnings: string[] }>(`/sessions/${encodeURIComponent(sessionId)}/project`, {
      projectId,
    });
    await changed(warnings);
  } catch (err) {
    setSessionError(errorMessage(err));
  }
}
