import { assertEquals, assertStringIncludes } from "jsr:@std/assert";

for (const bundle of [true, false]) {
  Deno.test(`issue #1233 - Svelte relative imports (bundle=${bundle})`, async () => {
    const url =
      "http://localhost:8080/@onsvisual/svelte-components@1.1.20/dist/components/Section/Section.svelte?target=es2022&deps=svelte@5.58.0" +
      (bundle ? "" : "&bundle=false");
    const res = await fetch(url);
    const js = await res.text();
    assertEquals(res.status, 200);
    assertEquals(
      res.headers.get("content-type"),
      "application/javascript; charset=utf-8",
    );
    if (!bundle) {
      const entry = new URL(res.headers.get("x-esm-path")!, url);
      assertStringIncludes(
        js,
        new URL("../Container/Container.svelte.nobundle.mjs", entry).pathname,
      );
      assertStringIncludes(js, new URL("../../js/utils.nobundle.mjs", entry).pathname);
    }
    const { default: Section } = await import(url);
    assertEquals(typeof Section, "function");
  });
}
