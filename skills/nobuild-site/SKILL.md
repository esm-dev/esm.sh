---
name: nobuild-site
description: Create, run, and deploy no-build websites with the esm.sh CLI (esm.sh init, serve, deploy). Use when the user wants a website or web app with React, Preact, Vue, Svelte, TypeScript, or Tailwind CSS and no bundler, node_modules, or build step, or wants to host a static site on esm.sh.
---

# No-build websites with esm.sh

A no-build website is a directory with `index.html` and source files. The browser loads packages from the esm.sh CDN through an import map. The esm.sh server or CLI compiles `.ts`, `.tsx`, `.jsx`, `.vue`, `.svelte`, and Tailwind CSS on request. There is no `package.json`, no `node_modules`, and no build output.

See the `nobuild-cdn` skill for import map and CDN URL details.

## Install the CLI

```sh
curl -fsSL https://esm.sh/install | bash
# or: npm install -g esm.sh
# or: npx esm.sh <command>
```

## Create

```sh
esm.sh init                     # interactive prompts
esm.sh init myapp --template react --tailwindcss --typescript
```

- `--template`: `vanilla` (default), `react`, `preact`, `vue`, or `svelte`.
- `--tailwindcss`: use Tailwind CSS instead of plain CSS.
- `--typescript`: write `.ts`/`.tsx` and a `tsconfig.json`.
- Passing `--template` skips all prompts.

Generated React app with TypeScript:

```
myapp/
  index.html   # import map + <script type="module" src="./main.tsx">
  main.tsx
  App.tsx
  style.css    # or tailwind.css with `@import "tailwindcss";`
  tsconfig.json
```

```html
<script type="importmap">
  {
    "imports": {
      "react": "https://esm.sh/react@19.2.4/es2022/react.mjs",
      "react/jsx-runtime": "https://esm.sh/react@19.2.4/es2022/jsx-runtime.mjs",
      "react-dom": "https://esm.sh/*react-dom@19.2.4/es2022/react-dom.mjs",
      "react-dom/client": "https://esm.sh/*react-dom@19.2.4/es2022/client.mjs"
    },
    "scopes": {
      "https://esm.sh/": {
        "scheduler": "https://esm.sh/scheduler@0.27.0/es2022/scheduler.mjs"
      }
    }
  }
</script>
```

## Write code

- Reference local files with relative paths and full extensions: `import { App } from "./App.tsx"`, `<script type="module" src="./main.tsx">`.
- Import packages by bare name. Do not run `npm install`.
- JSX needs `PKG/jsx-runtime` in the import map (`react/jsx-runtime`, `preact/jsx-runtime`).
- Tailwind CSS: put `@import "tailwindcss";` in any stylesheet and link it. Classes are scanned from the site files.

## Add imports

Run `esm.sh add` in the site directory to add packages to the import map in `index.html`. It pins exact versions, adds dependencies under `scopes`, and adds `integrity` hashes.

```sh
esm.sh add --no-prompt dayjs@1 zod@3                # add packages
esm.sh add --no-prompt react-dom react-dom/client   # add a package and the sub-module the code imports
esm.sh add --no-prompt -D react                     # download modules into vendor/ (no CDN at runtime)
esm.sh tidy                                         # clean up and optimize the import map
```

- Always pass `--no-prompt`. Without it the command waits for a key press.
- Never use `--all`. Add only the sub-modules the project imports, each by name, such as `react/jsx-runtime` or `react-dom/client`.
- Use `--no-sri` to skip `integrity`.
- A `"config": { "cdn": "https://cdn.example.com" }` field in the import map selects another CDN.

## Routes

| Path            | File                                 |
| --------------- | ------------------------------------ |
| `/`             | `index.html`                         |
| `/about`        | `about.html`                         |
| `/docs/`        | `docs/index.html`                    |
| missing path    | `404.html`                           |

For an SPA, put `@index.html` in `404.html` so all unknown paths serve `index.html`.

## Run locally

```sh
esm.sh serve            # http://localhost:3000
esm.sh serve --dev      # hot reload and source maps
esm.sh serve ./myapp --port 8080
```

Compilers use Bun or Node.js from `PATH`. If neither is installed, the CLI downloads Node.js on first use.

## Deploy

```sh
esm.sh login                       # GitHub sign-in, token lasts 30 days
esm.sh deploy ./myapp              # random name such as <github-user>-maplefern
esm.sh deploy --name=blog ./myapp  # <github-user>-blog
```

- The first deploy writes `data-appid` on the `<html>` tag of `index.html`. Keep it. Later deploys use it to publish a new version of the same site.
- Each deploy prints the URL and version. Add `?rev=N` to a page URL to view version N.
- `--name` allows only lowercase letters and digits. The full ID `<github-user>-<name>` can have 63 characters at most.
- The deploy skips dot files, dot directories, and `node_modules`. It prints other skipped files, such as symlinks and unsupported file types.
- `--name` picks the site on the first deploy. On later deploys it must match `data-appid`, or the deploy fails.
- If `data-appid` is lost, deploy with the same `--name` to get it back. For a random name, write the old ID back by hand: `<html data-appid="<github-user>-maplefern">`.
- To use another name, remove `data-appid` and deploy with the new `--name`. This creates a new site. The old site stays and cannot be deleted.
- Limits: 100 files and 50 MiB per website, 100 websites and 10 GiB of deployments per account. The account limits are lifetime totals: every new site and every deploy counts, and nothing frees them. Do not create new sites to rename or to test.
- For a self-hosted esm.sh server, run `esm.sh config set cdn <origin>` first. `add`, `login`, `deploy`, and `purge` then use that server. The login token is saved per server, so log in again after you change it.

```sh
esm.sh config set cdn https://esm.example.com
esm.sh login
esm.sh deploy ./myapp
```

## Rules

- Do not add a bundler, `package.json`, or build script. The site directory is the deploy output.
- Add packages with `esm.sh add --no-prompt` so the import map gets exact versions. Never use `--all`.
- Load each framework once. Use the `*` prefix or `?external` so dependencies share the import-map copy.
- Test with `esm.sh serve` before `esm.sh deploy`.
