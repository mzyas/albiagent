// Packing hooks for @albiagent/cli.
//   copy  (prepack):  put the built panel, a single index.html, into ./panel so the tarball carries it.
//   clean (postpack): remove that copy again, so a stale one never shadows the repo's own panel build.
import { cp, mkdir, rm, stat } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";

const target = fileURLToPath(new URL("../panel/", import.meta.url));
const source = fileURLToPath(new URL("../../panel/dist/index.html", import.meta.url));

const mode = process.argv[2];

if (mode === "copy") {
  try {
    await stat(source);
  } catch {
    console.error("bundle-panel: packages/panel/dist/index.html is missing; build @albiagent/panel first");
    process.exit(1);
  }
  await rm(target, { recursive: true, force: true });
  await mkdir(target, { recursive: true });
  await cp(source, path.join(target, "index.html"));
} else if (mode === "clean") {
  await rm(target, { recursive: true, force: true });
} else {
  console.error("usage: bundle-panel.mjs copy|clean");
  process.exit(2);
}
