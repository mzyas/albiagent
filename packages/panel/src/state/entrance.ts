// Which items of the conversation slide in: the ones that arrive while the page watches, each of them once. The
// list is virtual, so a row is created again whenever it scrolls back into view, and a snapshot (the history, a
// reconnect, a compaction) replaces every item at once.
//
// Items are told apart by identity: pass the plain object, not a store proxy (`unwrap` from solid-js/store).

const seen = new WeakSet<object>();

/** These items are history: they do not slide in. */
export function markHistory(items: readonly object[]): void {
  for (const it of items) seen.add(it);
}

/** Whether `item` slides in now. True the first time it is asked about an item that is not history. */
export function takeEntrance(item: object): boolean {
  if (seen.has(item)) return false;
  seen.add(item);
  return true;
}
