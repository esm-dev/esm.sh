package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	esbuild "github.com/ije/esbuild-internal/api"
	"github.com/ije/gox/log"
)

func TestRawFileExports(t *testing.T) {
	useNegativeCache(t)
	previousConfig, previousNpmRC, transport := config, defaultNpmRC, http.DefaultTransport
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() {
		config, defaultNpmRC, http.DefaultTransport = previousConfig, previousNpmRC, transport
	})
	fs, err := storage.NewFSStorage(filepath.Join(config.WorkDir, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger := new(log.Logger)
	logger.SetOutput(io.Discard)
	handler := esmRouter(fs, logger)
	http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
	})
	for i, test := range []struct{ name, exports, subpath, resolved string }{
		{"wildcard array", `{"./*":["./icons/*"]}`, "outline/plus.svg", "icons/outline/plus.svg"},
		{"wildcard string", `{"./*":"./icons/*"}`, "outline/plus.svg", "icons/outline/plus.svg"},
		{"exact array", `{"./plus.svg":["./icons/outline/plus.svg"]}`, "plus.svg", "icons/outline/plus.svg"},
		{"nested conditions", `{"./*":[{"import":["./icons/*"]}]}`, "outline/plus.svg", "icons/outline/plus.svg"},
		{"literal file", `{"./*":"./missing/*"}`, "icons/outline/plus.svg", "icons/outline/plus.svg"},
		{"exact before wildcard", `{"./*":"./missing/*","./plus.svg":"./icons/outline/plus.svg"}`, "plus.svg", "icons/outline/plus.svg"},
		{"specific wildcard", `{"./*":"./missing/*","./outline/*":"./icons/outline/*"}`, "outline/plus.svg", "icons/outline/plus.svg"},
		{"wildcard suffix", `{"./*.svg":"./missing/*","./*-icon.svg":"./icons/outline/*.svg"}`, "plus-icon.svg", "icons/outline/plus.svg"},
		{"exact null", `{"./*":"./icons/*","./outline/plus.svg":null}`, "outline/plus.svg", ""},
		{"wildcard null", `{"./*":"./icons/*","./outline/*":null}`, "outline/plus.svg", ""},
		{"empty array", `{"./*":[]}`, "outline/plus.svg", ""},
		{"missing first target", `{"./*":["./missing/*","./icons/*"]}`, "outline/plus.svg", ""},
		{"missing specific target", `{"./*":"./icons/*","./outline/*":"./missing/*"}`, "outline/plus.svg", ""},
		{"invalid target", `{"./*":"../icons/*"}`, "outline/plus.svg", ""},
		{"invalid array target", `{"./*":["../invalid/*","./icons/*"]}`, "outline/plus.svg", "icons/outline/plus.svg"},
		{"directory", `{"./*":"./icons/*"}`, "outline.svg", ""},
		{"no extension guessing", `{"./*":"./icons/*"}`, "missing.svg", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			name := fmt.Sprintf("@raw-exports/test-%d", i)
			dir := filepath.Join(config.WorkDir, "npm", name+"@1.0.0", "node_modules", name)
			for filename, content := range map[string]string{
				"package.json":           `{"name":"` + name + `","version":"1.0.0","exports":` + test.exports + `}`,
				"icons/outline/plus.svg": "<svg/>\n",
				"icons/outline.svg/a":    "directory",
				"icons/missing.svg.js":   "export {};",
			} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, filename)), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			for _, prefix := range []string{"/", "/*"} {
				const query = "?target=esnext&lp=node_modules%252F%2540tabler%252Ficons"
				base := "http://localhost/" + name + "@1.0.0/"
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost"+prefix+name+"@1.0.0/"+test.subpath+query, nil))
				if test.resolved == "" {
					if res.Code != 404 {
						t.Fatalf("expected 404, got %d: %s", res.Code, res.Body.String())
					}
					continue
				}
				if test.resolved != test.subpath {
					if res.Code != 301 || res.Header().Get("Location") != base+test.resolved+query {
						t.Fatalf("expected redirect to %s, got %d: %v", test.resolved, res.Code, res.Header())
					}
					location := res.Header().Get("Location")
					res = httptest.NewRecorder()
					handler.ServeHTTP(res, httptest.NewRequest("GET", location, nil))
				}
				if res.Code != 200 || res.Header().Get("Content-Type") != "image/svg+xml; charset=utf-8" || res.Body.String() != "<svg/>\n" {
					t.Fatalf("expected SVG, got %d: %v %s", res.Code, res.Header(), res.Body.String())
				}
			}
		})
	}
}

func TestRouterModuleResponses(t *testing.T) {
	previousConfig, previousNpmRC, transport := config, defaultNpmRC, http.DefaultTransport
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() {
		config, defaultNpmRC, http.DefaultTransport = previousConfig, previousNpmRC, transport
	})
	fs, err := storage.NewFSStorage(filepath.Join(config.WorkDir, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger := new(log.Logger)
	logger.SetOutput(io.Discard)
	handler := esmRouter(fs, logger)

	t.Run("relative module worker", func(t *testing.T) {
		useNegativeCache(t)
		const pkg = "@scope/relative-worker-test"
		dir := filepath.Join(config.WorkDir, "npm", pkg+"@1.0.0", "node_modules", pkg)
		for name, content := range map[string]string{
			"package.json":           `{"name":"` + pkg + `","version":"1.0.0","type":"module","types":"./index.d.ts","exports":{".":{"custom":"./custom/index.mjs","default":"./dist/index.mjs"},"./public-worker":"./public/worker.mjs"}}`,
			"index.d.ts":             `export declare const worker: URL;`,
			"dist/index.mjs":         `export const worker = new URL("./worker.mjs", import.meta.url);`,
			"dist/worker.mjs":        `import { message } from "./shared.mjs"; postMessage(message);`,
			"dist/shared.mjs":        `export const message = "worker ready";`,
			"dist/public-worker.mjs": `postMessage("wrong worker");`,
			"public/worker.mjs":      `postMessage("public worker");`,
			"custom/index.mjs":       `export const worker = new URL("./worker.mjs", import.meta.url);`,
			"custom/worker.mjs":      `postMessage("custom worker");`,
			"other/unrelated.mjs":    `postMessage("unrelated worker");`,
		} {
			filename := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
		}
		http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
			t.Errorf("unexpected request: %s", r.URL)
			return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
		})
		defer deleteCacheItemsWithPrefix("npm:" + pkg + "@")
		args := "X-" + encodeBuildArgs(BuildArgs{Conditions: []string{"custom"}}, false) + "/"
		for _, test := range []struct {
			path, location, content string
			status                  int
		}{
			{"es2022/relative-worker-test.mjs", "", "worker.mjs", 200},
			{"es2022/worker.mjs?v=1.0.0", "es2022/dist/worker.mjs?v=1.0.0", "worker ready", 301},
			{"es2022/worker.mjs?v=1.0.0", "es2022/dist/worker.mjs?v=1.0.0", "worker ready", 301},
			{"es2022/public-worker.mjs", "", "public worker", 200},
			{"es2022/dist/worker.mjs", "", "worker ready", 200},
			{args + "es2020/worker.development.nobundle.mjs?v=1.0.0", args + "es2020/custom/worker.development.nobundle.mjs?v=1.0.0", "custom worker", 301},
			{"es2022/missing.mjs", "", "could not resolve build entry", 404},
			{"es2022/unrelated.mjs", "", "could not resolve build entry", 404},
			{"es2022/worker.mjs?path=worker", "", "could not resolve build entry", 404},
			{"worker.mjs", "", "could not resolve build entry", 404},
		} {
			base := "http://localhost/" + pkg + "@1.0.0/"
			defer cacheLRU.Remove("/" + pkg + "@1.0.0/" + strings.Split(test.path, "?")[0])
			defer cacheLRU.Remove("/" + pkg + "@1.0.0/" + strings.Split(test.location, "?")[0])
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", base+test.path, nil))
			if res.Code != test.status {
				t.Errorf("%s: HTTP %d: %s", test.path, res.Code, res.Body.String())
				continue
			}
			if test.location != "" {
				if location := res.Header().Get("Location"); location != base+test.location {
					t.Fatalf("%s: redirect = %s, want %s", test.path, location, base+test.location)
				}
				res = httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest("GET", base+test.location, nil))
				if res.Code != 200 {
					t.Fatalf("%s: HTTP %d: %s", test.location, res.Code, res.Body.String())
				}
			}
			if !strings.Contains(res.Body.String(), test.content) {
				t.Errorf("%s: missing %q in %s", test.path, test.content, res.Body.String())
			}
		}
	})

	t.Run("css module installation", func(t *testing.T) {
		var archive bytes.Buffer
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		for name, content := range map[string]string{
			"package.json": `{"name":"css-module-test","version":"1.0.0"}`,
			"style.css":    "body { color: red }",
		} {
			if err := tw.WriteHeader(&tar.Header{Name: "package/" + name, Mode: 0644, Size: int64(len(content))}); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(tw, content); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		setCacheItem("npm:css-module-test@1.0.0", &npm.PackageJSON{
			Name: "css-module-test", Version: "1.0.0",
			Dist: npm.NpmPackageDist{Tarball: "https://registry.example/css-module-test.tgz"},
		}, time.Minute)
		defer deleteCacheItem("npm:css-module-test@1.0.0")
		downloads := 0
		http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != "https://registry.example/css-module-test.tgz" {
				t.Fatalf("unexpected request: %s", r.URL)
			}
			downloads++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive.Bytes()))}, nil
		})
		for _, state := range []string{"cold", "warm", "evicted"} {
			if state == "evicted" {
				if err := os.RemoveAll(filepath.Join(config.WorkDir, "npm", "css-module-test@1.0.0")); err != nil {
					t.Fatal(err)
				}
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost/css-module-test@1.0.0/style.css?module", nil))
			if res.Code != 200 || res.Header().Get("Content-Type") != ctJavaScript || !strings.Contains(res.Body.String(), `stylesheet.replaceSync("body{color:red}")`) {
				t.Fatalf("%s: HTTP %d: %s", state, res.Code, res.Body.String())
			}
			wantDownloads := 1
			if state == "evicted" {
				wantDownloads = 2
			}
			if downloads != wantDownloads {
				t.Fatalf("%s: got %d downloads, want %d", state, downloads, wantDownloads)
			}
		}
	})

	t.Run("published pnpm files", func(t *testing.T) {
		const pkg = "@scope/pnpm-files-test"
		const subpath = "dist/node_modules/.pnpm/@scope_utils@1.1.2/node_modules/@scope/utils/index"
		dir := filepath.Join(config.WorkDir, "npm", pkg+"@1.0.0", "node_modules", pkg)
		for name, content := range map[string]string{
			"package.json":    `{"name":"` + pkg + `","version":"1.0.0","type":"module","types":"./index.d.ts"}`,
			"index.d.ts":      "export declare const answer: number;",
			subpath + ".js":   "export const answer = 42;",
			subpath + ".d.ts": "export declare const answer: number;",
		} {
			filename := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
		}
		http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
			t.Errorf("unexpected request: %s", r.URL)
			return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
		})
		defer deleteCacheItemsWithPrefix("npm:" + pkg + "@")
		defer cacheLRU.Remove("/" + pkg + "@1.0.0/es2022/" + subpath + ".mjs")
		for _, test := range []struct{ path, contentType, content string }{
			{subpath + ".js?raw", ctJavaScript, "answer = 42"},
			{"es2022/" + subpath + ".mjs", ctJavaScript, "42"},
			{"es2022/" + subpath + ".mjs", ctJavaScript, "42"},
			{"es2022/" + subpath + ".mjs.map", ctJSON, "sources"},
			{subpath + ".d.ts", ctTypeScript, "answer"},
		} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "/"+pkg+"@1.0.0/"+test.path, nil))
			if res.Code != 200 || res.Header().Get("Content-Type") != test.contentType || !strings.Contains(res.Body.String(), test.content) {
				t.Errorf("%s: HTTP %d: %s", test.path, res.Code, res.Body.String())
			}
		}
		for _, subpath := range []string{
			".env", "config.env", "index.php", ".git/config", "dist/.hidden/index.mjs",
			"dist/.pnpm/index.mjs", "dist/node_modules/.pnpm-hidden/index.mjs",
			"dist/node_modules/.pnpm/.hidden/index.mjs",
			"dist/.hidden/node_modules/.pnpm/index.mjs",
			"dist/node_modules/.pnpm/../index.mjs",
			"dist/node_modules/.pnpm/%2e%2e/index.mjs",
			"dist/node_modules/.pnpm/pkg/node_modules/.git/config",
		} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "/"+pkg+"@1.0.0/"+subpath, nil))
			if res.Code != 404 || res.Body.String() != "not found" {
				t.Errorf("%s: HTTP %d: %s", subpath, res.Code, res.Body.String())
			}
		}
	})

	t.Run("commonjs default export", func(t *testing.T) {
		build := &BuildContext{esmPath: EsmPath{PkgName: "cjs-exports-test", PkgVersion: "1.0.0"}, target: "es2022"}
		defer cacheLRU.Remove(build.Path())
		if err := NewBuildMetaDB(fs).Put(build.Path(), encodeBuildMeta(&BuildMeta{CJS: true, ExportDefault: true})); err != nil {
			t.Fatal(err)
		}
		for _, exports := range []string{"default", "answer,default", "answer"} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost/cjs-exports-test@1.0.0?target=es2022&exports="+exports, nil))
			if res.Code != 200 {
				t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
			}
			code := res.Body.String()
			parsed := esbuild.Transform(code, esbuild.TransformOptions{Loader: esbuild.LoaderJS})
			if len(parsed.Errors) > 0 {
				t.Fatalf("exports=%s: invalid JavaScript: %v\n%s", exports, parsed.Errors, code)
			}
			if strings.Contains(code, "export { default }") != strings.Contains(exports, "default") || strings.Contains(code, "export const { answer }") != strings.Contains(exports, "answer") {
				t.Fatalf("exports=%s: incorrect exports:\n%s", exports, code)
			}
		}
	})

	t.Run("commonjs build with exports query", func(t *testing.T) {
		const buildPath = "/cjs-stored-test@1.0.0/es2022/cjs-stored-test.mjs"
		const code = "export default { answer: 42 };"
		defer cacheLRU.Remove(buildPath)
		if err := NewBuildMetaDB(fs).Put(buildPath, encodeBuildMeta(&BuildMeta{CJS: true, ExportDefault: true})); err != nil {
			t.Fatal(err)
		}
		if err := fs.Put("modules"+buildPath, strings.NewReader(code)); err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost"+buildPath+"?exports=answer", nil))
		if res.Code != 200 || res.Body.String() != code {
			t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
		}
	})

	t.Run("transform filename cache", func(t *testing.T) {
		options := TransformOptions{Lang: "ts", Code: "export const answer: number = 42;", Target: "esnext", ImportMapRaw: json.RawMessage(`{}`), SourceMap: "external"}
		for _, filename := range []string{"", "first.ts", "second.ts", "first.ts"} {
			options.Filename = filename
			body, err := json.Marshal(options)
			if err != nil {
				t.Fatal(err)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("POST", "http://localhost/transform", bytes.NewReader(body)))
			if res.Code != 200 {
				t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
			}
			var output TransformOutput
			if err := json.Unmarshal(res.Body.Bytes(), &output); err != nil {
				t.Fatal(err)
			}
			var sourceMap struct{ Sources []string }
			if err := json.Unmarshal([]byte(output.Map), &sourceMap); err != nil {
				t.Fatal(err)
			}
			wantSource := filename
			if wantSource == "" {
				wantSource = "source.ts"
				if !strings.Contains(output.Code, "sourceMappingURL=+b3dffb61fc975863e5bfb870a5a734e150f7f17a.mjs.map") {
					t.Fatal("transform cache URL does not match the client hash")
				}
			}
			if len(sourceMap.Sources) != 1 || sourceMap.Sources[0] != wantSource {
				t.Fatalf("filename=%q: unexpected source map: %s", filename, output.Map)
			}
			_, mapURL, ok := strings.Cut(output.Code, "//# sourceMappingURL=")
			if !ok {
				t.Fatal("missing source map URL")
			}
			cached := httptest.NewRecorder()
			handler.ServeHTTP(cached, httptest.NewRequest("GET", "http://localhost/"+mapURL, nil))
			if cached.Code != 200 || cached.Body.String() != output.Map {
				t.Fatalf("filename=%q: cached source map does not match the transform", filename)
			}
		}
	})
}

func TestRouterCacheRegressions(t *testing.T) {
	previousConfig, previousNpmRC, transport := config, defaultNpmRC, http.DefaultTransport
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	testConfig.NpmQueryCacheTTL = 120
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() {
		config, defaultNpmRC, http.DefaultTransport = previousConfig, previousNpmRC, transport
	})
	fs, err := storage.NewFSStorage(filepath.Join(config.WorkDir, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger := new(log.Logger)
	logger.SetOutput(io.Discard)
	handler := esmRouter(fs, logger)
	http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
	})

	t.Run("JSON representation ETags", func(t *testing.T) {
		const pkg = "json-etag-test"
		const body = `{"value":42}`
		dir := filepath.Join(config.WorkDir, "npm", pkg+"@1.0.0", "node_modules", pkg)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "value.json"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}

		var previousETag string
		for _, test := range []struct{ query, contentType, body string }{
			{"", ctJSON, body},
			{"?module", ctJavaScript, "export default " + body},
			{"", ctJSON, body},
		} {
			req := httptest.NewRequest("GET", "/"+pkg+"@1.0.0/value.json"+test.query, nil)
			req.Header.Set("If-None-Match", previousETag)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			etag := res.Header().Get("ETag")
			if res.Code != 200 || res.Header().Get("Content-Type") != test.contentType || res.Body.String() != test.body {
				t.Fatalf("%s: HTTP %d, headers %v, body %q", req.URL, res.Code, res.Header(), res.Body)
			}
			if etag == "" || etag == previousETag {
				t.Fatalf("%s: ETag %q, previous ETag %q", req.URL, etag, previousETag)
			}
			req.Header.Set("If-None-Match", etag)
			res = httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != 304 || res.Header().Get("ETag") != etag || res.Header().Get("Cache-Control") != ccImmutable || res.Body.Len() != 0 {
				t.Fatalf("%s: HTTP %d, headers %v, body %q", req.URL, res.Code, res.Header(), res.Body)
			}
			previousETag = etag
		}
	})

	t.Run("declaration path redirects", func(t *testing.T) {
		for _, test := range []struct{ request, canonical string }{
			{"/@babylonjs/core@8.2.0//Meshes/subMesh.d.ts", "/@babylonjs/core@8.2.0/Meshes/subMesh.d.ts"},
			{"/@babylonjs/core@8.2.0///Meshes//subMesh.d.ts", "/@babylonjs/core@8.2.0/Meshes/subMesh.d.ts"},
			{"/pkg@1.0.0//types.d.mts?key=a%2Bb&external=foo", "/pkg@1.0.0/types.d.mts?key=a%2Bb&external=foo"},
			{"/pkg@1.0.0//types.d.cts", "/pkg@1.0.0/types.d.cts"},
			{"/pkg@1.0.0//space%20%231.d.ts", "/pkg@1.0.0/space%20%231.d.ts"},
			{"/pkg@1.0.0//%74ypes.d.ts?", "/pkg@1.0.0/%74ypes.d.ts?"},
			{"/pkg@1.0.0/%2Ftypes.d.ts", "/pkg@1.0.0/types.d.ts"},
			{"/pkg@1.0.0//nested%2Ftypes.d.ts", "/pkg@1.0.0/nested%2Ftypes.d.ts"},
			{"/*pkg@1.0.0//types.d.ts", "/*pkg@1.0.0/types.d.ts"},
			{"/gh/owner/repo@abcdef0//types.d.ts", "/gh/owner/repo@abcdef0/types.d.ts"},
			{"//pkg@1.0.0//types.d.ts", "/pkg@1.0.0/types.d.ts"},
		} {
			canonical := httptest.NewRequest("GET", "http://localhost"+test.canonical, nil)
			if err := fs.Put(normalizeSavePath(path.Join("types", canonical.URL.Path)), strings.NewReader("export {};")); err != nil {
				t.Fatal(err)
			}
			for _, method := range []string{"GET", "HEAD"} {
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest(method, "http://localhost"+test.request, nil))
				if res.Code != 301 || res.Header().Get("Location") != test.canonical {
					t.Errorf("%s %s: HTTP %d, location=%q, want %q", method, test.request, res.Code, res.Header().Get("Location"), test.canonical)
				}
				if res.Header().Get("Cache-Control") != ccImmutable {
					t.Errorf("%s: unexpected cache policy: %s", test.request, res.Header().Get("Cache-Control"))
				}
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, canonical)
			if res.Code != 200 || res.Body.String() != "export {};" {
				t.Errorf("%s: HTTP %d: %s", test.canonical, res.Code, res.Body.String())
			}
		}
	})

	t.Run("transform field boundaries", func(t *testing.T) {
		for _, options := range []TransformOptions{
			{Lang: "js", Code: "x;console.log(1)"},
			{Lang: "jsx", Code: ";console.log(1)"},
			{Lang: "jsx", Code: ";console.log(1)"},
			{Lang: "js", Code: "x;console.log(1)"},
			{Lang: "jsx", Code: "console.log(<div />)", JSXImportSource: "preactexternal"},
			{Lang: "jsx", Code: "console.log(<div />)", JSXImportSource: "preact", SourceMap: "external"},
			{Lang: "jsx", Code: "console.log(<div />)", JSXImportSource: "preact", SourceMap: "external"},
		} {
			body, err := json.Marshal(options)
			if err != nil {
				t.Fatal(err)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("POST", "/transform", bytes.NewReader(body)))
			if res.Code != 200 {
				t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
			}
			var output TransformOutput
			if err := json.Unmarshal(res.Body.Bytes(), &output); err != nil {
				t.Fatal(err)
			}
			want, err := transform(&ResolvedTransformOptions{TransformOptions: options})
			if err != nil {
				t.Fatal(err)
			}
			output.Code, _, _ = strings.Cut(output.Code, "//# sourceMappingURL=")
			if output != *want {
				t.Fatalf("lang=%s: got %q, want %q", options.Lang, output.Code, want.Code)
			}
		}
	})

	t.Run("floating build redirects", func(t *testing.T) {
		for _, test := range []struct{ name, prefix, resolved, key string }{
			{"redirect-test", "/", "1.0.0", "npm:redirect-test@latest"},
			{"@scope/redirect-test", "/", "1.0.0", "npm:@scope/redirect-test@latest"},
			{"owner/repo", "/gh/", "abcdef0", "gh/owner/repo@latest"},
			{"owner/repo", "/github.com/", "abcdef0", "gh/owner/repo@latest"},
			{"owner/repo/@scope/pkg", "/pr/", "abcdef0", "pr/owner/repo/@scope/pkg@latest"},
			{"owner/repo/@scope/pkg", "/pkg.pr.new/", "abcdef0", "pr/owner/repo/@scope/pkg@latest"},
			{"@scope/redirect-test", "/jsr/", "1.0.0", DefaultNpmRC().resolutionFreshKey("@jsr/scope__redirect-test", "npm:@jsr/scope__redirect-test@latest")},
		} {
			if strings.HasPrefix(test.key, "npm:") {
				setCacheItem(test.key, &npm.PackageJSON{Version: test.resolved}, time.Minute)
			} else {
				setCacheItem(test.key, test.resolved, time.Minute)
			}
			t.Cleanup(func() { deleteCacheItem(test.key) })
			for _, suffix := range []string{
				"/es2020/pkg.mjs",
				"/es2020/pkg.development.bundle.mjs?dev&key=a%2Bb",
				"/X-ZHJlYWN0QDE4LjMuMQ/es2020/pkg.nobundle.mjs",
				"/X-ZHJlYWN0QDE4LjMuMQ/es2020/pkg.mjs.map",
				"/es2020/pkg.css",
				"/es2020/assets/space%20%231.svg?raw",
			} {
				prefix := strings.ReplaceAll(strings.ReplaceAll(test.prefix, "/github.com/", "/gh/"), "/pkg.pr.new/", "/pr/")
				want := "http://localhost" + prefix + test.name + "@" + test.resolved + suffix
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost"+test.prefix+test.name+"@latest"+suffix, nil))
				if res.Code != 302 || res.Header().Get("Location") != want {
					t.Errorf("%s%s: HTTP %d, location=%q, want %q", test.prefix, test.name+suffix, res.Code, res.Header().Get("Location"), want)
				}
				if got := res.Header().Get("Cache-Control"); got != "public, max-age=120, stale-while-revalidate=86400, stale-if-error=86400" {
					t.Errorf("unexpected cache policy: %s", got)
				}
			}
		}
		for _, test := range []struct{ path, location string }{
			{"/redirect-test/es2020/pkg.mjs", "/redirect-test@1.0.0/es2020/pkg.mjs"},
			{"/*redirect-test@latest&dev/X-ZHJlYWN0QDE4LjMuMQ/es2020/pkg.mjs?worker", "/*redirect-test@1.0.0&dev/X-ZHJlYWN0QDE4LjMuMQ/es2020/pkg.mjs?worker"},
			{"/gh/*owner/repo@latest/es2020/pkg.mjs", "/gh/*owner/repo@abcdef0/es2020/pkg.mjs"},
			{"/pr/*owner/repo/@scope/pkg@latest/es2020/pkg.mjs", "/pr/*owner/repo/@scope/pkg@abcdef0/es2020/pkg.mjs"},
			{"/*jsr/@scope/redirect-test@latest/es2020/pkg.mjs", "/*jsr/@scope/redirect-test@1.0.0/es2020/pkg.mjs"},
		} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost"+test.path, nil))
			if res.Code != 302 || res.Header().Get("Location") != "http://localhost"+test.location {
				t.Errorf("%s: HTTP %d, location=%q", test.path, res.Code, res.Header().Get("Location"))
			}
		}
	})

	t.Run("types only cache policy", func(t *testing.T) {
		const name = "types-only-cache-test"
		build := &BuildContext{esmPath: EsmPath{PkgName: name, PkgVersion: "1.0.0"}, target: "es2022"}
		defer cacheLRU.Remove(build.Path())
		dts := "/" + name + "@1.0.0/index.d.ts"
		if err := NewBuildMetaDB(fs).Put(build.Path(), encodeBuildMeta(&BuildMeta{TypesOnly: true, Dts: dts})); err != nil {
			t.Fatal(err)
		}
		for _, version := range []string{"", "@latest", "@^1", "@1.0.0"} {
			key := "npm:" + name + "@" + npm.NormalizePackageVersion(strings.TrimPrefix(version, "@"))
			setCacheItem(key, &npm.PackageJSON{Name: name, Version: "1.0.0"}, time.Minute)
			t.Cleanup(func() { deleteCacheItem(key) })
			for _, method := range []string{"GET", "HEAD"} {
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest(method, "http://localhost/"+name+version+"?target=es2022", nil))
				if res.Code != 200 || res.Header().Get("X-TypeScript-Types") != "http://localhost"+dts {
					t.Fatalf("%s %s: HTTP %d, headers=%v, body=%s", method, version, res.Code, res.Header(), res.Body.String())
				}
				want := "public, max-age=120, stale-while-revalidate=86400, stale-if-error=86400"
				if version == "@1.0.0" {
					want = ccImmutable
				}
				if got := res.Header().Get("Cache-Control"); got != want {
					t.Errorf("%s %s: cache policy=%q, want %q", method, version, got, want)
				}
			}
		}
	})

	t.Run("module entry cache policy", func(t *testing.T) {
		const name = "module-cache-test"
		build := &BuildContext{esmPath: EsmPath{PkgName: name, PkgVersion: "1.0.0"}, target: "es2022"}
		defer cacheLRU.Remove(build.Path())
		if err := NewBuildMetaDB(fs).Put(build.Path(), encodeBuildMeta(&BuildMeta{CSSInJS: true, Integrity: "sha384-test"})); err != nil {
			t.Fatal(err)
		}
		for _, version := range []string{"@1.0.0", "", "@latest", "@^1"} {
			key := "npm:" + name + "@" + npm.NormalizePackageVersion(strings.TrimPrefix(version, "@"))
			setCacheItem(key, &npm.PackageJSON{Name: name, Version: "1.0.0"}, time.Minute)
			t.Cleanup(func() { deleteCacheItem(key) })
			for _, query := range []string{"", "&meta", "&css"} {
				for _, method := range []string{"GET", "HEAD"} {
					res := httptest.NewRecorder()
					handler.ServeHTTP(res, httptest.NewRequest(method, "http://localhost/"+name+version+"?target=es2022"+query, nil))
					status := 200
					if query == "&css" {
						status = 302
						if version == "@1.0.0" {
							status = 301
						}
					}
					if res.Code != status {
						t.Fatalf("%s %s%s: HTTP %d, want %d: %s", method, version, query, res.Code, status, res.Body.String())
					}
					want := "public, max-age=120, stale-while-revalidate=86400, stale-if-error=86400"
					if version == "@1.0.0" {
						want = ccImmutable
					}
					if got := res.Header().Get("Cache-Control"); got != want {
						t.Errorf("%s %s%s: cache policy=%q, want %q", method, version, query, got, want)
					}
				}
			}
		}
		for _, query := range []string{"?meta", "?css"} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost/"+name+"@1.0.0"+query, nil))
			if !strings.Contains(res.Header().Get("Vary"), "User-Agent") {
				t.Errorf("%s: missing `Vary: User-Agent`: %v", query, res.Header())
			}
		}
	})
}

func TestCSSEntryRedirectURL(t *testing.T) {
	origin := "https://esm.sh"
	esmPath := EsmPath{
		PkgName:    "@material/web",
		PkgVersion: "2.4.2-nightly.95dd57c.0",
	}

	tests := []struct {
		cssEntry string
		expected string
	}{
		{
			cssEntry: "./labs/gb/components/ripple/ripple.css",
			expected: "https://esm.sh/@material/web@2.4.2-nightly.95dd57c.0/labs/gb/components/ripple/ripple.css",
		},
		{
			cssEntry: "labs/gb/components/ripple/ripple.css",
			expected: "https://esm.sh/@material/web@2.4.2-nightly.95dd57c.0/labs/gb/components/ripple/ripple.css",
		},
	}

	for _, test := range tests {
		// Calling the actual helper function from router.go
		url := getCSSEntryRedirectURL(origin, esmPath, test.cssEntry)
		if url != test.expected {
			t.Errorf("For CSSEntry %q, expected %q, but got %q", test.cssEntry, test.expected, url)
		}
	}
}

func TestVersionedPathNotFoundCache(t *testing.T) {
	useNegativeCache(t)
	previousConfig, previousNpmRC, transport := config, defaultNpmRC, http.DefaultTransport
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() {
		config, defaultNpmRC, http.DefaultTransport = previousConfig, previousNpmRC, transport
		deleteCacheItemsWithPrefix("npm:negative-path-test@")
	})
	fs, _, logger := newPurgeTestEnv(t)
	handler := esmRouter(fs, logger)
	const pkg = "negative-path-test"
	for _, version := range []string{"1.0.0", "2.0.0"} {
		dir := filepath.Join(config.WorkDir, "npm", pkg+"@"+version, "node_modules", pkg)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		for filename, content := range map[string]string{
			"package.json": `{"name":"` + pkg + `","version":"` + version + `","type":"module","types":"./index.d.ts","exports":{".":"./index.js","./conditional":{"development":"./index.js","default":"./absent.js"}}}`,
			"index.js":     "export default 42;",
			"index.d.ts":   "declare const value: number; export default value;",
		} {
			if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if version == "2.0.0" {
			if err := os.WriteFile(filepath.Join(dir, "missing.json"), []byte("{}"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
	})
	paths := []string{"/missing?target=es2022", "/missing.d.ts", "/missing.json", "/missing.css?module", "/conditional?target=es2022"}
	for _, phase := range []string{"cold", "cached"} {
		if phase == "cached" {
			if err := os.RemoveAll(filepath.Join(config.WorkDir, "npm", pkg+"@1.0.0")); err != nil {
				t.Fatal(err)
			}
		}
		for _, subpath := range paths {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost/"+pkg+"@1.0.0"+subpath, nil))
			if res.Code != 404 {
				t.Fatalf("%s %s: HTTP %d: %s", phase, subpath, res.Code, res.Body.String())
			}
		}
		if phase == "cold" {
			for _, suffix := range []string{"@1.0.0/conditional?target=es2022&conditions=development", "@2.0.0/missing.json"} {
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequest("GET", "http://localhost/"+pkg+suffix, nil))
				if res.Code != 200 {
					t.Fatalf("404 blocked another variant/version %s: HTTP %d: %s", suffix, res.Code, res.Body.String())
				}
			}
		}
	}
}

func TestGhRawAssets(t *testing.T) {
	useNegativeCache(t)
	previousConfig, previousNpmRC, transport := config, defaultNpmRC, http.DefaultTransport
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() {
		config, defaultNpmRC, http.DefaultTransport = previousConfig, previousNpmRC, transport
	})
	negativeCache.put("gh-too-large:owner/repo@abcdef0", errRepoTooLarge.Error(), 0)
	fs, err := storage.NewFSStorage(filepath.Join(config.WorkDir, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger := new(log.Logger)
	logger.SetOutput(io.Discard)
	handler := esmRouter(fs, logger)
	for _, test := range []struct {
		name        string
		path        string
		method      string
		status      int
		contentType string
		body        string
	}{
		{"svg", "assets/Alien/alien.svg", "GET", 200, "image/svg+xml; charset=utf-8", "<svg/>"},
		{"escaped path", "assets/Alien%20%231.svg", "GET", 200, "image/svg+xml; charset=utf-8", "<svg/>"},
		{"head", "alien.svg", "HEAD", 200, "image/svg+xml; charset=utf-8", "<svg/>"},
		{"conditional", "alien.svg", "GET", 304, "", ""},
		{"css", "style.css", "GET", 200, ctCSS, "body { color: red }"},
		{"json", "data.json", "GET", 200, ctJSON, "{}"},
		{"source map", "index.js.map", "GET", 200, ctJSON, "{}"},
		{"raw relative asset", "es2022/alien.svg?raw", "GET", 200, "image/svg+xml; charset=utf-8", "<svg/>"},
		{"raw typescript", "index.ts?raw", "GET", 200, ctTypeScript, "export default 1"},
		{"missing", "missing.svg", "GET", 404, "", "Not Found"},
		{"upstream error", "error.svg", "GET", 503, "", "Service Unavailable"},
		{"large content length", "large.svg", "GET", 403, "", "File Too Large"},
		{"large stream", "stream.svg", "GET", 403, "", "File Too Large"},
		{"javascript build", "index.js", "GET", 500, "", "repo is too large"},
		{"types build", "index.d.ts", "GET", 500, "", "Failed to build types: repo is too large"},
		{"json module", "data.json?module", "GET", 500, "", "repo is too large"},
		{"css module", "style.css?module", "GET", 500, "", "repo is too large"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if test.status == 500 || r.URL.Host != "raw.githubusercontent.com" || !strings.HasPrefix(r.URL.Path, "/owner/repo/abcdef0/") {
					t.Errorf("unexpected upstream request: %s", r.URL)
				}
				if test.name == "escaped path" && (r.URL.EscapedPath() != "/owner/repo/abcdef0/assets/Alien%20%231.svg" || r.URL.RawQuery != "") {
					t.Errorf("incorrect escaped path: %s", r.URL)
				}
				if test.name == "raw relative asset" && r.URL.Path != "/owner/repo/abcdef0/alien.svg" {
					t.Errorf("incorrect relative asset path: %s", r.URL)
				}
				if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 30*time.Second {
					t.Error("expected a download deadline")
				}
				res := &http.Response{
					StatusCode:    200,
					Header:        http.Header{"Content-Type": {"text/plain"}, "Etag": {`"asset"`}},
					ContentLength: int64(len(test.body)),
					Body:          io.NopCloser(strings.NewReader(test.body)),
				}
				switch test.name {
				case "conditional":
					if r.Header.Get("If-None-Match") != `"asset"` {
						t.Error("conditional header was not forwarded")
					}
					res.StatusCode = 304
				case "missing", "upstream error":
					res.StatusCode = test.status
				case "large content length":
					res.ContentLength = maxAssetFileSize + 1
				case "large stream":
					res.ContentLength = -1
					res.Body = io.NopCloser(io.LimitReader(zeroReader{}, maxAssetFileSize+1))
				}
				return res, nil
			})
			req := httptest.NewRequest(test.method, "http://localhost/gh/owner/repo@abcdef0/"+test.path, nil)
			if test.name == "conditional" {
				req.Header.Set("If-None-Match", `"asset"`)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != test.status {
				t.Fatalf("expected status %d, got %d: %s", test.status, res.Code, res.Body.String())
			}
			if test.contentType != "" && res.Header().Get("Content-Type") != test.contentType {
				t.Fatalf("unexpected content type: %s", res.Header().Get("Content-Type"))
			}
			if test.status == 200 || test.status == 304 {
				if res.Header().Get("Cache-Control") != ccImmutable || res.Header().Get("Etag") != `"asset"` {
					t.Fatalf("missing cache headers: %v", res.Header())
				}
			}
			body := test.body
			if test.method == "HEAD" {
				body = ""
			}
			if res.Body.String() != body {
				t.Fatalf("unexpected response body: %q", res.Body.String())
			}
			if test.status == 500 && requests != 0 || test.status != 500 && requests != 1 {
				t.Fatalf("unexpected upstream request count: %d", requests)
			}
		})
	}
	http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("redirect made an upstream request: %s", r.URL)
		return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
	})
	for _, test := range []struct{ path, location string }{
		{"es2022/alien.svg", "alien.svg"},
		{"es2022/napi/parser/parser.wasm32-wasi.wasm", "napi/parser/parser.wasm32-wasi.wasm"},
		{"X-ZHJlYWN0QDE4LjMuMQ/es2022/napi/parser/parser.wasm32-wasi.wasm", "napi/parser/parser.wasm32-wasi.wasm"},
		{"es2022/assets/Alien%20%231.svg?key=a%2Bb", "assets/Alien%20%231.svg?key=a%2Bb"},
		{"es2022/data.json?module", "data.json?module"},
	} {
		t.Run("redirect/"+test.path, func(t *testing.T) {
			base := "http://localhost/gh/owner/repo@abcdef0/"
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest("GET", base+test.path, nil))
			if res.Code != 301 || res.Header().Get("Location") != base+test.location {
				t.Fatalf("unexpected redirect: %d %s", res.Code, res.Header().Get("Location"))
			}
			if res.Header().Get("Cache-Control") != ccImmutable {
				t.Fatal("redirect is not immutable")
			}
		})
	}
	if existsDir(filepath.Join(config.WorkDir, "npm", "gh", "owner")) {
		t.Fatal("asset request installed the repository")
	}
}

func TestRouterPathRegressions(t *testing.T) {
	useNegativeCache(t)
	previousConfig, previousNpmRC, transport := config, defaultNpmRC, http.DefaultTransport
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() {
		config, defaultNpmRC, http.DefaultTransport = previousConfig, previousNpmRC, transport
	})
	fs, err := storage.NewFSStorage(filepath.Join(config.WorkDir, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger := new(log.Logger)
	logger.SetOutput(io.Discard)
	handler := esmLegacyRouter(fs, esmRouter(fs, logger))
	http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request: %s", r.URL)
		return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
	})
	const pkg = "asset-url-test"
	dir := filepath.Join(config.WorkDir, "npm", pkg+"@1.0.0", "node_modules", pkg)
	for _, filename := range []string{"package.json", "node/foo.wasm", "b.wasm", "lib/ab.wasm", "x.html", "x.svg", "x.pbf"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, filename)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(filename), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"gh/owner/repo@main", "pr/q@main"} {
		setCacheItem(key, "abcdef0", time.Minute)
		t.Cleanup(func() { deleteCacheItem(key) })
	}
	setCacheItem("npm:react@18", &npm.PackageJSON{Name: "react", Version: "18.3.1"}, time.Minute)
	t.Cleanup(func() { deleteCacheItem("npm:react@18") })

	for _, test := range []struct {
		path, ua string
		status   int
		location string
	}{
		{"/" + pkg + "@1.0.0/node/foo.wasm", "", 200, ""},
		{"/" + pkg + "@1.0.0/es2022/lib/ab.wasm", "", 301, "/" + pkg + "@1.0.0/lib/ab.wasm"},
		{"/" + pkg + "@1.0.0/es2022/x/ab.wasm", "", 301, "/" + pkg + "@1.0.0/lib/ab.wasm"},
		{"/gh/*owner/repo@main/foo.json", "", 302, "/gh/*owner/repo@abcdef0/foo.json"},
		{"/gh/*owner/repo@main", "Deno/2.0.0", 302, "/gh/*owner/repo@abcdef0"},
		{"/pr/*q@main/foo.json", "", 302, "/pr/*q@abcdef0/foo.json"},
		{"/react@18?dev/jsx-runtime", "Deno/2.0.0", 302, "/react@18.3.1/jsx-runtime?dev"},
		{"/+" + strings.Repeat("a", 40) + ".mjs", "", 404, ""},
		{"/v135/react@18.2.0/es2022/../../../../modules/x.mjs", "", 404, ""},
		// a legacy gh path must not be resolved as the npm package `@owner/repo`
		{"/v135/gh/owner/repo@main/foo.json", "", 301, "/gh/owner/repo@main/foo.json"},
		{"/v135/gh/owner/repo@abcdef0/foo.json", "", 301, "/gh/owner/repo@abcdef0/foo.json"},
	} {
		req := httptest.NewRequest("GET", "http://localhost"+test.path, nil)
		req.Header.Set("User-Agent", test.ua)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != test.status {
			t.Fatalf("%s: HTTP %d, want %d: %s", test.path, res.Code, test.status, res.Body.String())
		}
		if test.location != "" && res.Header().Get("Location") != "http://localhost"+test.location {
			t.Fatalf("%s: location=%q, want %q", test.path, res.Header().Get("Location"), test.location)
		}
		if test.status == 200 && res.Body.String() != "node/foo.wasm" {
			t.Fatalf("%s: unexpected body %q", test.path, res.Body.String())
		}
	}

	// package files are untrusted, they must never run as documents on the CDN origin
	for _, test := range []struct{ path, contentType, csp string }{
		{"/" + pkg + "@1.0.0/x.html", "text/html; charset=utf-8", "sandbox"},
		{"/" + pkg + "@1.0.0/x.svg", "image/svg+xml; charset=utf-8", "sandbox"},
		{"/" + pkg + "@1.0.0/x.pbf", "application/x-protobuf", ""},
		{"/" + pkg + "@1.0.0/b.wasm", "application/wasm", ""},
	} {
		req := httptest.NewRequest("GET", "http://localhost"+test.path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		h := res.Header()
		if res.Code != 200 || h.Get("Content-Type") != test.contentType || h.Get("Content-Security-Policy") != test.csp || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s: HTTP %d, headers %v", test.path, res.Code, h)
		}
	}

	// a control char in a build arg would collide with the other args in the build path
	for _, query := range []string{"alias=react:preact/compat%0Adpreact@10", "conditions=x%0Ak", "external=a%0Ar"} {
		req := httptest.NewRequest("GET", "http://localhost/"+pkg+"@1.0.0?"+query, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != 400 {
			t.Fatalf("%s: HTTP %d, want 400: %s", query, res.Code, res.Body.String())
		}
	}
}

func TestWritePathResolutionErrorDeadline(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/react", nil)
	res := httptest.NewRecorder()
	if !writePathResolutionError(res, req, context.DeadlineExceeded, false) {
		t.Fatal("deadline was not handled")
	}
	if res.Code != http.StatusRequestTimeout || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response = HTTP %d, Cache-Control %q", res.Code, res.Header().Get("Cache-Control"))
	}
}

func TestWritePathResolutionErrorLeavesOtherErrorsToCaller(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/react", nil)
	res := httptest.NewRecorder()
	if writePathResolutionError(res, req, errors.New("package metadata unavailable"), false) {
		t.Fatal("non-timeout error was handled")
	}
	if res.Code != http.StatusOK || res.Body.Len() != 0 {
		t.Fatalf("handler wrote HTTP %d with body %q", res.Code, res.Body.String())
	}
}
