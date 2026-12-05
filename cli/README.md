# esm.sh CLI

> [!WARNING]
> The `esm.sh` CLI is still in development. Use it at your own risk.

A CLI tool for managing `importmap` script in `index.html`.

## Installation

Install `esm.sh` CLI via curl:

```bash
curl -fsSL https://esm.sh/install | bash
```

To install `esm.sh` CLI from source code, you need to have [Go](https://go.dev/dl) installed.

```bash
go install github.com/esm-dev/esm.sh
```

Or install `esm.sh` CLI via `npm`:

```bash
npm install -g esm.sh
```

Or use `npx esm.sh` without installation:

```bash
npx esm.sh [command]
```

### Configure the CDN

Run `esm.sh config` or `esm.sh config list` to see the settings. The CLI saves them in `~/.esm.sh/config`.

```sh
esm.sh config set cdnOrigin https://cdn.example.com
esm.sh config list
esm.sh config unset cdnOrigin https://cdn.example.com
```

`cdnOrigin` accepts an HTTP or HTTPS origin with an optional port. A missing or invalid value uses `https://esm.sh`. The `unset` command removes a matching value and restores the default.

For imports, an explicit `config.cdn` in the project's import map takes precedence. For login, deploy, and purge, `ESM_SH_ORIGIN` overrides the saved setting. These commands require HTTPS or a local HTTP origin such as `http://localhost:8080`.

### Create and deploy a website

Run `esm.sh init` to create `myapp/index.html`, or pass a name such as `esm.sh init blog`. The new page includes an import map for packages you add with `esm.sh add`.

```sh
esm.sh init
cd myapp
```

Run `esm.sh serve` in the site directory and open `http://localhost:3000`. You can also run `esm.sh serve myapp --port 4000` from its parent. Local requests always use your current files, including requests with `?version=N`. Press Ctrl+C to stop the preview.

To deploy, run these commands in the directory that contains your `index.html`.

```sh
esm.sh login
esm.sh deploy
```

Open the login URL, sign in with GitHub, and paste the token into the CLI. The CLI saves it in `~/.esm.sh/authInfo` under the server's origin. The token expires after 30 days. Run `esm.sh login` again to get a new one. On the first deploy the CLI saves the server-issued app ID in `index.html`. Commit this change to publish future versions to the same URL. To deploy a different directory, run `esm.sh deploy ./site`.

Use a browser import map with your esm.sh imports. Link directly to JavaScript, TypeScript, JSX, TSX, Vue, Svelte and CSS files. A stylesheet containing `@import "tailwindcss";` enables Tailwind. Each account can create 100 websites. Each release can contain 100 files totaling up to 50 MiB before compression. Hidden files, `node_modules`, and symbolic links are skipped.

Open `/?version=1` on your website to view its first deployment. The regular URL always serves the latest deployment.

A file named `about.html` serves `/about`. Add a `404.html` for missing pages or put only `@index.html` in it to serve the SPA entry point.

### Purge a package

Use the same GitHub login for deploy and purge. Pass a package specifier or an esm.sh URL.

```sh
esm.sh login
esm.sh purge react@19.0.0
```

An exact version clears its cached builds. A package name, range, or tag refreshes its version resolution.

### Usage

```
$ esm.sh --help
Usage: esm.sh [command] [options]

Commands:
  init [app-name]       Create a no-build website (default: myapp)
  add [...imports]      Add imports to the "importmap" script in index.html
  config [subcommand]   List, set, or unset CLI settings
  login                 Sign in with GitHub
  serve [directory]     Run a no-build website on localhost
  deploy [directory]    Deploy a no-build website
  purge <package|url>   Purge the cache for a package
  tidy                  Clean up and optimize the "importmap" script in index.html

Options:
  --version, -v         Show the version
  --help, -h            Display this help message
```

Download modules into `vendor/` beside `index.html` with `--download` or `-D`:

```bash
esm.sh add -D react@19
```

The import map then points to local files, such as `./vendor/react_19.3.0/es2022/react.mjs`.
The CLI downloads CDN imports and their dependencies, rewrites static imports and literal dynamic
imports to local paths, and generates integrity hashes for the downloaded files. Use `--no-sri`
to omit the hashes. Without `--download`, imports continue to use CDN URLs.
