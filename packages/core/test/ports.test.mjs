import assert from "node:assert/strict";
import net from "node:net";
import test from "node:test";
import { isFetchBlockedPort, listenOnFetchablePort } from "../dist/index.js";

/** Fails every request that gets as far as being sent, so that trying a port touches no network. */
const unsent = {
  dispatch(_options, handler) {
    const err = new Error("not sent");
    if (handler.onResponseError) handler.onResponseError({}, err);
    else handler.onError(err);
    return true;
  },
};

test("every port this Node's fetch refuses counts as blocked", async () => {
  const refused = [];
  for (let port = 1; port <= 65535; port++) {
    const why = await fetch(`http://127.0.0.1:${port}/`, { dispatcher: unsent }).catch((err) => err.cause?.message);
    if (why === "bad port") refused.push(port);
  }
  assert.ok(refused.includes(6000), "fetch does refuse some ports");
  assert.deepEqual(
    refused.filter((port) => !isFetchBlockedPort(port)),
    [],
  );
  assert.ok(!isFetchBlockedPort(0) && !isFetchBlockedPort(80) && !isFetchBlockedPort(8080));
});

/** Some of the blocked ports that nothing on this machine holds. */
async function freeBlockedPorts(count) {
  const found = [];
  for (const port of [6665, 6666, 6667, 6668, 6669, 6679, 6697, 10080]) {
    const probe = net.createServer();
    const free = await new Promise((resolve) => {
      probe.once("error", () => resolve(false));
      probe.listen(port, "127.0.0.1", () => resolve(true));
    });
    if (!free) continue;
    await new Promise((resolve) => probe.close(resolve));
    found.push(port);
    if (found.length === count) return found;
  }
  throw new Error("too many of the blocked ports tried are taken");
}

/** Makes the system answer "any free port" with `next()` for as long as it returns one. */
function offerPorts(t, next) {
  const listen = net.Server.prototype.listen;
  t.mock.method(net.Server.prototype, "listen", function (port, ...rest) {
    return listen.call(this, port === 0 ? (next() ?? 0) : port, ...rest);
  });
}

test("listenOnFetchablePort moves on while the system offers blocked ports", async (t) => {
  const blocked = await freeBlockedPorts(2);
  const offers = [...blocked];
  offerPorts(t, () => offers.shift());
  const server = net.createServer();
  const port = await listenOnFetchablePort(server, "127.0.0.1");
  t.after(() => server.close());
  assert.deepEqual(offers, [], "both blocked ports were offered");
  assert.ok(port > 0 && !isFetchBlockedPort(port), `got ${port}`);
  assert.equal(server.address().port, port);
  assert.equal(server.listenerCount("error"), 0, "no listener is left behind by the attempts");
});

test("listenOnFetchablePort gives up when the system offers nothing else", async (t) => {
  const [blocked] = await freeBlockedPorts(1);
  offerPorts(t, () => blocked);
  const server = net.createServer();
  await assert.rejects(listenOnFetchablePort(server, "127.0.0.1"), /only offered ports/);
  assert.equal(server.listening, false);
});
