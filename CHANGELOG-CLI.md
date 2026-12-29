# CLI Changelog

## v0.3.0

- Add `esm.sh init` to create a no-build website from a vanilla, React, Preact, Vue, or Svelte template, with optional Tailwind CSS and TypeScript.
- Add `esm.sh serve` to run a no-build website on localhost.
- Add `esm.sh login`, `esm.sh whoami`, and `esm.sh deploy` to sign in with GitHub and deploy a no-build website.
- Add `esm.sh purge <specifier>` to purge the cache for a package.
- Add `esm.sh config` to manage CLI settings. Run `esm.sh config set cdn <origin>` to change the CDN.
- Accept flags after arguments, and exit with status 1 on an unknown command.
- Write `index.html` atomically in `add` and `tidy`, and match `type="importmap"` case-insensitively.
- Fix `jsr:` imports, version conflicts in one `add`, scope matching, and URL escaping in import maps.
- Fix `curl esm.sh/install | bash`, and keep a working binary when the npm package fails to download a new one.

## v0.2.0

- Add `esm.sh add --download` (`-D`) to download modules and dependencies into `vendor/`. Rewrite imports to local paths and generate integrity hashes.
- Preserve HTML and import-map configuration during import updates. Keep files unchanged if import resolution or downloads fail.
- Preserve custom imports, scopes, and development builds with `esm.sh tidy`.
- Fix dependency scopes, concurrent import updates, and JSON escapes in import maps.
- Fix GitHub and external scoped package URLs.
- Return a nonzero exit status when `add` or `tidy` fails.
- Fix npm binary downloads, platform names, and install paths.

## v0.1.0

Introduce esm.sh CLI, a import maps manager for modern web development written in golang. Features include:

- Add imports from esm.sh CDN
- Tidy import map

Usage:

```
$ esm.sh --help
Usage: esm.sh [command] [options]

Commands:
  add [...imports]      Add imports to the "importmap" script in index.html
  tidy                  Clean up and optimize the "importmap" script in index.html

Options:
  --version, -v         Show the version
  --help, -h            Display this help message
```
