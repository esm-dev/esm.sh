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
  const { lang, code } = await transform(Deno.args[0], sourceCode, { imports: { "@vue/compiler-sfc": vueCompilerSFC } });
  await write((lang === "ts" ? '2' : '1') + '\n' + code);
} catch (err) {
  await write("0\n" + err.message);
}
