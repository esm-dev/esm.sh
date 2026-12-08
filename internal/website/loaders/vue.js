import { Buffer } from "node:buffer";
import { readFileSync } from "node:fs";
import { argv, stdout } from "node:process";
import * as vueCompilerSFC from "@vue/compiler-sfc";
import { transform } from "@esm.sh/vue-compiler";

try {
  const [filename, mode] = argv.slice(2);
  const isDev = mode === "--dev";
  let { lang, code, map } = await transform(filename, readFileSync(0, "utf8"), { isDev, devRuntime: "/@vdr", imports: { "@vue/compiler-sfc": vueCompilerSFC } });
  if (isDev && map) {
    map.sources = map.sources.map(source => source === filename ? filename.split("/").pop() : source);
    code += "\n//# sourceMappingURL=data:application/json;base64," + Buffer.from(JSON.stringify(map)).toString("base64");
  }
  stdout.write((lang === "ts" ? "2\n" : "1\n") + code);
} catch (err) {
  stdout.write("0\n" + err.message);
}
