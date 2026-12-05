package web

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalWebsite(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"index.html": "<!doctype html><head></head><h1>home</h1>",
		"about.html": "About", "404.html": "Missing",
		"app.ts": "export const value: number = 42", "style.css": ".foo{}",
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
	check("GET", "/app.ts?version=1", 200, "42")
	check("GET", "/app.ts?version=invalid", 200, "42")
	check("HEAD", "/app.ts", 200, "")
	check("GET", "/style.css", 200, ".foo{}")
	check("POST", "/", 405, "method not allowed")
	check("GET", "/.private.json", 404, "Missing")
	check("GET", "/missing", 404, "Missing")
	if err := os.WriteFile(filepath.Join(dir, "404.html"), []byte("@index.html"), 0644); err != nil {
		t.Fatal(err)
	}
	check("GET", "/nested/route", 200, `<base href="/">`)
	if err := os.WriteFile(filepath.Join(dir, "app.ts"), []byte("export const value: number = 123"), 0644); err != nil {
		t.Fatal(err)
	}
	check("GET", "/app.ts?version=1", 200, "123")
}
