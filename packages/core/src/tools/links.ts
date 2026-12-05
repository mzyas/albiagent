import { lstatSync, readlinkSync } from "node:fs";
import path from "node:path";

/** How many links resolving one path may follow, so that a cycle ends in an error. */
const MAX_LINK_HOPS = 40;

const parts = (p: string): string[] => p.split(path.sep === "\\" ? /[\\/]/ : "/");

/**
 * Where the absolute path `p` really leads, with every symbolic link and Windows junction on the way
 * followed. A part that does not exist yet is kept as written, which places a file that is about to be
 * created, and the target of a dangling link, where they would end up (`realpath` fails on both).
 */
export function followLinks(p: string): string {
  let resolved = path.parse(p).root;
  let rest = parts(p.slice(resolved.length));
  let hops = 0;
  while (rest.length > 0) {
    const part = rest.shift() as string;
    if (part === "" || part === ".") continue;
    if (part === "..") {
      resolved = path.dirname(resolved);
      continue;
    }
    const next = path.join(resolved, part);
    let isLink: boolean;
    try {
      isLink = lstatSync(next).isSymbolicLink();
    } catch (err) {
      const { code } = err as NodeJS.ErrnoException;
      if (code !== "ENOENT" && code !== "ENOTDIR") throw err;
      return path.join(next, ...rest);
    }
    if (!isLink) {
      resolved = next;
      continue;
    }
    if (++hops > MAX_LINK_HOPS) throw new Error(`too many levels of links: ${p}`);
    const dest = readlinkSync(next);
    const { root } = path.parse(dest);
    // A bare separator as the root (Windows) means the root of the link's own drive.
    if (path.isAbsolute(dest)) resolved = root.length > 1 ? root : path.parse(resolved).root;
    // Not normalized first: ".." after a link applies to where the link leads, not to its name.
    rest = [...parts(dest.slice(root.length)), ...rest];
  }
  return resolved;
}
