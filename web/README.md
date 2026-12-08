# web

Serve a no-build website from a directory with Go's `net/http` or the esm.sh CLI.

```go
package main

import (
	"log"
	"net/http"

	"github.com/esm-dev/esm.sh/web"
)

func main() {
	handler := web.NewHandler(web.Config{
		AppDir: "./myapp",
		Dev: false, // set to `true` for hot reload
	})
	log.Fatal(http.ListenAndServe("localhost:3000", handler))
}
```

The handler serves `index.html` at `/`, `[routeName].html` at `/[routeName]`, and `404.html` for missing paths. Put `@index.html` in `404.html` for SPA routing.

Vue, Svelte, Tailwind CSS, and React or Preact hot reload use Bun or Node.js from `PATH`, in that order. If neither is installed, the handler downloads Node.js into the user cache on first use.

Add `@import "tailwindcss";` to any stylesheet to compile Tailwind CSS.
