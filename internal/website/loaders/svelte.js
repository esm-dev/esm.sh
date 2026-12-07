import { compile } from "svelte/compiler";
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
  const { js } = compile(sourceCode, { filename: Deno.args[0], css: "injected" });
  const map = Deno.args[1] === "--dev" ? "\n//# sourceMappingURL=" + js.map.toUrl() : "";
  await write("1\n" + js.code + map);
} catch (err) {
  await write("0\n" + err.message);
}
