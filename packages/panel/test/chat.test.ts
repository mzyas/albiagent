import assert from "node:assert/strict";
import test from "node:test";
import type { ServerEvent } from "../src/protocol.ts";
import { applyEvent, type ChatState, createChatState, lastUserText } from "../src/state/chat.ts";

const usage = { inputTokens: 10, outputTokens: 5 };

function feed(events: Partial<ServerEvent>[], state = createChatState()): ChatState {
  for (const ev of events) applyEvent(state, ev as ServerEvent);
  return state;
}

test("streamed text becomes one assistant message that is settled by assistant_end", () => {
  const s = feed([
    { type: "text_delta", text: "Hel" },
    { type: "text_delta", text: "lo" },
  ]);
  assert.deepEqual(s.items, [{ kind: "assistant", reasoning: "", text: "Hello", live: true }]);
  feed([{ type: "assistant_end", text: "Hello", usage, provider: "p", model: "m", stopReason: "end_turn" }], s);
  assert.deepEqual(s.items, [{ kind: "assistant", reasoning: "", text: "Hello", live: false }]);
  assert.deepEqual(s.usage, { input: 10, output: 5, cacheRead: 0 });
});

test("an assistant_end with no streamed deltas (replayed log) still shows its text", () => {
  const s = feed([{ type: "assistant_end", text: "From the log", usage, provider: "p", model: "m" }]);
  assert.equal(s.items.length, 1);
  assert.equal(s.items[0]?.kind === "assistant" && s.items[0].text, "From the log");
});

test("reasoning streams into the same message as the text", () => {
  const s = feed([
    { type: "reasoning_delta", text: "think" },
    { type: "text_delta", text: "answer" },
  ]);
  assert.deepEqual(s.items, [{ kind: "assistant", reasoning: "think", text: "answer", live: true }]);
});

test("request events leave the streaming answer whole (request_end comes before assistant_end)", () => {
  const s = feed([
    { type: "request_start", id: "r1", purpose: "step", step: 0, provider: "p", model: "m", at: 1 },
    { type: "text_delta", text: "Hello" },
    { type: "request_first_token", id: "r1", firstTokenMs: 2 },
    { type: "request_end", id: "r1", purpose: "step", step: 0, outcome: "ok", durationMs: 5 },
  ]);
  assert.deepEqual(s.items, [{ kind: "assistant", reasoning: "", text: "Hello", live: true }]);
  feed([{ type: "assistant_end", text: "Hello", usage, provider: "p", model: "m", stopReason: "end_turn" }], s);
  assert.equal(s.items.length, 1, "the answer is shown once");
});

test("an aborted turn does not leave a message streaming forever", () => {
  const s = feed([
    { type: "text_delta", text: "partial" },
    { type: "notice", text: "Aborted." },
    { type: "status", state: "idle" },
  ]);
  assert.equal(s.items[0]?.kind === "assistant" && s.items[0].live, false);
  // New output starts a new message instead of appending to the old one.
  feed([{ type: "text_delta", text: "next" }], s);
  assert.equal(s.items.filter((i) => i.kind === "assistant").length, 2);
});

test("an empty streaming placeholder is dropped when the turn ends without output", () => {
  const s = feed([
    { type: "text_delta", text: "" },
    { type: "status", state: "idle" },
  ]);
  assert.equal(s.items.length, 0);
});

test("consecutive read-only calls share one block; other calls stand alone", () => {
  const call = (id: string, risk: string) => ({ type: "tool_call", id, name: "t", input: {}, risk });
  const s = feed([call("1", "read"), call("2", "read"), call("3", "write"), call("4", "read")] as never);
  const blocks = s.items.map((i) => (i.kind === "tools" ? i.calls.map((c) => c.id).join(",") : i.kind));
  assert.deepEqual(blocks, ["1,2", "3", "4"]);
});

test("text between two read-only calls keeps them in separate blocks", () => {
  const call = (id: string) => ({ type: "tool_call", id, name: "t", input: {}, risk: "read" });
  const s = feed([call("1"), { type: "text_delta", text: "ok" }, call("2")] as never);
  assert.deepEqual(
    s.items.map((i) => i.kind),
    ["tools", "assistant", "tools"],
  );
});

test("tool results attach to their call, including inside a merged block", () => {
  const call = (id: string) => ({ type: "tool_call", id, name: "t", input: {}, risk: "read" });
  const s = feed([
    call("1"),
    call("2"),
    { type: "tool_result", id: "2", name: "t", content: "boom", isError: true },
    { type: "tool_result", id: "missing", name: "t", content: "ignored", isError: false },
  ] as never);
  const block = s.items[0];
  assert.ok(block?.kind === "tools");
  assert.equal(block.calls[0]?.result, undefined);
  assert.deepEqual(block.calls[1]?.result, { content: "boom", isError: true });
});

test("approvals are pending until resolved, and never duplicated", () => {
  const req = { type: "approval_request", id: "a", name: "run_command", input: { command: "ls" }, risk: "exec" };
  const s = feed([req, req] as never);
  assert.equal(s.pending.length, 1);
  feed([{ type: "approval_resolved", id: "a", allow: true }], s);
  assert.equal(s.pending.length, 0);
});

test("a snapshot rebuilds the whole view, including an unresolved approval that is also in the log", () => {
  const req = { type: "approval_request", id: "a", name: "write_file", input: {}, risk: "write" };
  const s = createChatState();
  s.items.push({ kind: "notice", text: "stale" });
  s.usage.input = 99;
  feed(
    [
      {
        type: "snapshot",
        log: [
          { type: "user", text: "hi", seq: 1 },
          { type: "assistant_end", text: "hello", usage, provider: "p", model: "m", stopReason: "end_turn", seq: 2 },
          { ...req, seq: 3 },
        ],
        live: { text: "typing", reasoning: "" },
        status: "running",
        provider: "anthropic",
        model: "claude",
        providers: ["anthropic", "openai"],
        pending: [req],
      },
    ] as never,
    s,
  );
  assert.deepEqual(
    s.items.map((i) => i.kind),
    ["user", "assistant", "assistant"],
  );
  assert.equal(s.items[2]?.kind === "assistant" && s.items[2].live, true);
  assert.equal(s.pending.length, 1);
  assert.equal(s.status, "running");
  assert.equal(s.provider, "anthropic");
  assert.deepEqual(s.providers, ["anthropic", "openai"]);
  assert.deepEqual(s.usage, { input: 10, output: 5, cacheRead: 0 });
  assert.equal(s.connected, true);
  assert.equal(s.ready, true);
});

test("provider_changed updates the active model and leaves a notice", () => {
  const s = feed([{ type: "provider_changed", provider: "openai", model: "gpt" }]);
  assert.equal(s.provider, "openai");
  assert.equal(s.model, "gpt");
  assert.deepEqual(s.items, [{ kind: "notice", text: "Switched to openai · gpt" }]);
});

test("secrets_changed is not a chat event", () => {
  assert.deepEqual(feed([{ type: "secrets_changed" }]), createChatState());
});

test("the snapshot carries the workspace, the loaded instructions and whether the last turn can be retried", () => {
  const s = feed([
    {
      type: "snapshot",
      log: [],
      live: null,
      pending: [],
      status: "idle",
      provider: "anthropic",
      model: "m",
      providers: ["anthropic"],
      cwd: "/work/project",
      instructions: [{ path: "AGENTS.md", bytes: 120, truncated: false }],
      canRetry: true,
    },
  ]);
  assert.equal(s.cwd, "/work/project");
  assert.deepEqual(s.instructions, [{ path: "AGENTS.md", bytes: 120, truncated: false }]);
  assert.equal(s.canRetry, true);
});

test("a turn that ends unanswered can be retried; starting one or finishing it cleanly cannot", () => {
  const s = feed([
    { type: "status", state: "running" },
    { type: "user", text: "hi" },
    { type: "error", message: "network down" },
    { type: "status", state: "idle", canRetry: true },
  ]);
  assert.equal(s.canRetry, true);
  feed([{ type: "status", state: "running" }], s);
  assert.equal(s.canRetry, false, "not while it runs");
  feed([{ type: "status", state: "idle", canRetry: false }], s);
  assert.equal(s.canRetry, false);
  feed([{ type: "status", state: "idle" }], s);
  assert.equal(s.canRetry, false, "an idle event that doesn't say so means no");
});

test("context is the size of the latest request, cached tokens included, and resets with a snapshot", () => {
  const s = feed([
    {
      type: "assistant_end",
      text: "a",
      usage: { inputTokens: 100, outputTokens: 5, cacheReadTokens: 400 },
      provider: "p",
      model: "m",
    },
    { type: "assistant_end", text: "b", usage: { inputTokens: 30, outputTokens: 5 }, provider: "p", model: "m" },
  ]);
  assert.equal(s.context, 30, "the latest request, not a sum");
  feed(
    [
      {
        type: "assistant_end",
        text: "c",
        usage: { inputTokens: 20, outputTokens: 1, cacheReadTokens: 80 },
        provider: "p",
        model: "m",
      },
    ],
    s,
  );
  assert.equal(s.context, 100);
  feed(
    [
      {
        type: "snapshot",
        log: [],
        live: null,
        pending: [],
        status: "idle",
        provider: "p",
        model: "m",
        providers: [],
        cwd: "",
        instructions: [],
        canRetry: false,
      },
    ],
    s,
  );
  assert.equal(s.context, 0);
});

test("lastUserText finds the most recent user message", () => {
  assert.equal(lastUserText([]), undefined);
  const s = feed([
    { type: "user", text: "first" },
    { type: "assistant_end", text: "ok", usage, provider: "p", model: "m" },
    { type: "user", text: "second" },
    { type: "notice", text: "n" },
  ]);
  assert.equal(lastUserText(s.items), "second");
});

test("tool_update accumulates into live tool state and clears when tool_result arrives", () => {
  const s = feed([
    { type: "tool_call", id: "c1", name: "run_command", input: { command: "echo hi" }, risk: "exec" },
    { type: "tool_update", id: "c1", name: "run_command", text: "line 1\n", status: "running", progress: 0.5 },
    { type: "tool_update", id: "c1", name: "run_command", text: "line 2\n", progress: 1 },
  ] as never);
  const block = s.items[0];
  assert.ok(block?.kind === "tools");
  assert.deepEqual(block.calls[0]?.live, { text: "line 1\nline 2\n", status: "running", progress: 1 });

  feed([{ type: "tool_result", id: "c1", name: "run_command", content: "exit 0", isError: false }], s);
  assert.equal(block.calls[0]?.live, undefined);
  assert.deepEqual(block.calls[0]?.result, { content: "exit 0", isError: false });
});

test("snapshot restores liveTools and queues, and queue_changed preserves streaming assistant bubble", () => {
  const s = feed([
    {
      type: "snapshot",
      log: [
        { type: "user", text: "run", seq: 1 },
        { type: "tool_call", id: "t1", name: "run_command", input: {}, risk: "exec", seq: 2 },
      ],
      live: { text: "still ", reasoning: "" },
      liveTools: [{ id: "t1", name: "run_command", text: "partial", status: "step 1", progress: 0.4 }],
      queues: {
        steer: [{ id: "q1", kind: "steer", text: "stop that", at: 1 }],
        followUp: [{ id: "q2", kind: "follow_up", text: "next task", at: 2 }],
      },
      pending: [],
      status: "running",
      provider: "p",
      model: "m",
      providers: ["p"],
    },
  ] as never);

  const block = s.items[1];
  assert.ok(block?.kind === "tools");
  assert.deepEqual(block.calls[0]?.live, { text: "partial", status: "step 1", progress: 0.4 });
  assert.equal(s.queues.steer[0]?.text, "stop that");
  assert.equal(s.queues.followUp[0]?.text, "next task");

  feed(
    [
      {
        type: "queue_changed",
        steer: [{ id: "q1", kind: "steer", text: "stop that", at: 1 }],
        followUp: [],
      },
      { type: "text_delta", text: "working" },
    ] as never,
    s,
  );

  const last = s.items.at(-1);
  assert.equal(last?.kind, "assistant");
  assert.equal(last?.kind === "assistant" && last.text, "still working");
  assert.equal(last?.kind === "assistant" && last.live, true);
  assert.equal(s.queues.followUp.length, 0);
});

test("history_reset replaces chat items and resets usage and context from snapshot", () => {
  const s = feed([
    { type: "user", text: "old question" },
    {
      type: "assistant_end",
      text: "old answer",
      usage: { inputTokens: 500, outputTokens: 20 },
      provider: "p",
      model: "m",
    },
  ]);
  assert.equal(s.context, 500);
  assert.equal(s.usage.input, 500);

  feed(
    [
      {
        type: "history_reset",
        reason: "compacted",
        snapshot: {
          log: [{ type: "notice", text: "Compacted 2 earlier message(s).", seq: 3 }],
          live: null,
          pending: [],
          status: "idle",
          provider: "p",
          model: "m",
          providers: ["p"],
          cwd: "",
          instructions: [],
          canRetry: false,
        },
      },
    ] as never,
    s,
  );

  assert.deepEqual(s.items, [{ kind: "notice", text: "Compacted 2 earlier message(s)." }]);
  assert.equal(s.context, 0);
  assert.equal(s.usage.input, 0);
  assert.equal(s.canRetry, false);
});

test("a compaction zeroes the context meter but keeps the totals; other resets do not", () => {
  // A snapshot whose log still holds a reply that was sent with the whole conversation, as a compaction's kept
  // messages do.
  const snapshot = {
    log: [
      { type: "user", text: "kept question", seq: 1 },
      {
        type: "assistant_end",
        text: "kept answer",
        usage: { inputTokens: 90_000, outputTokens: 40 },
        provider: "p",
        model: "m",
        seq: 2,
      },
    ],
    live: null,
    pending: [],
    status: "idle",
    provider: "p",
    model: "m",
    providers: ["p"],
    cwd: "",
    instructions: [],
    canRetry: false,
  };
  for (const [reason, wantContext] of [
    ["compacted", 0],
    ["branched", 90_000],
    ["cleared", 90_000],
  ] as const) {
    const s = feed([{ type: "history_reset", reason, snapshot }] as never);
    assert.equal(s.context, wantContext, reason);
    assert.equal(s.usage.input, 90_000, `${reason}: the totals come from the replayed replies`);
  }
  // The next reply sets the meter again.
  const s = feed([{ type: "history_reset", reason: "compacted", snapshot }] as never);
  feed(
    [
      {
        type: "assistant_end",
        text: "next",
        usage: { inputTokens: 4_000, outputTokens: 10 },
        provider: "p",
        model: "m",
      },
    ],
    s,
  );
  assert.equal(s.context, 4_000);
});

test("task_start, task_update, task_end, and snapshot.tasks track background tasks without cutting off streaming replies", () => {
  const s = feed([
    { type: "text_delta", text: "Streaming reply " },
    {
      type: "task_start",
      task: { id: "bg1", kind: "subagent", label: "audit", status: "running", startedAt: 1, model: "m-fast" },
    },
    { type: "task_update", id: "bg1", progress: "reading files" },
    { type: "text_delta", text: "continues" },
  ] as never);

  const last = s.items.at(-1);
  assert.equal(last?.kind, "assistant");
  assert.equal(last?.kind === "assistant" && last.text, "Streaming reply continues");
  assert.equal(last?.kind === "assistant" && last.live, true);
  assert.equal(s.tasks.length, 1);
  assert.equal(s.tasks[0]?.progress, "reading files");

  feed(
    [
      {
        type: "task_end",
        task: {
          id: "bg1",
          kind: "subagent",
          label: "audit",
          status: "completed",
          startedAt: 1,
          endedAt: 5,
          output: "done",
        },
      },
    ] as never,
    s,
  );
  assert.equal(s.tasks[0]?.status, "completed");
  assert.equal(s.tasks[0]?.output, "done");

  feed(
    [
      {
        type: "snapshot",
        log: [],
        live: null,
        pending: [],
        tasks: [{ id: "bg2", kind: "background", label: "sync", status: "running", startedAt: 10 }],
        skills: [{ name: "audit", description: "Audit code", source: "workspace", bytes: 42 }],
        status: "running",
        provider: "p",
        model: "m",
        providers: ["p"],
      },
    ] as never,
    s,
  );
  assert.equal(s.tasks.length, 1);
  assert.equal(s.tasks[0]?.id, "bg2");
  assert.deepEqual(s.skills, [{ name: "audit", description: "Audit code", source: "workspace", bytes: 42 }]);
});

test("snapshot and workspace_changed track workspaceMode, cwd, instructions, and skills", () => {
  const s = feed([
    {
      type: "snapshot",
      log: [],
      live: null,
      pending: [],
      cwd: "",
      instructions: [],
      skills: [],
      status: "idle",
      provider: "p",
      model: "m",
      providers: ["p"],
    },
  ] as never);
  assert.equal(s.cwd, "");
  assert.equal(s.workspaceMode, "none");

  feed(
    [
      {
        type: "workspace_changed",
        cwd: "/work/notes",
        roots: [{ name: "notes", path: "/work/notes" }],
        workspaceMode: "general",
        instructions: [{ path: "/work/notes/AGENTS.md", scope: "directory", bytes: 128 }],
        skills: [{ name: "notes-helper", description: "Summarize notes", source: "workspace", bytes: 64 }],
      },
    ] as never,
    s,
  );
  assert.equal(s.cwd, "/work/notes");
  assert.equal(s.workspaceMode, "general");
  assert.equal(s.instructions.length, 1);
  assert.equal(s.instructions[0]?.path, "/work/notes/AGENTS.md");
  assert.equal(s.skills.length, 1);
  assert.equal(s.skills[0]?.name, "notes-helper");

  feed(
    [
      {
        type: "workspace_changed",
        cwd: "/work/notes",
        roots: [{ name: "notes", path: "/work/notes" }],
        workspaceMode: "coding",
        instructions: [{ path: "/work/notes/AGENTS.md", scope: "directory", bytes: 128 }],
        skills: [{ name: "notes-helper", description: "Summarize notes", source: "workspace", bytes: 64 }],
      },
    ] as never,
    s,
  );
  assert.equal(s.workspaceMode, "coding");
  assert.deepEqual(
    s.items.map((item) => item.kind === "notice" && item.text),
    ["Attached workspace: /work/notes (general)", "Enabled Coding mode in /work/notes"],
  );

  const explicit = feed([
    {
      type: "snapshot",
      log: [],
      live: null,
      pending: [],
      cwd: "/work/app",
      workspaceMode: "general",
      status: "idle",
      provider: "p",
      model: "m",
      providers: ["p"],
    },
  ] as never);
  assert.equal(explicit.workspaceMode, "general");
});

test("a session's folders come with the snapshot and when they are attached, and the notice names each", () => {
  const roots = [
    { name: "api", path: "/work/api" },
    { name: "site", path: "/work/web" },
  ];
  const attached = { type: "workspace_changed", cwd: "/work/api", roots, workspaceMode: "general", instructions: [] };
  const s = feed([attached, { ...attached, workspaceMode: "coding" }] as never);
  assert.deepEqual(s.roots, roots);
  assert.deepEqual(
    s.items.map((item) => item.kind === "notice" && item.text),
    ["Attached workspace: /work/api, /work/web (general)", "Enabled Coding mode in /work/api, /work/web"],
  );
  const more = [...roots, { name: "docs", path: "/work/docs" }];
  feed([{ ...attached, roots: more, workspaceMode: "coding" }] as never, s);
  assert.deepEqual(s.roots, more);
  assert.deepEqual(s.items.at(-1), {
    kind: "notice",
    text: "Added to the workspace: /work/docs (coding). Paths now start with api, site, docs.",
  });
  const snapshot = { type: "snapshot", log: [], live: null, pending: [], providers: [], cwd: "/work/api", roots };
  assert.deepEqual(feed([snapshot] as never).roots, roots);
});

test("user/assistant nodeId, kind=insert, and queue_changed.insert preserve deep equality on legacy events", () => {
  const s = feed([
    {
      type: "snapshot",
      log: [
        { type: "user", text: "first", nodeId: "n1", seq: 1 },
        {
          type: "assistant_end",
          text: "reply",
          nodeId: "n2",
          usage,
          provider: "p",
          model: "m",
          stopReason: "end_turn",
          seq: 2,
        },
        { type: "user", text: "inserted note", nodeId: "n3", kind: "insert", source: "user", seq: 3 },
      ],
      live: null,
      queues: {
        steer: [],
        insert: [{ id: "q_i1", kind: "insert", text: "queued insert", at: 4, source: "plugin:test" }],
        followUp: [],
      },
      pending: [],
      status: "running",
      provider: "p",
      model: "m",
      providers: ["p"],
    },
  ] as never);

  assert.equal(s.items[0]?.kind === "user" && s.items[0].nodeId, "n1");
  assert.equal(s.items[1]?.kind === "assistant" && s.items[1].nodeId, "n2");
  assert.deepEqual(s.items[2], {
    kind: "user",
    text: "inserted note",
    nodeId: "n3",
    insertKind: "insert",
    source: "user",
  });
  assert.deepEqual(s.queues.insert, [
    { id: "q_i1", kind: "insert", text: "queued insert", at: 4, source: "plugin:test" },
  ]);

  feed(
    [
      {
        type: "queue_changed",
        steer: [],
        insert: [],
        followUp: [{ id: "q_f1", kind: "follow_up", text: "later", at: 5 }],
      },
    ] as never,
    s,
  );
  assert.equal(s.queues.insert.length, 0);
  assert.equal(s.queues.followUp.length, 1);
});
