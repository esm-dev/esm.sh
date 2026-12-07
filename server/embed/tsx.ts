/*! 🚀 esm.sh/tsx
 *
 * Add `<script type="module" src="https://esm.sh/tsx"></script>` to support TSX syntax in browser without build step.
 *
 */

const d = document;
const enc = new TextEncoder();
const dec = new TextDecoder();
const stringify = JSON.stringify;
const loaders = new Set(["jsx", "ts", "tsx", "babel"]);
const hostname = location.hostname;

function run() {
  let tsxScripts: { el: HTMLElement; lang: string; code: string }[] = [];
  let jsxImportSource: string | undefined;
  let tsx: Promise<{ transform: (options: Record<string, unknown>) => { code: Uint8Array } }>;

  // lookup import map and tsx scripts
  d.querySelectorAll("script").forEach((el) => {
    const { type, textContent: code } = el;
    if (!code?.trim()) return;
    if (type === "importmap" && !jsxImportSource) {
      const imports = Object.keys(JSON.parse(code)?.imports ?? {});
      const runtime = imports.find((key) => key.endsWith("/jsx-runtime"));
      jsxImportSource = runtime?.slice(0, -"/jsx-runtime".length) ??
        ["react", "preact", "solid-js", "mono-jsx/dom", "mono-jsx", "vue"].find((pkg) => imports.includes(pkg + "/"));
    } else if (type.startsWith("text/")) {
      const lang = type.slice(5);
      if (loaders.has(lang)) {
        if (code.length > 128 * 1024) {
          throw new Error("[esm.sh/tsx] reach 128KB limit");
        }
        tsxScripts.push({ el, lang: lang === "babel" ? "tsx" : lang, code });
      }
    }
  });

  // transform and insert tsx scripts
  tsxScripts.forEach(async ({ el, lang, code }, idx) => {
    const target = "$TARGET"; // `$TARGET` is injected at build time
    const buffer = new Uint8Array(
      await crypto.subtle.digest(
        "SHA-1",
        enc.encode([lang, code, target, "", jsxImportSource ?? "", "", "true", ""].map((v) => enc.encode(v).length + ":" + v).join("")),
      ),
    );
    const hash = [...buffer].map((b) => b.toString(16).padStart(2, "0")).join("");
    const cacheKey = "esm.sh/tsx." + idx;
    const hashCacheKey = cacheKey + ".hash";
    const script = d.createElement("script");
    let js: string | null | undefined;
    try {
      const l = localStorage;
      js = l.getItem(cacheKey);
      if (js && l.getItem(hashCacheKey) !== hash) {
        js = null;
      }
    } catch {
      // localStorage is disallowed
    }
    if (!js) {
      if (hostname === "localhost" || hostname === "127.0.0.1") {
        const { transform } = await (tsx ?? (tsx = initTsx()));
        const ret = transform({ filename: "script-" + idx + "." + lang, code, target, jsxImportSource, sourceMap: "inline" });
        js = dec.decode(ret.code);
      } else {
        const res = await fetch(esmshUrl(`/+${hash}.mjs`));
        if (res.ok) {
          js = await res.text();
        } else {
          const res = await fetch(esmshUrl("/transform"), {
            method: "POST",
            body: stringify({ lang, code, target, jsxImportSource, minify: true }),
          });
          const ret: any = await res.json();
          if (ret.error) {
            throw new Error(ret.error.message);
          }
          js = ret.code;
        }
      }
      try {
        const l = localStorage;
        l.setItem(cacheKey, js!);
        l.setItem(hashCacheKey, hash);
      } catch {
        // localStorage is disallowed
      }
    }
    script.type = "module";
    script.textContent = js!;
    el.replaceWith(script);
  });
}

async function initTsx() {
  const pkg = "/@esm.sh/tsx@1.5.4";
  const [m, w] = await Promise.all([
    import(pkg + "/$TARGET/tsx.mjs"),
    fetch(esmshUrl(pkg + "/pkg/tsx_bg.wasm")),
  ]);
  await m.init(w);
  return m;
}

function esmshUrl(path: string) {
  return new URL(path, import.meta.url);
}

run();
