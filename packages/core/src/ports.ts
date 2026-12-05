import type { AddressInfo, Server } from "node:net";

/**
 * The "bad ports" of the Fetch standard (https://fetch.spec.whatwg.org/#port-blocking): fetch and
 * browsers refuse to connect to them, whatever listens there. The Go runtime has the same list.
 */
const FETCH_BLOCKED_PORTS: ReadonlySet<number> = new Set([
  1, 7, 9, 11, 13, 15, 17, 19, 20, 21, 22, 23, 25, 37, 42, 43, 53, 69, 77, 79, 87, 95, 101, 102, 103, 104, 109, 110,
  111, 113, 115, 117, 119, 123, 135, 137, 139, 143, 161, 179, 389, 427, 465, 512, 513, 514, 515, 526, 530, 531, 532,
  540, 548, 554, 556, 563, 587, 601, 636, 989, 990, 993, 995, 1719, 1720, 1723, 2049, 3659, 4045, 4190, 5060, 5061,
  6000, 6566, 6665, 6666, 6667, 6668, 6669, 6679, 6697, 10080,
]);

/** How many ports in a row the system may offer that turn out to be blocked. */
const LISTEN_ATTEMPTS = 20;

export function isFetchBlockedPort(port: number): boolean {
  return FETCH_BLOCKED_PORTS.has(port);
}

/**
 * Listens on a free port of the system's choosing, but never on one fetch and browsers refuse: where
 * the range of ephemeral ports starts low (it can on Windows), the system offers those too.
 */
export async function listenOnFetchablePort(server: Server, host: string): Promise<number> {
  for (let attempt = 0; attempt < LISTEN_ATTEMPTS; attempt++) {
    await new Promise<void>((resolve, reject) => {
      server.once("error", reject);
      server.listen(0, host, () => {
        server.off("error", reject);
        resolve();
      });
    });
    const { port } = server.address() as AddressInfo;
    if (!isFetchBlockedPort(port)) return port;
    await new Promise((resolve) => server.close(resolve));
  }
  throw new Error("The system only offered ports that fetch and browsers refuse.");
}
