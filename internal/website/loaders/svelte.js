import { readFileSync } from "node:fs";
import { argv, stdout } from "node:process";
import { compile } from "svelte/compiler";

try {
  const [filename, mode] = argv.slice(2);
  const options = { filename, css: "injected" };
  if (mode === "--dev") Object.assign(options, { dev: true, hmr: true });
  const { js } = compile(readFileSync(0, "utf8"), options);
  if (options.dev) js.code += "\n//# sourceMappingURL=" + js.map.toUrl();
  stdout.write("1\n" + js.code);
} catch (err) {
  stdout.write("0\n" + err.message);
}
