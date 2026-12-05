# web

Serve a no-build website from a directory with Go's `net/http` or the esm.sh CLI.

```sh
esm.sh serve ./myapp --port 3000
```

Open `http://localhost:3000`. Local requests read the current site, including requests with a `version` query. The CLI defaults to the current directory and port 3000.

```go
package main

import (
	"log"
	"net/http"

	"github.com/esm-dev/esm.sh/web"
)

func main() {
	handler := web.NewHandler(web.Config{AppDir: "./myapp"})
	log.Fatal(http.ListenAndServe("localhost:3000", handler))
}
```

The handler uses the same routes and compilers as deployed websites. It serves `index.html` at `/`, `about.html` at `/about`, and `404.html` for missing paths. Put `@index.html` in `404.html` for SPA routing.

Link to TypeScript, JSX, TSX, Vue, and Svelte modules directly from HTML. Add `@import "tailwindcss";` to any stylesheet to compile Tailwind CSS. The Vue, Svelte, and Tailwind compilers use Deno and download their dependencies on first use.

Set `Config.Dev` to enable browser reloads on edits and hot stylesheet updates. Set `Config.Fallback` to select a custom fallback page.
