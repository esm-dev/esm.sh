package web

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLocalWebsite(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"index.html": `<!doctype html><head><script type="importmap">{"imports":{"ui/":"https://example.org/ui/","ui/jsx-runtime":"https://example.org/jsx.js","lazy":"https://example.org/lazy.js"}}</script></head><h1>home</h1>`,
		"about.html": "About", "404.html": "Missing",
		"app.ts": "export const value: number = 42", "style.css": ".foo{}",
		"view.tsx":      `import { render } from "ui/render"; export default render(<p />); export const load = () => import("lazy");`,
		".private.json": "private",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	s := NewHandler(Config{AppDir: dir})
	check := func(method, path string, status int, contains string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), contains) || (method == "HEAD" && w.Body.Len() != 0) {
			t.Errorf("%s %s: got %d %q", method, path, w.Code, w.Body.String())
		}
	}
	check("GET", "/", 200, "<h1>home</h1>")
	check("GET", "/about", 200, "About")
	check("GET", "/app.ts?rev=1", 200, "42")
	check("GET", "/app.ts?rev=invalid", 200, "42")
	check("GET", "/view.tsx", 200, `"ui/render"`)
	check("GET", "/view.tsx", 200, `"ui/jsx-runtime"`)
	check("GET", "/view.tsx", 200, `import("lazy")`)
	check("HEAD", "/app.ts", 200, "")
	check("GET", "/style.css", 200, ".foo{}")
	check("POST", "/", 405, "method not allowed")
	check("GET", "/.private.json", 404, "Missing")
	check("GET", "/missing", 404, "Missing")
	check("GET", "/@hmr", 404, "Missing")
	if err := os.WriteFile(filepath.Join(dir, "404.html"), []byte("@index.html"), 0644); err != nil {
		t.Fatal(err)
	}
	check("GET", "/nested/route", 200, `<base href="/">`)
	if err := os.WriteFile(filepath.Join(dir, "app.ts"), []byte("export const value: number = 123"), 0644); err != nil {
		t.Fatal(err)
	}
	check("GET", "/app.ts?rev=1", 200, "123")
	s = NewHandler(Config{AppDir: dir, Dev: true})
	check("GET", "/", 200, `from "/@hmr"`)
	check("GET", "/@hmr", 200, "function watchFiles")
	check("GET", "/app.ts", 200, "//# sourceMappingURL=data:application/json;base64,")
}

func TestCompilerUsesSystemRuntime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell fixtures")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("PATH", dir)
	const script = `#!/bin/sh
if [ "$1" = install ]; then
  /bin/mkdir -p node_modules/svelte
  echo 'export function compile() {}' > node_modules/svelte/compiler.js
  exit
fi
[ -s "$1" ] && [ "$2" = app.svelte ] && [ "$3" = --dev ] || exit 1
read -r source
printf '1\n%s:%s' "${0##*/}" "$source"
`
	s := NewHandler(Config{Dev: true})
	for _, name := range []string{"npm", "node", "bun"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		if name == "npm" {
			continue
		}
		lang, code, err := s.loadCompiler(t.Context(), "svelte", "5.25.0", "app.svelte", "hello")
		if err != nil || lang != "js" || code != name+":hello" {
			t.Fatalf("got lang=%q code=%q err=%v", lang, code, err)
		}
	}
}

func TestFrameworkDevImports(t *testing.T) {
	for _, pkg := range []string{"react", "preact", "vue", "svelte"} {
		t.Run(pkg, func(t *testing.T) {
			page, err := os.ReadFile("../cli/templates/" + pkg + "/index.html")
			if err != nil {
				t.Fatal(err)
			}
			html, refresh := devHTML(page, "")
			if !strings.Contains(string(html), "/es2022/"+pkg+".development.mjs") {
				t.Fatal("missing development runtime")
			}
			switch pkg {
			case "react", "preact":
				if refresh != pkg || !strings.Contains(string(html), "/jsx-dev-runtime.development.mjs") {
					t.Fatal("missing refresh or development JSX runtime")
				}
			case "svelte":
				if !strings.Contains(string(html), "target=es2022/") {
					t.Fatal("Svelte submodules must use the same target as the runtime")
				}
			}
		})
	}
}

func TestLocalWebsiteWithoutDeployLimits(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"index.html": "home", "a:b.txt": "colon"}
	for i := range 101 {
		files[fmt.Sprintf("p%d.txt", i)] = "page"
	}
	if runtime.GOOS == "windows" {
		delete(files, "a:b.txt")
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	s := NewHandler(Config{AppDir: dir})
	for name, want := range files {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "/"+name, nil))
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: got %d %q", name, w.Code, w.Body.String())
		}
	}
}
