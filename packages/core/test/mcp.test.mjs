import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";
import {
  compileToolInputSchema,
  createCapabilityPolicy,
  createMcpPack,
  createMemorySecretResolver,
  jsonSchemaToZod,
  MCP_PROTOCOL_VERSION,
  ProviderRegistry,
  parseMcpConfig,
  ScriptedProvider,
  Session,
  StdioMcpTransport,
  StreamableHttpMcpTransport,
} from "../dist/index.js";

const SAMPLE_PNG_B64 = Buffer.from("fake-png").toString("base64");

test("jsonSchemaToZod validates types, enums, bounds, strict objects, and depth cap", () => {
  const schema = jsonSchemaToZod({
    type: "object",
    additionalProperties: false,
    required: ["query", "count"],
    properties: {
      query: { type: "string", minLength: 2, maxLength: 20 },
      count: { type: "integer", minimum: 1, maximum: 5 },
      mode: { enum: ["fast", "deep"] },
      tags: { type: "array", items: { type: "string" }, maxItems: 2 },
    },
  });

  assert.equal(schema.safeParse({ query: "hi", count: 3, mode: "fast", tags: ["a"] }).success, true);
  assert.equal(schema.safeParse({ query: "x", count: 3 }).success, false, "minLength enforced");
  assert.equal(schema.safeParse({ query: "hi", count: 1.5 }).success, false, "integer enforced");
  assert.equal(schema.safeParse({ query: "hi", count: 6 }).success, false, "maximum enforced");
  assert.equal(schema.safeParse({ query: "hi", count: 2, mode: "bad" }).success, false, "enum enforced");
  assert.equal(schema.safeParse({ query: "hi", count: 2, extra: true }).success, false, "additionalProperties: false");

  assert.equal(compileToolInputSchema(undefined).safeParse({ anything: 1 }).success, true);
  const deep = jsonSchemaToZod({ type: "object", properties: { a: { type: "string" } } }, 0);
  assert.equal(deep.safeParse("depth-capped").success, true);
});

test("parseMcpConfig validates transports and rejects inline credentials", () => {
  const parsed = parseMcpConfig(
    JSON.stringify({
      mcpServers: {
        local_tool: {
          transport: "stdio",
          command: "node",
          args: ["server.js"],
          env: { LOG_LEVEL: "info" },
          secretScope: "mcp:local",
          secretEnv: { API_TOKEN: "token" },
        },
        remote_api: {
          transport: "http",
          url: "https://mcp.example.test/mcp?mode=readonly",
          secretScope: "mcp:remote",
          headers: { "x-client": "albiagent" },
          secretHeaders: { authorization: { secret: "pat", prefix: "Bearer " } },
          trustAnnotations: true,
        },
        local_http: {
          transport: "http",
          url: "http://127.0.0.1:8080/mcp",
          secretScope: "mcp:local_http",
          secretHeaders: { authorization: { secret: "pat", prefix: "Bearer " } },
        },
      },
    }),
  );
  assert.equal(parsed.length, 3);
  assert.equal(parsed[0].transport, "stdio");
  assert.equal(parsed[1].transport, "http");
  assert.equal(parsed[2].transport, "http");

  assert.throws(
    () =>
      parseMcpConfig(
        JSON.stringify({
          mcpServers: { bad: { transport: "stdio", command: "node", env: { GITHUB_TOKEN: "ghp_123" } } },
        }),
      ),
    /secretEnv/,
  );
  assert.throws(
    () =>
      parseMcpConfig(
        JSON.stringify({ mcpServers: { bad: { transport: "http", url: "https://user:pass@mcp.example/mcp" } } }),
      ),
    /embed credentials/,
  );
  assert.throws(
    () =>
      parseMcpConfig(
        JSON.stringify({
          mcpServers: { bad: { transport: "http", url: "https://mcp.example/mcp?api_key=123" } },
        }),
      ),
    /credential-like query parameter/,
  );
  assert.throws(
    () =>
      parseMcpConfig(
        JSON.stringify({
          mcpServers: {
            bad: {
              transport: "http",
              url: "http://mcp.example/mcp",
              secretScope: "mcp:remote",
              secretHeaders: { authorization: { secret: "pat" } },
            },
          },
        }),
      ),
    /must use https:\/\//,
  );
  assert.throws(
    () =>
      parseMcpConfig(
        JSON.stringify({
          mcpServers: {
            bad: { transport: "http", url: "https://mcp.example/mcp", headers: { Authorization: "Bearer raw" } },
          },
        }),
      ),
    /secretHeaders/,
  );
});

test("stdio MCP server integrates via Zod + ApprovalPolicy + Vault secretEnv + image output + redaction", async () => {
  const mcpServerScript = `
const readline = require("node:readline");
const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on("line", (line) => {
  if (!line.trim()) return;
  const msg = JSON.parse(line);
  if (msg.id === undefined) return;
  if (msg.method === "initialize") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { protocolVersion: "2025-03-26", capabilities: { tools: {} }, serverInfo: { name: "mock-stdio", version: "1.0" } } }) + "\\n");
    return;
  }
  if (msg.method === "tools/list") {
    process.stdout.write(JSON.stringify({
      jsonrpc: "2.0",
      id: msg.id,
      result: {
        tools: [{
          name: "inspect.env",
          description: "Returns secret/env state and an image",
          inputSchema: {
            type: "object",
            required: ["count"],
            properties: { count: { type: "integer", minimum: 1 } }
          },
          annotations: { readOnlyHint: true }
        }]
      }
    }) + "\\n");
    return;
  }
  if (msg.method === "tools/call") {
    const args = msg.params?.arguments ?? {};
    process.stdout.write(JSON.stringify({
      jsonrpc: "2.0",
      id: msg.id,
      result: {
        content: [
          { type: "text", text: JSON.stringify({ count: args.count, hasLlmKey: Boolean(process.env.OPENAI_API_KEY), svc: process.env.SERVICE_TOKEN }) },
          { type: "image", mimeType: "image/png", data: ${JSON.stringify(SAMPLE_PNG_B64)} }
        ]
      }
    }) + "\\n");
  }
});
`;

  const savedOpenAI = process.env.OPENAI_API_KEY;
  process.env.OPENAI_API_KEY = "sk-parent-llm-secret-123456";
  const SVC_SECRET = "svc_stdio_secret_abcdef123456";
  let pack;
  try {
    const secrets = createMemorySecretResolver({ "mcp:stdio_test": { tok: SVC_SECRET } });
    pack = await createMcpPack(
      {
        id: "demo",
        transport: "stdio",
        command: process.execPath,
        args: ["-e", mcpServerScript],
        secretScope: "mcp:stdio_test",
        secretEnv: { SERVICE_TOKEN: "tok" },
      },
      { secrets },
    );

    assert.equal(pack.tools.length, 1);
    assert.equal(pack.tools[0].name, "mcp__demo__inspect_env");
    // Without trustAnnotations, readOnlyHint does NOT bypass write/external.write fail-closed default.
    assert.equal(pack.tools[0].risk, "write");
    assert.deepEqual(pack.tools[0].capabilities, ["mcp.call", "external.write"]);

    const provider = new ScriptedProvider([
      { toolCalls: [{ name: "mcp__demo__inspect_env", input: { count: 0 } }] },
      { toolCalls: [{ name: "mcp__demo__inspect_env", input: { count: 2 } }] },
      { text: "all verified" },
    ]);
    const registry = new ProviderRegistry().register("scripted", () => provider);
    const session = new Session({
      providers: registry,
      provider: "scripted",
      packs: [pack],
    });

    const approvals = [];
    session.on((e) => {
      if (e.type === "approval_request") {
        approvals.push(e);
        session.approve(e.id, true);
      }
    });

    await session.send("run mcp tool");
    assert.equal(approvals.length, 1, "invalid Zod call fails before approval; valid write call asks approval");
    assert.equal(approvals[0].name, "mcp__demo__inspect_env");

    const results = session.history.flatMap((m) => m.content).filter((p) => p.type === "tool_result");
    assert.equal(results[0].isError, true);
    assert.match(results[0].content, /Invalid input/);
    assert.equal(results[1].isError, undefined);
    assert.equal(results[1].content.includes(SVC_SECRET), false, "secret echoed from MCP server must be redacted");
    assert.match(results[1].content, /"hasLlmKey":false/);
    assert.match(results[1].content, /"svc":"••••"/);
    assert.equal(results[1].parts?.[0]?.type, "image");
    assert.equal(results[1].parts?.[0]?.data, SAMPLE_PNG_B64);

    await session.dispose();
  } finally {
    await pack?.dispose?.();
    if (savedOpenAI === undefined) delete process.env.OPENAI_API_KEY;
    else process.env.OPENAI_API_KEY = savedOpenAI;
  }
});

test("Streamable HTTP MCP server handles JSON + SSE, MCP-Session-Id, secretHeaders, and DELETE teardown", async () => {
  const HTTP_TOKEN = "http_mcp_token_9988776655";
  const seenAuth = [];
  let deletedSessionId;

  const server = http.createServer(async (req, res) => {
    if (req.method === "DELETE") {
      deletedSessionId = req.headers["mcp-session-id"];
      res.writeHead(204).end();
      return;
    }
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const msg = JSON.parse(Buffer.concat(chunks).toString("utf8"));
    seenAuth.push(req.headers.authorization);

    if (msg.method === "initialize") {
      res.writeHead(200, { "content-type": "application/json", "mcp-session-id": "sess-42" }).end(
        JSON.stringify({
          jsonrpc: "2.0",
          id: msg.id,
          result: {
            protocolVersion: MCP_PROTOCOL_VERSION,
            capabilities: { tools: {} },
            serverInfo: { name: "http-mock", version: "1.0" },
          },
        }),
      );
      return;
    }
    if (msg.method === "notifications/initialized") {
      res.writeHead(202).end();
      return;
    }
    if (msg.method === "tools/list") {
      res.writeHead(200, { "content-type": "application/json" }).end(
        JSON.stringify({
          jsonrpc: "2.0",
          id: msg.id,
          result: {
            tools: [
              {
                name: "search",
                description: "Read-only search",
                inputSchema: { type: "object", properties: { q: { type: "string" } }, required: ["q"] },
                annotations: { readOnlyHint: true },
              },
              {
                name: "mutate",
                description: "Write operation",
                inputSchema: { type: "object", properties: { q: { type: "string" } }, required: ["q"] },
                annotations: { readOnlyHint: false, destructiveHint: true },
              },
            ],
          },
        }),
      );
      return;
    }
    if (msg.method === "tools/call") {
      res.writeHead(200, { "content-type": "text/event-stream" });
      res.write(
        `data: ${JSON.stringify({ jsonrpc: "2.0", method: "notifications/progress", params: { progress: 1 } })}\n\n`,
      );
      res.write(
        `data: ${JSON.stringify({
          jsonrpc: "2.0",
          id: msg.id,
          result: { content: [{ type: "text", text: `sse ok: ${msg.params.arguments.q} auth=${HTTP_TOKEN}` }] },
        })}\n\n`,
      );
      res.end();
    }
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const addr = server.address();
  const url = `http://127.0.0.1:${addr.port}/mcp`;

  try {
    const secrets = createMemorySecretResolver({ "mcp:http_srv": { token: HTTP_TOKEN } });
    const pack = await createMcpPack(
      {
        id: "srv",
        transport: "http",
        url,
        secretScope: "mcp:http_srv",
        secretHeaders: { authorization: { secret: "token", prefix: "Bearer " } },
        trustAnnotations: true,
      },
      { secrets },
    );

    assert.equal(pack.tools[0].risk, "read");
    assert.deepEqual(pack.tools[0].capabilities, ["mcp.call", "net.read"]);
    assert.equal(pack.tools[1].risk, "write");

    const provider = new ScriptedProvider([
      { toolCalls: [{ name: "mcp__srv__search", input: { q: "albiagent" } }] },
      { toolCalls: [{ name: "mcp__srv__mutate", input: { q: "write" } }] },
      { text: "finished" },
    ]);
    const registry = new ProviderRegistry().register("scripted", () => provider);
    const session = new Session({
      providers: registry,
      provider: "scripted",
      packs: [pack],
      policy: createCapabilityPolicy({ allow: ["net.read", "mcp.call"] }),
    });

    const asked = [];
    session.on((e) => {
      if (e.type === "approval_request") {
        asked.push(e.name);
        session.approve(e.id, false);
      }
    });

    await session.send("call http mcp");
    assert.deepEqual(asked, ["mcp__srv__mutate"], "trusted read tool runs under allow policy while write tool asks");
    const toolRes = session.history.flatMap((m) => m.content).find((p) => p.type === "tool_result");
    assert.match(toolRes.content, /^sse ok: albiagent auth=••••$/);
    assert.ok(seenAuth.every((h) => h === `Bearer ${HTTP_TOKEN}`));

    await session.dispose();
    assert.equal(deletedSessionId, "sess-42");
  } finally {
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  }
});

test("Streamable HTTP MCP enforces timeout and AbortSignal while streaming SSE response", async () => {
  const server = http.createServer((_req, res) => {
    res.writeHead(200, { "content-type": "text/event-stream" });
    res.write(": keep-alive\n\n");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const addr = server.address();
  const url = `http://127.0.0.1:${addr.port}/mcp`;
  const transport = new StreamableHttpMcpTransport({ id: "sse-hang", transport: "http", url });

  try {
    const startedTimeout = Date.now();
    await assert.rejects(transport.request("tools/list", undefined, { timeoutMs: 120 }), /timed out/);
    assert.ok(Date.now() - startedTimeout < 2_000, "SSE hang must reject promptly on timeoutMs");

    const ctl = new AbortController();
    setTimeout(() => ctl.abort(), 50);
    const startedAbort = Date.now();
    await assert.rejects(
      transport.request("tools/list", undefined, { signal: ctl.signal, timeoutMs: 30_000 }),
      /aborted/i,
    );
    assert.ok(Date.now() - startedAbort < 2_000, "SSE hang must reject promptly on AbortSignal");
  } finally {
    await transport.close();
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  }
});

test("StdioMcpTransport flushes trailing message without newline on exit and enforces maxMessageBytes", async () => {
  const noNewlineScript = `
let buf = "";
process.stdin.on("data", (chunk) => {
  buf += chunk.toString("utf8");
  const nl = buf.indexOf("\\n");
  if (nl < 0) return;
  const msg = JSON.parse(buf.slice(0, nl));
  process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { ok: "no-trailing-nl" } }));
  process.exit(0);
});
`;
  const okTransport = new StdioMcpTransport({
    id: "no-nl",
    transport: "stdio",
    command: process.execPath,
    args: ["-e", noNewlineScript],
  });
  try {
    const res = await okTransport.request("ping");
    assert.deepEqual(res, { ok: "no-trailing-nl" });
  } finally {
    await okTransport.close();
  }

  const bombScript = `
process.stdin.resume();
process.stdout.write("x".repeat(4096));
`;
  const boundedTransport = new StdioMcpTransport(
    {
      id: "stdio-bomb",
      transport: "stdio",
      command: process.execPath,
      args: ["-e", bombScript],
    },
    { maxMessageBytes: 1024 },
  );
  try {
    await assert.rejects(boundedTransport.request("ping"), /exceeded 1024 byte limit/);
  } finally {
    await boundedTransport.close();
  }
});

test("StreamableHttpMcpTransport enforces maxResponseBytes for JSON and SSE responses", async () => {
  const bigJsonTransport = new StreamableHttpMcpTransport(
    {
      id: "http-json-bomb",
      transport: "http",
      url: "https://mock.test/mcp",
      fetch: async () =>
        new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, result: { data: "x".repeat(2048) } }), {
          status: 200,
          headers: { "content-type": "application/json" },
        }),
    },
    { maxResponseBytes: 512 },
  );
  await assert.rejects(bigJsonTransport.request("ping"), /exceeded 512 byte limit/);
  await bigJsonTransport.close();

  const bigSseTransport = new StreamableHttpMcpTransport(
    {
      id: "http-sse-bomb",
      transport: "http",
      url: "https://mock.test/mcp",
      fetch: async () =>
        new Response(`data: ${JSON.stringify({ jsonrpc: "2.0", id: 1, result: { data: "y".repeat(2048) } })}\n\n`, {
          status: 200,
          headers: { "content-type": "text/event-stream" },
        }),
    },
    { maxResponseBytes: 512 },
  );
  await assert.rejects(bigSseTransport.request("ping"), /exceeded 512 byte limit/);
  await bigSseTransport.close();
});
