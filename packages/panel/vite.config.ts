import { defineConfig, type Plugin } from "vite";
import { viteSingleFile } from "vite-plugin-singlefile";
import solid from "vite-plugin-solid";
import { generateTokensCss } from "./src/ui/tokens/css.ts";

const TOKENS_VIRTUAL_ID = "virtual:albiagent-tokens.css";
const TOKENS_RESOLVED_ID = `\0${TOKENS_VIRTUAL_ID}`;

function albiagentTokensPlugin(): Plugin {
  return {
    name: "albiagent-tokens",
    resolveId(id) {
      if (id === TOKENS_VIRTUAL_ID) return TOKENS_RESOLVED_ID;
      return undefined;
    },
    load(id) {
      if (id === TOKENS_RESOLVED_ID) return generateTokensCss();
      return undefined;
    },
  };
}

// The server authenticates every request, and a <script src> cannot send the token header, so the
// whole panel is inlined into one index.html instead of being served as separate assets.
export default defineConfig({
  plugins: [albiagentTokensPlugin(), solid(), viteSingleFile()],
  build: { target: "es2022", outDir: "dist", emptyOutDir: true },
});
