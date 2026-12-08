import { readFileSync } from "node:fs";
import { argv, stdout } from "node:process";
import { initSync, transform } from "@esm.sh/tsx";
import wasm from "@esm.sh/tsx/pkg/tsx_bg.wasm" with { type: "bytes" };

initSync(wasm);
const [filename, , framework] = argv.slice(2);
const { code } = transform({
  filename: "/" + filename,
  lang: filename.endsWith(".mjs") ? "js" : undefined,
  code: readFileSync(0),
  jsxImportSource: framework,
  sourceMap: "inline",
  dev: {
    hmr: { runtime: "/@hmr" },
    ...(framework === "preact" ? { prefresh: { runtime: "/@prefresh" } } : { refresh: { runtime: "/@refresh" } }),
  },
});
stdout.write("1\n");
stdout.write(code);
