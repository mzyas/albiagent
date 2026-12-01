// What was typed in the message box, kept per session: switching to another session must not
// carry a half-written draft into the wrong conversation.

export interface ComposerMemory {
  text: string;
}

const memory = new Map<string, ComposerMemory>();

export function remember(session: string, value: ComposerMemory): void {
  if (value.text === "") memory.delete(session);
  else memory.set(session, { text: value.text });
}

export function recall(session: string | null): ComposerMemory {
  const found = session ? memory.get(session) : undefined;
  return found ? { text: found.text } : { text: "" };
}
