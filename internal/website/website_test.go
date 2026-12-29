package website

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	esbuild "github.com/ije/esbuild-internal/api"
)

func TestArchiveLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		size  int64
		kind  byte
	}{
		{"index.html", 101, 0, tar.TypeReg}, {"index.html", 1, MaxSize + 1, tar.TypeReg}, {"index.html", 1, 0, tar.TypeSymlink}, {"../index.html", 1, 0, tar.TypeReg},
	} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for i := range tc.count {
			name := tc.name
			if i > 0 {
				name = fmt.Sprintf("%d.txt", i)
			}
			err := tw.WriteHeader(&tar.Header{Name: name, Size: tc.size, Mode: 0644, Typeflag: tc.kind})
			if err != nil {
				t.Fatal(err)
			}
		}
		tw.Close()
		gz.Close()
		if _, err := ReadArchive(&buf); err == nil {
			t.Fatalf("accepted %v", tc)
		}
	}
}

func TestAppID(t *testing.T) {
	const id = "maple-abc012"
	for _, src := range []string{`<html data-appid="maple-abc012">`, `<!DOCTYPE html><!--page--><HTML LANG=en DATA-APPID='maple-abc012'>`, `<html data-appid=maple-abc012 DATA-APPID=lake-abc012>`} {
		index, err := ParseIndexHTML([]byte(src))
		if err != nil || index.AppID != id {
			t.Fatal(index.AppID, err)
		}
	}
	for _, src := range []string{`<html data-appid>`, `<html data-appid=mine>`, `<meta name="appid" content="mine">`, `<meta name=appid content=maple-abc012><meta name=appid content=lake-abc012>`} {
		if _, err := ParseIndexHTML([]byte(src)); err == nil {
			t.Errorf("accepted invalid appid in %s", src)
		}
	}
	for _, tc := range []struct{ src, legacy, want string }{
		{`<HTML lang="en" title="a>b">`, "", `<HTML data-appid="maple-abc012" lang="en" title="a>b">`},
		{"\ufeff<!DOCTYPE html>\n<head></head>", "", "\ufeff<!DOCTYPE html>\n" + `<html data-appid="maple-abc012"><head></head>`},
		{`<body data-appid="lake-abc012"><template><html data-appid="lake-abc012"></template>`, "", `<html data-appid="maple-abc012"><body data-appid="lake-abc012"><template><html data-appid="lake-abc012"></template>`},
		{`<html lang=en><head><META CONTENT="maple-abc012" NAME="appid"></head>`, id, `<html data-appid="maple-abc012" lang=en><head></head>`},
		{`<meta name="appid" name="maple-abc012"><p>Hello</p>`, id, `<html data-appid="maple-abc012"><p>Hello</p>`},
	} {
		index, err := ParseIndexHTML([]byte(tc.src))
		if err != nil || index.AppID != "" || index.LegacyAppID != tc.legacy {
			t.Fatalf("parse %q: %+v, %v", tc.src, index, err)
		}
		if got := string(index.WithAppID([]byte(tc.src), id)); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestServeFilesPaths(t *testing.T) {
	files := map[string][]byte{"index.html": []byte("home"), "about.html": []byte("about"), "docs/index.html": []byte("docs")}
	res := httptest.NewRecorder()
	ServeFiles(res, httptest.NewRequest("GET", "/docs?version=2", nil), files, 0, nil)
	if res.Code != 302 || res.Header().Get("Location") != "/docs/?version=2" {
		t.Errorf("/docs: %d %s", res.Code, res.Header().Get("Location"))
	}
	for path, want := range map[string]string{"/": "home", "/about": "about", "/docs/": "docs"} {
		res := httptest.NewRecorder()
		ServeFiles(res, httptest.NewRequest("GET", path, nil), files, 0, nil)
		if res.Code != 200 || !strings.Contains(res.Body.String(), want) {
			t.Errorf("%s: %d %s", path, res.Code, res.Body)
		}
	}
}

func TestBuildPinnedJS(t *testing.T) {
	src := []byte("import { a } from \"./util.js\";\nfunction keep() { return a }\nconst lazy = () => import(\"../lazy.mjs\");\n")
	if NeedsBuild("main.js", src, 0) || !NeedsBuild("main.js", src, 2) || NeedsBuild("plain.js", []byte("var x = 1"), 2) {
		t.Fatal("unexpected NeedsBuild result")
	}
	for _, name := range []string{"main.js", "main.mjs"} {
		out, err := Build(t.Context(), name, map[string][]byte{name: src}, 2, TransformOptions{Minify: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		code := string(out)
		if !strings.Contains(code, `"./util.js?rev=2"`) || !strings.Contains(code, `"../lazy.mjs?rev=2"`) || !strings.Contains(code, "function keep()") {
			t.Fatalf("%s: %s", name, code)
		}
	}
}

func TestNeedsBuildModules(t *testing.T) {
	for src, want := range map[string]bool{
		"export * from './a.js'":                             true,
		"// important\n(function(){ module.exports = 1 })()": false,
		"// imported\nvar g = 1":                             false,
		"import('./lazy.js')":                                false,
	} {
		if NeedsBuild("main.js", []byte(src), 1) != want {
			t.Errorf("NeedsBuild(%q) != %v", src, want)
		}
	}
	if !NeedsBuild("a.css", []byte(`@import "./theme.css";`), 1) || NeedsBuild("a.css", []byte(`@import "./theme.css";`), 0) {
		t.Error("unexpected NeedsBuild result for css")
	}
}

func TestBuildPinnedRelease(t *testing.T) {
	files := map[string][]byte{
		"index.html": []byte(`<script type="importmap">{"imports":{"local/":"./lib/"}}</script>`),
		"about.html": []byte(`<script type="importmap">{"imports":{"preact/":"https://esm.sh/preact/","local/":"./lib/"}}</script><script type="module" src="./about.tsx"></script>`),
		"about.tsx":  []byte(`import "local/util.js"; import data from "./data.json" with { type: "json" }; export default () => <p>{data.a}</p>`),
		"style.css":  []byte(`@import "./theme.css"; body { background: url(bg.png) }`),
	}
	out, err := Build(t.Context(), "about.tsx", files, 2, TransformOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"preact/jsx-runtime"`, `"/lib/util.js?rev=2"`, `"./data.json?rev=2"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	out, err = Build(t.Context(), "style.css", files, 2, TransformOptions{}, nil)
	if err != nil || !strings.Contains(string(out), `"./theme.css?rev=2"`) || !strings.Contains(string(out), `bg.png?rev=2`) {
		t.Fatal(string(out), err)
	}
}

func TestPinnedHTML(t *testing.T) {
	page := `<script type="importmap">{"imports":{"app":"./app.js","local/":"./lib/"},"integrity":{"./app.js":"sha384-x"}}</script>` +
		`<script type="module">import "app"; import "local/a.js"; import "./b.js"</script><script>var x = "./c.js"</script>` +
		`<img src="./logo.png" srcset="./a.png 1x, ./b.png 2x"><a href="./about"><link rel="canonical" href="/about.html">`
	out := string(websiteHTML([]byte(page), "/index.html", 3, false))
	for _, want := range []string{`"./app.js?rev=3"`, `"./lib/"`, `"/lib/a.js?rev=3"`, `"./b.js?rev=3"`, `var x = "./c.js"`, `src="./logo.png?rev=3"`, `srcset="./a.png?rev=3 1x, ./b.png?rev=3 2x"`, `href="./about"`, `href="/about.html"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "sha384") {
		t.Error("kept stale integrity", out)
	}
	res := httptest.NewRecorder()
	ServeFiles(res, httptest.NewRequest("GET", "//docs?x=1", nil), map[string][]byte{"docs/index.html": nil}, 0, nil)
	if res.Header().Get("Location") != "/docs/?x=1" {
		t.Error("redirect:", res.Header().Get("Location"))
	}
}

func TestTransformSourceMapFileRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("top-secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.map"), []byte(`{"version":3,"sources":["secret.js"],"sourcesContent":["top-secret"],"names":[],"mappings":"AAAA"}`), 0644); err != nil {
		t.Fatal(err)
	}
	fileURL := "file://" + filepath.ToSlash(dir)
	dataURL := "data:application/json;base64," + base64.StdEncoding.EncodeToString([]byte(`{"version":3,"sources":["`+fileURL+`/secret.txt"],"names":[],"mappings":"AAAA"}`))
	for _, url := range []string{dataURL, fileURL + "/secret.map"} {
		for _, test := range [][2]string{
			{"js", "console.log(1)\n//# sourceMappingURL=" + url},
			{"js", "console.log(1)\n/*# sourceMappingURL=" + url + " */"},
			{"tsx", "console.log(<a />)\n//@ sourceMappingURL=" + url},
			{"css", "a { color: red }\n/*@ sourceMappingURL=" + url + " */"},
			{"css", "a { color: red }\n/*# sourceMappingURL=" + url + " */\nb { background: url(x"},
			{"css", "a { color: red }\n/*# sourceMappingURL=" + url + " */\nb { content: \"x\\"},
		} {
			for _, sourceMap := range []string{"external", "inline"} {
				out, err := Transform(TransformOptions{Lang: test[0], Code: test[1], SourceMap: sourceMap}, nil, 0, esbuild.ESNext)
				if err != nil {
					t.Fatal(err)
				}
				sm := out.Map
				if sourceMap == "inline" {
					_, encoded, _ := strings.Cut(out.Code, "sourceMappingURL=data:application/json;base64,")
					data, _ := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimSpace(encoded), " */"))
					sm = string(data)
				}
				if !strings.Contains(sm, `"mappings"`) || strings.Contains(sm, "top-secret") {
					t.Fatalf("%s: unexpected source map of %q: %s", sourceMap, test[1], sm)
				}
			}
		}
	}
}

func TestTransformInlineSourceMap(t *testing.T) {
	dataURL := "data:application/json;base64," + base64.StdEncoding.EncodeToString([]byte(`{"version":3,"sources":["App.vue"],"sourcesContent":["<template>app</template>"],"names":[],"mappings":"AAAA"}`))
	out, err := Transform(TransformOptions{Lang: "js", Code: "console.log(1)\n//# sourceMappingURL=" + dataURL, SourceMap: "external"}, nil, 0, esbuild.ESNext)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Map, "<template>app</template>") {
		t.Fatalf("unexpected source map: %s", out.Map)
	}
}
