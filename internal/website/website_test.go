package website

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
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
	ServeFiles(res, httptest.NewRequest("GET", "/docs?version=2", nil), files, 0, false, "", nil)
	if res.Code != 302 || res.Header().Get("Location") != "/docs/?version=2" {
		t.Errorf("/docs: %d %s", res.Code, res.Header().Get("Location"))
	}
	for path, want := range map[string]string{"/": "home", "/about": "about", "/docs/": "docs"} {
		res := httptest.NewRecorder()
		ServeFiles(res, httptest.NewRequest("GET", path, nil), files, 0, false, "", nil)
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
