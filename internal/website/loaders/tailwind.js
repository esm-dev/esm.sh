import { Buffer } from "node:buffer";
import { readFileSync } from "node:fs";
import { argv } from "node:process";
import { compile } from "tailwindcss";
import index from "tailwindcss/index.css" with { type: "text" };
import theme from "tailwindcss/theme.css" with { type: "text" };
import preflight from "tailwindcss/preflight.css" with { type: "text" };
import utilities from "tailwindcss/utilities.css" with { type: "text" };

try {
 const { styles, candidates } = JSON.parse(readFileSync(0, "utf8"));
 const [filename, mode] = argv.slice(2);
 const isDev = mode === "--dev";
 const builtin = {index, theme, preflight, utilities};
 const base = (file) => file.slice(0, file.lastIndexOf("/") + 1);
 const compiler = await compile(styles[filename], {
   base: base(filename),
   from: isDev ? filename : undefined,
   loadStylesheet(id, from) {
     if (id === "tailwindcss" || id.startsWith("tailwindcss/") || from === "tailwindcss/") {
       const name = id === "tailwindcss" ? "index" : id.replace(/^(tailwindcss\/|\.\/)/, "").replace(/\.css$/, "");
       if (Object.hasOwn(builtin, name)) return {path: "tailwindcss/" + name, base: "tailwindcss/", content: builtin[name]};
     } else {
       const url = new URL(id, "https://website.local" + from);
       if (url.origin === "https://website.local" && Object.hasOwn(styles, url.pathname)) {
         return {path: url.pathname, base: base(url.pathname), content: styles[url.pathname]};
       }
     }
     throw new Error("Unknown stylesheet " + id);
   }
 });
 let css = compiler.build(candidates);
 if (isDev) {
   const { GenMapping, addSegment, setSourceContent, toEncodedMap } = await import("@jridgewell/gen-mapping");
   const { sources, mappings } = compiler.buildSourceMap();
   const map = new GenMapping();
   for (const source of sources) setSourceContent(map, source.url, source.content);
   for (const { generatedPosition: dest, originalPosition: src } of mappings) {
     if (src) addSegment(map, dest.line - 1, dest.column - 1, src.source.url, src.line - 1, src.column - 1);
     else addSegment(map, dest.line - 1, dest.column - 1);
   }
   css += "\n/*# sourceMappingURL=data:application/json;base64," + Buffer.from(JSON.stringify(toEncodedMap(map))).toString("base64") + " */";
 }
 console.log("1\n" + css);
} catch (e) {
 console.log("0\n" + e.message);
}
