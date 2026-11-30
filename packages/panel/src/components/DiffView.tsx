import { createMemo, Show } from "solid-js";
import { type DiffLine, parseDiff } from "../lib/diff.ts";
import { VirtualList } from "../ui/index.ts";

const SIGN = { add: "+", del: "−", ctx: " ", note: "" } as const;

type DiffRow = { readonly kind: "hunk"; readonly header: string } | { readonly kind: "line"; readonly line: DiffLine };

/** A file's unified diff: numbered lines in hunks, added and removed lines marked. Text nodes only. */
export function DiffView(props: { text: string; truncated?: boolean }) {
  const parsed = createMemo(() => parseDiff(props.text));
  const rows = createMemo<DiffRow[]>(() => {
    const out: DiffRow[] = [];
    for (const hunk of parsed().hunks) {
      out.push({ kind: "hunk", header: hunk.header });
      for (const line of hunk.lines) out.push({ kind: "line", line });
    }
    return out;
  });

  return (
    <div class="diff">
      <p class="diff-stats">
        <span class="plus">+{parsed().added}</span> <span class="minus">−{parsed().removed}</span>
        <Show when={parsed().notes.length > 0}>
          <span class="muted"> · {parsed().notes.join(" · ")}</span>
        </Show>
      </p>
      <Show when={parsed().binary}>
        <p class="muted">This is a binary file, so there is no text diff.</p>
      </Show>
      <Show when={rows().length > 0}>
        <div class="diff-scroll" style={{ height: `${Math.min(rows().length * 20 + 4, 560)}px` }}>
          <VirtualList items={rows()} estimateSize={20} overscan={24} innerClass="diff-inner">
            {(row) =>
              row.kind === "hunk" ? (
                <div class="hunk-head">{row.header}</div>
              ) : (
                <div class="dl" data-kind={row.line.kind}>
                  <span class="ln" aria-hidden="true">
                    {"oldNo" in row.line ? row.line.oldNo : ""}
                  </span>
                  <span class="ln" aria-hidden="true">
                    {"newNo" in row.line ? row.line.newNo : ""}
                  </span>
                  <span class="dt">
                    {SIGN[row.line.kind]}
                    {row.line.text}
                  </span>
                </div>
              )
            }
          </VirtualList>
        </div>
      </Show>
      <Show when={props.truncated}>
        <p class="muted">The diff is long; only the first part is shown.</p>
      </Show>
    </div>
  );
}
