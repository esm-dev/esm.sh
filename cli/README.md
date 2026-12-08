# esm.sh CLI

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

### Usage

```
$ esm.sh --help
Usage: esm.sh [command] [options]

Commands:
  init [app-name]       Choose a website framework, style, and language
  add [...imports]      Add imports to the "importmap" script in index.html
  config [subcommand]   Manage CLI settings
  login                 Sign in with GitHub
  whoami                Show the signed-in GitHub username
  serve [directory]     Run a no-build website on localhost
  deploy [directory]    Deploy a no-build website
  purge <specifier>     Purge the cache for a package
  tidy                  Clean up and optimize the "importmap" script in index.html
  version               Show the esm.sh CLI version

Options:
  --version, -v         Show the version
  --help, -h            Display this help message
```

### Choose a CDN

Run `esm.sh config set cdn <origin>` to change the cdn origin. Default is `https://esm.sh`.

```sh
esm.sh config set cdn https://cdn.example.com
```

For `login`, `whoami`, `deploy`, and `purge`, the `ESM_SH_ORIGIN` environment variable takes precedence over the saved CDN, e.g. `ESM_SH_ORIGIN=http://localhost:8080 esm.sh deploy`.

For `add`, and `tidy`, the import map’s `config.cdn` takes precedence over the saved CDN.

```html
<script type="importmap">
  { "config": { "cdn": "https://cdn.example.com" }, "imports": {} }
</script>
```
