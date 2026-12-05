import { compile } from "tailwindcss";
import index from "tailwindcss/index.css" with { type: "text" };
import theme from "tailwindcss/theme.css" with { type: "text" };
import preflight from "tailwindcss/preflight.css" with { type: "text" };
import utilities from "tailwindcss/utilities.css" with { type: "text" };

try {
 const { styles, candidates } = await new Response(Deno.stdin.readable).json();
 const filename = Deno.args[0];
 const builtin = {index, theme, preflight, utilities};
 const base = (file) => file.slice(0, file.lastIndexOf("/") + 1);
 const compiler = await compile(styles[filename], {
   base: base(filename),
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
 console.log("1\n" + compiler.build(candidates));
} catch (e) {
 console.log("0\n" + e.message);
}
