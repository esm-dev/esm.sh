import { initSync, transform } from "npm:@esm.sh/tsx@1.5.4";
import wasm from "npm:@esm.sh/tsx@1.5.4/pkg/tsx_bg.wasm" with { type: "bytes" };

initSync(wasm);
const [filename, , framework] = Deno.args;
const { code } = transform({
  filename: "/" + filename,
  lang: filename.endsWith(".mjs") ? "js" : undefined,
  code: await new Response(Deno.stdin.readable).text(),
  jsxImportSource: framework,
  sourceMap: "inline",
  dev: {
    hmr: { runtime: "/@hmr" },
    ...(framework === "preact" ? { prefresh: { runtime: "/@prefresh" } } : { refresh: { runtime: "/@refresh" } }),
  },
});
await new Blob(["1\n", code]).stream().pipeTo(Deno.stdout.writable);
