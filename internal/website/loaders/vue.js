import * as vueCompilerSFC from "@vue/compiler-sfc";
import { transform } from "@esm.sh/vue-compiler";
const { stdin, stdout } = Deno;
const write = async data => {
  // [warning] stdout.write may write only a part of the buffer
  for (let buf = new TextEncoder().encode(data); buf.length > 0;) buf = buf.subarray(await stdout.write(buf));
};
try {
  let sourceCode = "";
  for await (const text of stdin.readable.pipeThrough(new TextDecoderStream())) {
    sourceCode += text;
  }
  const isDev = Deno.args[1] === "--dev";
  const filename = Deno.args[0];
  let { lang, code, map } = await transform(filename, sourceCode, { isDev, devRuntime: "/@vdr", imports: { "@vue/compiler-sfc": vueCompilerSFC } });
  if (isDev) {
    code = 'import.meta.hot = (await import("/@hmr")).default(import.meta.url);\n' + code;
    if (map) {
      map.sources = map.sources.map(source => source === filename ? filename.split("/").pop() : source);
      map.mappings = ";" + map.mappings;
      code += "\n//# sourceMappingURL=data:application/json;base64," + new TextEncoder().encode(JSON.stringify(map)).toBase64();
    }
  }
  await write((lang === "ts" ? '2' : '1') + '\n' + code);
} catch (err) {
  await write("0\n" + err.message);
}
