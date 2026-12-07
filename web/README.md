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
		Dev: false // set to `true` for hot reload
	})
	log.Fatal(http.ListenAndServe("localhost:3000", handler))
}
```

The handler serves `index.html` at `/`, `[routeName].html` at `/[routeName]`, and `404.html` for missing paths. Put `@index.html` in `404.html` for SPA routing.

Add `@import "tailwindcss";` to any stylesheet to compile Tailwind CSS.

`esm.sh serve --dev` (or `-D`) enables React Fast Refresh, Preact prefresh, and native Vue and Svelte hot updates. Compatible React and Preact edits keep hook state. Vue template and style edits keep component state. Svelte remounts the edited component and keeps its parent's state. Deployed websites use production builds.
