import { assert, assertEquals, assertStringIncludes } from "jsr:@std/assert";
import { runInNewContext } from "node:vm";

Deno.test("builtin scripts", async (t) => {
  const { version: VERSION } = await fetch("http://localhost:8080/status.json").then((res) => res.json());

  await t.step("tsx", async () => {
    const res = await fetch("http://localhost:8080/tsx");
    assert(res.ok);
    assert(!res.redirected);
    assertEquals(res.headers.get("Etag"), `W/"${VERSION}"`);
    assertEquals(res.headers.get("Content-Type"), "application/javascript; charset=utf-8");
    assertStringIncludes(res.headers.get("Vary") ?? "", "User-Agent");
    assertStringIncludes(await res.text(), "esm.sh/tsx");
  });

  await t.step("run", async () => {
    const res = await fetch("http://localhost:8080/run");
    assert(res.ok);
    assert(!res.redirected);
    assertEquals(res.headers.get("Etag"), `W/"${VERSION}"`);
    assertEquals(res.headers.get("Content-Type"), "application/javascript; charset=utf-8");
    assertStringIncludes(res.headers.get("Vary") ?? "", "User-Agent");
    assertStringIncludes(await res.text(), "esm.sh/tsx");
  });
});

Deno.test("tsx keeps the source hash and compiled code together", async () => {
  const url = "http://localhost:8080/tsx";
  const source = (await fetch(url).then((res) => res.text())).replaceAll("import.meta.url", JSON.stringify(url));
  const cache = new Map<string, string>();
  let requests = 0;
  let full = false;
  const run = (code: string) =>
    new Promise<{ textContent: string }>((resolve) => {
      runInNewContext(source, {
        document: {
          querySelectorAll: () => [{ type: "text/tsx", textContent: code, replaceWith: resolve }],
          createElement: () => ({}),
        },
        location: { hostname: "example.com" },
        localStorage: {
          getItem: (key: string) => cache.get(key),
          setItem(key: string, value: string) {
            if (full) throw new Error("quota exceeded");
            cache.set(key, value);
          },
        },
        crypto, TextEncoder, TextDecoder, URL,
        fetch() {
          requests++;
          return Promise.resolve(new Response(code));
        },
      });
    });
  assertEquals((await run("first()")).textContent, "first()");
  assertEquals(cache.size, 1);
  full = true;
  assertEquals((await run("second()")).textContent, "second()");
  assertEquals((await run("first()")).textContent, "first()");
  assertEquals(requests, 2);
});

Deno.test("tsx transforms scripts when localStorage access is denied", async () => {
  const url = "http://localhost:8080/tsx";
  const source = await fetch(url).then((res) => res.text());
  const code = 'export const value: number = 42; export const load = () => import("mapped");';
  const requests: string[] = [];
  let cacheURL = "";
  const script = await new Promise<{ type: string; textContent: string }>((resolve) => {
    runInNewContext(source.replaceAll("import.meta.url", JSON.stringify(url)), {
      document: {
        querySelectorAll: () => [
          { type: "importmap", textContent: JSON.stringify({ imports: { "preact/jsx-runtime": "/jsx.js" } }) },
          { type: "importmap", textContent: JSON.stringify({ imports: { mapped: "/mapped.js" } }) },
          { type: "text/tsx", textContent: code, replaceWith: resolve },
        ],
        createElement: () => ({}),
      },
      location: { hostname: "example.com" },
      get localStorage() {
        throw new DOMException("Access is denied for this document", "SecurityError");
      },
      crypto,
      TextEncoder,
      TextDecoder,
      URL,
      fetch: (url: URL, options?: RequestInit) => {
        requests.push(options?.method ?? "GET");
        if (!options) {
          assert(url.pathname.startsWith("/+"));
          cacheURL = url.href;
          return Promise.resolve(new Response(null, { status: 404 }));
        }
        assertEquals(url.pathname, "/transform");
        const body = JSON.parse(options.body as string);
        assertEquals(body.code, code);
        assertEquals(body.jsxImportSource, "preact");
        assert(!("importMap" in body));
        return fetch(url, options);
      },
    });
  });
  assertEquals(requests, ["GET", "POST"]);
  assertEquals(script.type, "module");
  assertStringIncludes(script.textContent, 'import("mapped")');
  assertEquals(await fetch(cacheURL).then((res) => res.text()), script.textContent);
  const mod = await import("data:application/javascript," + encodeURIComponent(script.textContent));
  assertEquals(mod.value, 42);
});
