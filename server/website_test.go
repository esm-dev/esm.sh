package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	"github.com/esm-dev/esm.sh/web"
	bolt "go.etcd.io/bbolt"
)

func TestWebsiteDeployment(t *testing.T) {
	enableGitHubOAuth(t)
	config.WebsiteHost = "local"
	store, _, logger := newPurgeTestEnv(t)
	db, err := openWebsiteDB(t.TempDir(), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.close(); err != nil {
			t.Error(err)
		}
	})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.URL.RequestURI()) })
	router := websiteRouter(store, db, logger, next)
	token := func(id int64) string {
		return signGitHubSession(&githubSession{ID: id, Login: fmt.Sprintf("Git-User%d", id), ExpiresAt: time.Now().Add(time.Hour).Unix()})
	}
	call := func(method, url, session string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, body)
		if session != "" {
			req.Header.Set("Authorization", "Bearer "+session)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	if res := call("POST", "/deploy", "", nil); res.Code != 401 {
		t.Fatal(res.Code)
	}
	for _, origin := range []string{"http://esm.sh", "http://local", "http://esm.local", "http://my-box.local"} {
		for _, path := range []string{"/react?rev=1", "/status.json?rev=bad", "/purge?rev=1"} {
			if res := call("GET", origin+path, "", nil); res.Code != 200 || res.Body.String() != path {
				t.Fatal(origin+path, res.Code, res.Body)
			}
		}
	}
	if res := call("GET", "http://unknown-abc123.local/react", "", nil); res.Code != 404 {
		t.Fatal(res.Code, res.Body)
	}
	for _, name := range []string{"", "docs.v2", "-docs", "docs-v2", strings.Repeat("x", 53)} {
		if res := call("POST", "/deploy?name="+name, token(42), nil); res.Code != 400 {
			t.Fatalf("invalid name %q: %d %s", name, res.Code, res.Body)
		}
	}
	reserve := call("POST", "/deploy?name=docsv2", token(42), nil)
	var site struct{ AppID string }
	if err := json.Unmarshal(reserve.Body.Bytes(), &site); reserve.Code != 201 || err != nil || site.AppID != "git-user42-docsv2" {
		t.Fatal(reserve.Body.String(), err)
	}
	if res := call("POST", "/deploy?name=docsv2", token(42), nil); res.Code != 201 || res.Body.String() != reserve.Body.String() {
		t.Fatal(res.Code, res.Body)
	}
	res := call("POST", "/deploy", token(7), nil)
	var generated struct{ AppID string }
	if err := json.Unmarshal(res.Body.Bytes(), &generated); res.Code != 201 || err != nil {
		t.Fatal(res.Code, res.Body, err)
	}
	pair, ok := strings.CutPrefix(generated.AppID, "git-user7-")
	valid := false
	for _, first := range websiteWords {
		if second, found := strings.CutPrefix(pair, first); found && second != first && slices.Contains(websiteWords, second) {
			valid = true
		}
	}
	if !ok || !valid {
		t.Fatalf("invalid generated app ID %q", generated.AppID)
	}
	var purges atomic.Int32
	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Hosts []string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Hosts) != 1 || body.Hosts[0] != site.AppID+".local" {
			t.Error("incorrect Cloudflare host purge", body, err)
		}
		purges.Add(1)
		io.WriteString(w, `{"success":true}`)
	}))
	defer cf.Close()
	previous := cloudflareAPIBaseURL
	cloudflareAPIBaseURL = cf.URL
	t.Cleanup(func() { cloudflareAPIBaseURL = previous })
	config.CloudflareZoneID, config.CloudflareAPIToken = "zone", "token"
	url := "http://" + site.AppID + ".local:8080"
	files := map[string][]byte{
		"index.html": []byte(`<!DOCTYPE html><html data-appid="` + site.AppID + `"><head><script type="importmap">{"imports":{"entry":"./main.ts","lib":"https://example.org/lib.js","pkg/":"https://example.org/pkg/","react/jsx-runtime":"https://esm.sh/react@19/jsx-runtime"},"scopes":{"/main.ts":{"lib":"./dep.js","./dep.js":"https://example.org/dep.js"}}}</script></head><script type="module" src="./main.ts?x=1#ok"></script><link href="/style.css" rel="stylesheet"><script src="https://esm.sh/external.js"></script></html>`),
		"main.ts":    []byte(`import "./dep.js";import "lib";export { value } from "pkg/core";export const load = () => import("lib");console.log("one" as string)`), "dep.js": []byte("export {}"),
		"Button.tsx": []byte(`export function Button() { return <button>ok</button> }`),
		"about.html": []byte("original page"), "404.html": []byte("missing"), "style.css": []byte(".ok{}"), "pic.png": {1, 2, 3},
	}
	preview := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(preview, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	local := web.NewHandler(web.Config{AppDir: preview})
	publish := func(id int64) *httptest.ResponseRecorder {
		data, err := website.Archive(files)
		if err != nil {
			t.Fatal(err)
		}
		return call("POST", "/deploy", token(id), data)
	}
	archive, err := website.Archive(files)
	if err != nil {
		t.Fatal(err)
	}
	if res := call("POST", "/deploy?name=different", token(42), archive); res.Code != 409 {
		t.Fatal(res.Code, res.Body)
	}
	index := files["index.html"]
	files["index.html"] = []byte(`<meta name="appid" content="` + site.AppID + `">`)
	if res := publish(42); res.Code != 400 {
		t.Fatal(res.Code, res.Body.String())
	}
	files["index.html"] = index
	if res := publish(7); res.Code != 403 {
		t.Fatal(res.Code, res.Body.String())
	}
	if res := publish(42); res.Code != 201 || !strings.Contains(res.Body.String(), `"version":1`) {
		t.Fatal(res.Body.String())
	}
	if err := store.Put("website-builds/v2/42/"+site.AppID+"/1/main.ts", strings.NewReader(`import "https://example.org/lib.js"`)); err != nil {
		t.Fatal(err)
	}
	type route struct {
		path            string
		status          int
		contains, cache string
	}
	checkRoutes := func(cases []route) {
		t.Helper()
		for _, tc := range cases {
			res := call("GET", url+tc.path, "", nil)
			if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.contains) || res.Header().Get("Cache-Control") != tc.cache {
				t.Errorf("%s: %d %v %s", tc.path, res.Code, res.Header(), res.Body)
			}
		}
	}
	checkRoutes([]route{
		{"/", 200, `<html data-appid="` + site.AppID + `">`, ccWebsite},
		{"/", 200, "rev=1&amp;x=1#ok", ccWebsite}, {"/", 200, `src="https://esm.sh/external.js"`, ccWebsite},
		{"/", 200, `"entry":"./main.ts?rev=1"`, ccWebsite},
		{"/", 200, `"/main.ts?rev=1":{`, ccWebsite}, {"/", 200, `"./dep.js?rev=1":"https://example.org/dep.js"`, ccWebsite},
		{"/main.ts?rev=1", 200, "./dep.js?rev=1", ccImmutable}, {"/style.css?rev=1", 200, ".ok{}", ccImmutable},
		{"/main.ts?rev=1", 200, `"lib"`, ccImmutable}, {"/main.ts?rev=1", 200, `"pkg/core"`, ccImmutable},
		{"/main.ts?rev=1", 200, `import("lib")`, ccImmutable},
		{"/about", 200, "original page", ccWebsite}, {"/nope", 404, "missing", ccWebsite}, {"/pic.png", 200, string([]byte{1, 2, 3}), ccWebsite},
		{"/main.ts?rev=3", 404, "version not found", ccWebsite},
		{"/@hmr?dev", 404, "missing", ccWebsite}, {"/@hmr-ws?dev", 404, "missing", ccWebsite},
	})
	for path, runtime := range map[string]string{"/": "https://esm.sh/react@19/jsx-runtime", "/Button.tsx": `"react/jsx-runtime"`} {
		withDev := call("GET", url+path+"?dev&rev=1", "", nil)
		production := call("GET", url+path+"?rev=1", "", nil)
		if withDev.Code != 200 || !bytes.Equal(withDev.Body.Bytes(), production.Body.Bytes()) ||
			!strings.Contains(withDev.Body.String(), runtime) ||
			strings.Contains(withDev.Body.String(), "/@hmr") || strings.Contains(withDev.Body.String(), "sourceMappingURL") {
			t.Errorf("expected production output for %s?dev, got %s", path, withDev.Body)
		}
	}
	for _, route := range []string{"/about", "/nope", "/style.css", "/pic.png", "/dep.js"} {
		for _, method := range []string{"GET", "HEAD"} {
			hosted := call(method, url+route, "", nil)
			preview := httptest.NewRecorder()
			local.ServeHTTP(preview, httptest.NewRequest(method, route+"?rev=ignored", nil))
			if preview.Code != hosted.Code || !bytes.Equal(preview.Body.Bytes(), hosted.Body.Bytes()) {
				t.Errorf("%s %s: local response differs from deployment", method, route)
			}
			for _, header := range []string{"Content-Type", "Content-Length", "X-Content-Type-Options"} {
				if preview.Header().Get(header) != hosted.Header().Get(header) {
					t.Errorf("%s %s: %s differs", method, route, header)
				}
			}
		}
	}
	if res := call("HEAD", url+"/main.ts", "", nil); res.Code != 200 || res.Body.Len() != 0 {
		t.Fatal(res.Code, res.Body)
	}
	if res := call("POST", url+"/deploy", token(42), nil); res.Code != 405 {
		t.Fatal(res.Code)
	}
	files["main.ts"] = []byte(`console.log("two")`)
	files["index.html"] = append(files["index.html"], []byte("<h1>New home</h1>")...)
	files["about.html"] = []byte("New about page")
	files["style.css"] = []byte(".new{}")
	delete(files, "pic.png")
	files["404.html"] = []byte("@index.html\n")
	if res := publish(42); res.Code != 201 || !strings.Contains(res.Body.String(), `"version":2`) {
		t.Fatal(res.Body.String())
	}
	if res := call("GET", url+"/main.ts?rev=1", "", nil); !strings.Contains(res.Body.String(), "one") {
		t.Fatal(res.Body.String())
	}
	if res := call("GET", url+"/main.ts", "", nil); !strings.Contains(res.Body.String(), "two") {
		t.Fatal(res.Body.String())
	}
	if res := call("GET", url+"/app/route", "", nil); res.Code != 200 || !strings.Contains(res.Body.String(), "rev=2") || !strings.Contains(res.Body.String(), `<base href="/">`) {
		t.Fatal(res.Body.String())
	}
	if _, err := store.Stat("websites/42/" + site.AppID + "/2.tgz"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if res := publish(42); res.Code != 201 {
				t.Error(res.Body.String())
			}
		})
	}
	wg.Wait()
	if got := purges.Load(); got != 6 {
		t.Errorf("got %d Cloudflare purges for 6 releases", got)
	}
	for version := 3; version <= 6; version++ {
		if _, err := store.Stat(fmt.Sprintf("websites/42/%s/%d.tgz", site.AppID, version)); err != nil {
			t.Fatal(err)
		}
	}
	for range 99 {
		if res := call("POST", "/deploy", token(42), nil); res.Code != 201 {
			t.Fatal(res.Body.String())
		}
	}
	if res := call("POST", "/deploy", token(42), nil); res.Code != 409 {
		t.Fatal(res.Code, res.Body.String())
	}
	if err := store.Put(fmt.Sprintf("websites/42/%s/7.tgz", site.AppID), strings.NewReader("unpublished")); err != nil {
		t.Fatal(err)
	}
	if res := publish(42); res.Code != 201 || !strings.Contains(res.Body.String(), `"version":8`) {
		t.Fatal(res.Code, res.Body)
	}
	if err := db.close(); err != nil {
		t.Fatal(err)
	}
	restored, err := openWebsiteDB(t.TempDir(), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	router = websiteRouter(store, restored, logger, next)
	checkRoutes([]route{
		{"/?rev=1", 200, "rev=1&amp;x=1#ok", ccImmutable},
		{"/?rev=2", 200, "New home", ccImmutable},
		{"/", 200, "rev=8&amp;x=1#ok", ccWebsite},
		{"/about?rev=1", 200, "original page", ccImmutable},
		{"/about?version=1", 200, "New about page", ccWebsite},
		{"/about", 200, "New about page", ccWebsite},
		{"/main.ts?rev=1", 200, "one", ccImmutable},
		{"/style.css?rev=1", 200, ".ok{}", ccImmutable},
		{"/pic.png?rev=1", 200, string([]byte{1, 2, 3}), ccImmutable},
		{"/missing?rev=1", 404, "missing", ccWebsite},
		{"/missing?rev=2", 200, "New home", ccImmutable},
		{"/?rev=7", 404, "version not found", ccWebsite},
		{"/?rev=bad", 400, "invalid version", ccWebsite},
	})
}

func TestWebsiteCompilers(t *testing.T) {
	if os.Getenv("ESM_TEST_WEBSITE_COMPILERS") == "" {
		t.Skip("set ESM_TEST_WEBSITE_COMPILERS=1 to install the compilers")
	}
	oldConfig, oldNpmRC := config, defaultNpmRC
	config, defaultNpmRC = DefaultConfig(), nil
	t.Cleanup(func() { config, defaultNpmRC = oldConfig, oldNpmRC })
	config.WorkDir = t.TempDir()
	store, _, _ := newPurgeTestEnv(t)
	sites := &websiteServer{storage: store}
	files := map[string][]byte{
		"index.html":    []byte(`<script type="importmap">{"imports":{"preact/jsx-runtime":"https://esm.sh/preact/jsx-runtime","vue":"https://esm.sh/vue","svelte/":"https://esm.sh/svelte/"}}</script><main class="sm:grid text-[#abcdef]"></main>`),
		"button.tsx":    []byte(`export default () => <button className="underline" />`),
		"button.vue":    []byte(`<script setup lang="ts">const msg: string = "hello"</script><template><button>{{ msg }}</button></template>`),
		"button.svelte": []byte(`<script>let msg = "hi"</script><button class:italic={msg}>{msg}</button>`),
		"style.css":     []byte(`@import "tailwindcss"; @import "./theme.css";`),
		"theme.css":     []byte(`.custom { color: red; }`),
	}
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	local := web.NewHandler(web.Config{AppDir: dir})
	for name, want := range map[string][]string{"button.tsx": {`"preact/jsx-runtime"`}, "button.vue": {`"vue"`, "button"}, "button.svelte": {`"svelte/internal/client"`, "button"}, "style.css": {".sm\\:grid", ".underline", ".italic", "#abcdef", ".custom"}} {
		t.Run(name, func(t *testing.T) {
			data, err := sites.builtFile(t.Context(), "websites/42/lake-abcdef/1", name, files, 1)
			if err != nil {
				t.Fatal(err)
			}
			preview := httptest.NewRecorder()
			local.ServeHTTP(preview, httptest.NewRequest(http.MethodGet, "/"+name+"?rev=99", nil))
			if preview.Code != 200 || !bytes.Equal(preview.Body.Bytes(), data) {
				t.Errorf("local and hosted %s output differ: local %d\n%s\nhosted\n%s", name, preview.Code, preview.Body, data)
			}
			for _, v := range want {
				if !bytes.Contains(data, []byte(v)) {
					t.Errorf("missing %q in %s", v, data)
				}
			}
		})
	}
}

type failingCreateStore struct{ storage.Storage }

func (failingCreateStore) Create(context.Context, string, []byte) (bool, error) {
	return false, errors.New("storage is down")
}

func TestWebsiteFailedDeployKeepsQuota(t *testing.T) {
	enableGitHubOAuth(t)
	fs, _, logger := newPurgeTestEnv(t)
	store := failingCreateStore{fs}
	db, err := openWebsiteDB(t.TempDir(), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	id, err := db.reserve(42, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := website.Archive(map[string][]byte{"index.html": []byte(`<html data-appid="` + id + `">`)})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/deploy", archive)
	req.Header.Set("Authorization", "Bearer "+signGitHubSession(&githubSession{ID: 42, Login: "user", ExpiresAt: time.Now().Add(time.Hour).Unix()}))
	res := httptest.NewRecorder()
	websiteRouter(store, db, logger, http.NotFoundHandler()).ServeHTTP(res, req)
	if res.Code != 500 {
		t.Fatal(res.Code, res.Body)
	}
	db.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket(websiteMeta).Get([]byte("usage:42")); len(b) == 8 && binary.BigEndian.Uint64(b) != 0 {
			t.Errorf("a failed deploy used %d bytes of quota", binary.BigEndian.Uint64(b))
		}
		return nil
	})
}
