---
name: nobuild-cdn
description: Import npm, JSR, and GitHub packages as ES modules from the esm.sh CDN with no install or build step. Use when writing browser or Deno code that loads packages from URLs, writing import maps, or choosing esm.sh query options such as ?deps, ?external, ?dev, ?bundle, ?standalone, ?exports, ?raw, ?worker, or ?css.
---

# No-build CDN with esm.sh

esm.sh serves any npm, JSR, or GitHub package as an ES module. There is no `npm install` and no bundler.

## URL format

```
https://esm.sh/PKG[@SEMVER][/PATH][?QUERY]
```

| Source     | Example                                                     |
| ---------- | ----------------------------------------------------------- |
| npm        | `https://esm.sh/react@19.2.4`, `https://esm.sh/react-dom@19.2.4/client` |
| JSR        | `https://esm.sh/jsr/@std/encoding@1.0.0/base64`             |
| GitHub     | `https://esm.sh/gh/microsoft/tslib@v2.8.0` (tag, branch, or commit) |
| pkg.pr.new | `https://esm.sh/pr/tinylibs/tinybench/tinybench@a832a55`    |

Always pin an exact version in code you ship. A missing version or a range resolves to the latest match and can change.

## Import maps

Use an import map so code keeps bare specifiers. Map a trailing-slash key for subpaths.

```html
<script type="importmap">
  {
    "imports": {
      "react": "https://esm.sh/react@19.2.4",
      "react-dom/": "https://esm.sh/react-dom@19.2.4/"
    }
  }
</script>
<script type="module">
  import React from "react";
  import { createRoot } from "react-dom/client";
</script>
```

### One copy of shared dependencies

Packages like React must load only once. Do one of these:

- `?external=react` keeps `react` (and its subpaths) as a bare import, so the import map resolves it. `?external=react/*` keeps only subpaths.
- A `*` prefix marks all dependencies of the package as external: `https://esm.sh/*react-dom@19.2.4`.
- `?deps=react@19.2.4` pins the dependency version that esm.sh writes into the module.

```json
{
  "imports": {
    "preact": "https://esm.sh/preact@10.7.2",
    "preact/": "https://esm.sh/preact@10.7.2/",
    "preact-render-to-string": "https://esm.sh/*preact-render-to-string@5.2.0"
  }
}
```

### Query with a trailing slash

A trailing-slash map key cannot carry `?query`. Put the query after the version with `&`:

```json
{ "imports": { "react-dom/": "https://esm.sh/react-dom@19.2.4&dev/" } }
```

## Query options

| Query                          | Effect |
| ------------------------------ | ------ |
| `?deps=a@1,b@2`                | Pin versions of dependencies |
| `?alias=react:preact/compat`   | Replace a dependency with another package |
| `?external=a,b`                | Keep these imports bare for the import map |
| `?dev`                         | Development build (`NODE_ENV=development`) |
| `?target=es2022`               | Build target: `es2015`-`es2024`, `esnext`, `deno`, `denonext`, `node`. Default comes from `User-Agent` |
| `?exports=a,b`                 | Tree shake to these exports (ESM packages only) |
| `?bundle=false`                | Do not bundle sub-modules (use if side effects or `import.meta.url` break) |
| `?standalone`                  | Bundle the package and all its dependencies except peer dependencies into one file |
| `?raw`                         | Serve the file as-is, like unpkg. `https://raw.esm.sh/PATH` does the same for all nested references |
| `?css`                         | Load the CSS that the package imports in JS: `<link rel="stylesheet" href="https://esm.sh/monaco-editor?css">` |
| `?worker`                      | Default export is a function that creates a Web Worker of the module |
| `?conditions=a,b`, `?keep-names`, `?ignore-annotations` | esbuild options |
| `?no-dts`                      | Deno: do not send the `X-TypeScript-Types` header |

Worker example:

```js
import createWorker from "https://esm.sh/xxhash-wasm@1.0.2?worker";
const worker = createWorker({
  name: "hash",
  inject: `self.onmessage = async (e) => {
    const h = await $module.default();
    self.postMessage(h.h64ToString(e.data));
  }`,
});
```

## Source files on the fly

esm.sh compiles `.ts`, `.tsx`, `.vue`, and `.svelte` files from packages or GitHub:

```js
import { Airplay } from "https://esm.sh/gh/phosphor-icons/react@v2.1.5/src/csr/Airplay.tsx?deps=react@19.2.4";
```

For TSX inside an HTML page with no tooling, load `https://esm.sh/tsx` and use `<script type="text/babel">` (also `text/jsx`, `text/ts`, `text/tsx`). Map `react/jsx-runtime` (or another `PKG/jsx-runtime`) in the import map.

## Deno

esm.sh resolves Node built-ins for Deno and sends `X-TypeScript-Types`, so types work:

```ts
import express from "https://esm.sh/express@4";
```

Node.js and Bun cannot import from esm.sh URLs.

## Using CLI

The `esm.sh` CLI manages the import map in `index.html` and purges cached builds on the CDN.

### Installation

```sh
curl -fsSL https://esm.sh/install | bash
# or: npm install -g esm.sh
# or: npx esm.sh <command>
```

### Add imports

Prefer `esm.sh add` to writing import map entries by hand. It resolves exact versions, adds dependencies under `scopes`, and adds `integrity` hashes. It edits the closest `index.html`, or creates one if there is none.

```sh
esm.sh add react                  # latest version
esm.sh add react@19               # semver range
esm.sh add react@19.2.4           # exact version
esm.sh add react/jsx-runtime      # a sub-module
esm.sh add --all react            # all sub-modules of the package
esm.sh add -D react               # download modules into vendor/
esm.sh tidy                       # clean up and optimize the import map
```

Options: `--no-prompt` (use this in scripts and agents), `--no-sri` (no `integrity`). A `"config": { "cdn": "https://cdn.example.com" }` field in the import map selects another CDN.

### Purge a bad build

```sh
esm.sh login
esm.sh purge react@19.0.0
```

## Rules

- Pin exact versions.
- Load each framework (React, Preact, Vue) once. Use `external`, `*`, or `deps` to stop duplicates.
- Prefer import maps over full URLs spread across files.
- Do not use `?raw` for normal imports. It skips the ESM transform.
