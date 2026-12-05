import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";
import {
  AnthropicProvider,
  GoogleProvider,
  listenOnFetchablePort,
  OpenAIProvider,
  OpenAIResponsesProvider,
  StreamableHttpMcpTransport,
} from "../dist/index.js";

const KEY = "redirect-test-key-0123456789";

async function serve(handler) {
  const server = http.createServer((req, res) => {
    let body = "";
    req.setEncoding("utf8");
    req.on("data", (chunk) => {
      body += chunk;
    });
    req.on("end", () => handler(req, res, body));
  });
  await listenOnFetchablePort(server, "127.0.0.1");
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    close: () => {
      server.closeAllConnections();
      return new Promise((resolve) => server.close(resolve));
    },
  };
}

const adapters = {
  anthropic: (baseURL) => new AnthropicProvider({ baseURL, apiKey: KEY }),
  openai: (baseURL) => new OpenAIProvider({ baseURL, apiKey: KEY }),
  responses: (baseURL) => new OpenAIResponsesProvider({ baseURL, apiKey: KEY }),
  google: (baseURL) => new GoogleProvider({ baseURL, apiKey: KEY }),
};

const turn = {
  model: "m",
  system: "",
  tools: [],
  messages: [{ role: "user", content: [{ type: "text", text: "private prompt" }] }],
};

for (const [name, adapter] of Object.entries(adapters)) {
  test(`${name} follows redirects only within the origin`, async () => {
    let leaked = 0;
    const elsewhere = await serve((_req, res) => {
      leaked++;
      res.writeHead(418).end();
    });
    try {
      // Another port on the same host is another origin.
      for (const status of [307, 302]) {
        const away = await serve((_req, res) => res.writeHead(status, { location: `${elsewhere.url}/steal` }).end());
        try {
          await assert.rejects(
            adapter(away.url).runTurn(turn, () => {}),
            /another origin/,
          );
        } finally {
          await away.close();
        }
        assert.equal(leaked, 0, `a ${status} reached the other origin`);
      }

      let followed;
      const same = await serve((req, res, body) => {
        if (!req.url.startsWith("/moved")) return res.writeHead(307, { location: "/moved" }).end();
        followed = { method: req.method, body };
        res.writeHead(418).end();
      });
      try {
        await assert.rejects(adapter(same.url).runTurn(turn, () => {}));
      } finally {
        await same.close();
      }
      assert.equal(followed?.method, "POST", "a redirect within the origin is followed");
      assert.match(followed.body, /private prompt/);
    } finally {
      await elsewhere.close();
    }
  });
}

test("MCP headers are not redirected to another origin", async () => {
  let leaked = 0;
  const elsewhere = await serve((_req, res) => {
    leaked++;
    res.writeHead(418).end();
  });
  const away = await serve((_req, res) => res.writeHead(307, { location: `${elsewhere.url}/steal` }).end());
  const transport = new StreamableHttpMcpTransport({
    id: "away",
    transport: "http",
    url: away.url,
    headers: { "x-api-token": "mcp-token-0123456789" },
  });
  try {
    await assert.rejects(transport.request("tools/list"), /another origin/);
    await assert.rejects(transport.notify("notifications/initialized"), /another origin/);
    assert.equal(leaked, 0);
  } finally {
    await transport.close();
    await away.close();
    await elsewhere.close();
  }
});

test("a 303 within the origin is followed as a GET without the body", async () => {
  let followed;
  const server = await serve((req, res, body) => {
    if (req.url !== "/moved") return res.writeHead(303, { location: "/moved" }).end();
    followed = { method: req.method, body, type: req.headers["content-type"] };
    res.writeHead(418).end();
  });
  const transport = new StreamableHttpMcpTransport({ id: "see-other", transport: "http", url: server.url });
  try {
    await assert.rejects(transport.request("tools/list"), /418/);
    assert.deepEqual(followed, { method: "GET", body: "", type: undefined });
  } finally {
    await transport.close();
    await server.close();
  }
});
