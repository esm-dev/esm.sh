package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/ije/gox/log"
)

const testNpmRegistry = "https://registry.npmjs.org/"

func newTestNpmRC() *NpmRC {
	return &NpmRC{globalRegistry: &NpmRegistry{NpmRegistryConfig: NpmRegistryConfig{Registry: testNpmRegistry}}}
}

func newPurgeTestEnv(t *testing.T) (storage.Storage, *BuildMetaDB, *log.Logger) {
	t.Helper()
	fs, err := storage.NewFSStorage(filepath.Join(t.TempDir(), "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger, err := log.New("")
	if err != nil {
		t.Fatal(err)
	}
	logger.SetOutput(io.Discard)
	return fs, NewBuildMetaDB(fs), logger
}

func TestPurgePackageCache(t *testing.T) {
	useNegativeCache(t)
	fs, metaDB, logger := newPurgeTestEnv(t)
	esm := EsmPath{PkgName: "example", PkgVersion: "1.0.0"}
	negativeKeys := []string{"404:" + testNpmRegistry + "example@latest", "404-path:example@1.0.0/raw:missing.json", "npm-too-large:" + testNpmRegistry + "example@1.0.0"}
	for _, key := range negativeKeys {
		negativeCache.put(key, "not found", 0)
	}
	negativeCache.put("npm-too-large:"+testNpmRegistry+"example@1.0.01", "too large", 0)

	// seed build outputs, types, metadata, resolution caches and the local store
	for _, key := range []string{
		"modules/example@1.0.0/es2022/example.mjs",
		"modules/example@1.0.0/es2022/example.mjs.map",
		"modules/example@1.0.0/esnext/example.mjs",
		"modules/example@1.0.0/ea/es2022/example.mjs",
		"types/example@1.0.0/index.d.ts",
	} {
		if err := fs.Put(key, io.NopCloser(strings.NewReader("x"))); err != nil {
			t.Fatal(err)
		}
	}
	buildPath := "/example@1.0.0/es2022/example.mjs"
	if err := metaDB.Put(buildPath, encodeBuildMeta(&BuildMeta{Dts: "/example@1.0.0/es2022/index.d.ts"})); err != nil {
		t.Fatal(err)
	}
	// the external-all build is keyed by its original (un-normalized) URL path
	externalAllBuildPath := "/*example@1.0.0/es2022/example.mjs"
	if err := metaDB.Put(externalAllBuildPath, encodeBuildMeta(&BuildMeta{})); err != nil {
		t.Fatal(err)
	}
	setCacheItem("npm:example@latest", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	setCacheItem("npm:example@1.0.0", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	// a raw semver range and the registry-scoped date cache must be dropped too
	setCacheItem("npm:example@^1.0.0", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	setCacheItem(testNpmRegistry+"example@date=2024-01-01", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	setCacheItem(testNpmRegistry+"example@1.0.0", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	// a sibling package sharing a name prefix must survive
	setCacheItem("npm:example-extra@1.0.0", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)

	oldWorkDir := config.WorkDir
	config.WorkDir = filepath.Join(t.TempDir(), "esmd")
	defer func() { config.WorkDir = oldWorkDir }()
	installDir := filepath.Join(config.WorkDir, "npm", esm.PackageId())
	if err := os.MkdirAll(filepath.Join(installDir, "node_modules", esm.PkgName), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "node_modules", esm.PkgName, "package.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}

	resp, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, true, "https://esm.sh", "/example@1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Package != "example" || resp.Version != "1.0.0" {
		t.Fatalf("unexpected purge response identity: %+v", resp)
	}
	if resp.Rebuild != "https://esm.sh/example@1.0.0" {
		t.Fatalf("rebuild = %q", resp.Rebuild)
	}
	if resp.ResolutionOnly {
		t.Fatal("expected an exact-version purge, not a resolution-only refresh")
	}

	// all build outputs and types must be gone
	for _, key := range []string{
		"modules/example@1.0.0/es2022/example.mjs",
		"modules/example@1.0.0/es2022/example.mjs.map",
		"modules/example@1.0.0/esnext/example.mjs",
		"modules/example@1.0.0/ea/es2022/example.mjs",
		"types/example@1.0.0/index.d.ts",
	} {
		if _, _, err := fs.Get(key); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("expected %s to be purged, got err=%v", key, err)
		}
	}
	// the build metadata of both the plain and the external-all build must be gone
	for _, key := range []string{buildPath, externalAllBuildPath} {
		if _, err := metaDB.Get(key); err == nil {
			t.Fatalf("expected build metadata %s to be purged", key)
		}
	}
	// every resolution cache of the package must be invalidated: the exact
	// version, the bare-name/dist-tag entry, the raw semver range and the
	// registry-scoped date cache
	for _, key := range []string{
		"npm:example@1.0.0",
		"npm:example@latest",
		"npm:example@^1.0.0",
		testNpmRegistry + "example@date=2024-01-01",
		testNpmRegistry + "example@1.0.0",
	} {
		if _, ok := getCacheItem(key); ok {
			t.Fatalf("expected cache key %s to be purged", key)
		}
		if !slices.Contains(resp.CacheKeys, key) {
			t.Fatalf("expected cache key %s in the purge report, got %v", key, resp.CacheKeys)
		}
	}
	// a sibling package sharing a name prefix must survive
	if _, ok := getCacheItem("npm:example-extra@1.0.0"); !ok {
		t.Fatal("expected a sibling package cache to survive")
	}
	// the local npm store copy must be removed
	for _, key := range negativeKeys {
		if negativeCache.get(key) != "" || !slices.Contains(resp.CacheKeys, key) {
			t.Fatalf("negative cache record was not purged: %s", key)
		}
	}
	if negativeCache.get("npm-too-large:"+testNpmRegistry+"example@1.0.01") == "" {
		t.Fatal("purge removed another version's size record")
	}
	if _, err := os.Lstat(installDir); !os.IsNotExist(err) {
		t.Fatalf("expected install dir %s to be removed, got err=%v", installDir, err)
	}
}

func TestPurgePackageCacheScoped(t *testing.T) {
	fs, metaDB, logger := newPurgeTestEnv(t)
	esm := EsmPath{PkgName: "@scope/pkg", PkgVersion: "1.0.0"}
	setCacheItem("npm:@scope/pkg@latest", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	// the external-all build of a scoped package is stored under `@scope/ea/...`,
	// which no longer nests under the plain `@scope/pkg@1.0.0/` prefix
	for _, key := range []string{
		"modules/@scope/pkg@1.0.0/es2022/pkg.mjs",
		"modules/@scope/ea/pkg@1.0.0/es2022/pkg.mjs",
	} {
		if err := fs.Put(key, io.NopCloser(strings.NewReader("x"))); err != nil {
			t.Fatal(err)
		}
	}
	buildPath := "/@scope/pkg@1.0.0/es2022/pkg.mjs"
	externalAllBuildPath := "/*@scope/pkg@1.0.0/es2022/pkg.mjs"
	for _, key := range []string{buildPath, externalAllBuildPath} {
		if err := metaDB.Put(key, encodeBuildMeta(&BuildMeta{})); err != nil {
			t.Fatal(err)
		}
	}

	resp, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, true, "", "/@scope/pkg@1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"modules/@scope/pkg@1.0.0/es2022/pkg.mjs",
		"modules/@scope/ea/pkg@1.0.0/es2022/pkg.mjs",
		normalizeMetaStoreKey(buildPath),
		normalizeMetaStoreKey(externalAllBuildPath),
	} {
		if !slices.Contains(resp.Purged, key) {
			t.Fatalf("expected %s in purged list, got: %v", key, resp.Purged)
		}
	}
	if !slices.Contains(resp.CacheKeys, "npm:@scope/pkg@latest") {
		t.Fatalf("expected the dist-tag resolution in cache keys, got: %v", resp.CacheKeys)
	}
	for _, key := range []string{
		"modules/@scope/pkg@1.0.0/es2022/pkg.mjs",
		"modules/@scope/ea/pkg@1.0.0/es2022/pkg.mjs",
	} {
		if _, _, err := fs.Get(key); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("expected %s to be purged, got err=%v", key, err)
		}
	}
	for _, key := range []string{buildPath, externalAllBuildPath} {
		if _, err := metaDB.Get(key); err == nil {
			t.Fatalf("expected build metadata %s to be purged", key)
		}
	}
}

func TestPurgeFloatingSpecifier(t *testing.T) {
	fs, metaDB, logger := newPurgeTestEnv(t)
	// `@main` is resolved to its commit before the purge runs, but a floating
	// specifier only refreshes the resolution and keeps the existing build.
	esm := EsmPath{PkgName: "user/repo", PkgVersion: "abc1234", GhPrefix: true}
	setCacheItem("gh/user/repo@main", "ref", time.Minute)
	setCacheItem("gh/user/repo@abc1234", "ref", time.Minute)
	if err := fs.Put("modules/gh/user/repo@abc1234/es2022/repo.mjs", io.NopCloser(strings.NewReader("x"))); err != nil {
		t.Fatal(err)
	}
	buildPath := "/gh/user/repo@abc1234/es2022/repo.mjs"
	if err := metaDB.Put(buildPath, encodeBuildMeta(&BuildMeta{})); err != nil {
		t.Fatal(err)
	}

	resp, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, false, "https://esm.sh", "/gh/user/repo@main")
	if err != nil {
		t.Fatal(err)
	}
	if !resp.ResolutionOnly {
		t.Fatal("expected a resolution-only refresh for a floating specifier")
	}
	if resp.Rebuild != "https://esm.sh/gh/user/repo@main" {
		t.Fatalf("rebuild = %q", resp.Rebuild)
	}
	if len(resp.Purged) != 0 {
		t.Fatalf("expected no artifacts to be removed, got %v", resp.Purged)
	}
	// the build and its metadata must survive
	f, _, err := fs.Get("modules/gh/user/repo@abc1234/es2022/repo.mjs")
	if err != nil {
		t.Fatalf("expected the build to survive a floating purge, got %v", err)
	}
	f.Close()
	if _, err := metaDB.Get(buildPath); err != nil {
		t.Fatalf("expected the build metadata to survive a floating purge, got %v", err)
	}
	// the ref resolution (`@main`) and its resolved commit are both dropped
	for _, key := range []string{"gh/user/repo@main", "gh/user/repo@abc1234"} {
		if _, ok := getCacheItem(key); ok {
			t.Fatalf("expected cache key %s to be purged", key)
		}
		if !slices.Contains(resp.CacheKeys, key) {
			t.Fatalf("expected cache key %s in the purge report, got %v", key, resp.CacheKeys)
		}
	}
}

func enableGitHubOAuth(t *testing.T) {
	t.Helper()
	previous := *config
	config.GitHubClientID, config.GitHubClientSecret = "client-id", "client-secret"
	t.Cleanup(func() { *config = previous })
}

func TestGitHubSession(t *testing.T) {
	enableGitHubOAuth(t)
	oldSecret := config.GitHubClientSecret
	config.GitHubClientSecret = "test-secret"
	defer func() { config.GitHubClientSecret = oldSecret }()

	session := &githubSession{ID: 42, Login: "octocat", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	value := signGitHubSession(session)
	if got := parseGitHubSession(value); got == nil || got.Login != "octocat" {
		t.Fatalf("expected a valid session, got %+v", got)
	}

	// a tampered signature must be rejected
	tampered := []byte(value)
	tampered[len(tampered)-1] ^= 1
	if parseGitHubSession(string(tampered)) != nil {
		t.Fatal("expected a tampered session to be rejected")
	}
	// an expired session must be rejected
	expired := signGitHubSession(&githubSession{ID: 42, Login: "octocat", ExpiresAt: time.Now().Unix()})
	if parseGitHubSession(expired) != nil {
		t.Fatal("expected an expired session to be rejected")
	}
	// a session signed with another secret must be rejected
	config.GitHubClientSecret = "other-secret"
	if parseGitHubSession(value) != nil {
		t.Fatal("expected a session signed with another secret to be rejected")
	}
}

func TestGitHubLogin(t *testing.T) {
	enableGitHubOAuth(t)
	config.CdnOrigin = "https://esm.sh"
	oldTokenURL, oldUserURL := githubOAuthTokenURL, githubUserAPIURL
	t.Cleanup(func() { githubOAuthTokenURL, githubUserAPIURL = oldTokenURL, oldUserURL })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if r.FormValue("redirect_uri") != "https://esm.sh/_auth" || r.FormValue("code") != "abc" {
				t.Error("incorrect OAuth code exchange")
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"token"}`))
		case "/user":
			if r.Header.Get("Authorization") != "Bearer token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"id":42,"login":"octocat"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	githubOAuthTokenURL = server.URL + "/token"
	githubUserAPIURL = server.URL + "/user"

	store, _, logger := newPurgeTestEnv(t)
	handler := esmRouter(store, logger)
	request := func(method, path string, cookie *http.Cookie, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://esm.sh"+path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Error("cacheable login response")
		}
		return res
	}
	start := request("GET", "/_auth", nil, "")
	redirect, err := start.Result().Location()
	if err != nil || start.Code != 302 || !strings.HasPrefix(redirect.String(), githubOAuthAuthorizeURL+"?") || redirect.Query().Get("redirect_uri") != "https://esm.sh/_auth" {
		t.Fatalf("invalid OAuth redirect: %v", redirect)
	}
	cookies := start.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != githubStateCookie || cookies[0].Path != "/_auth" || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatal("expected a private OAuth state cookie on /_auth")
	}
	state := redirect.Query().Get("state")
	if state == "" || state != cookies[0].Value {
		t.Fatal("missing OAuth state")
	}
	if res := request("GET", "/_auth?code=abc&state=wrong", cookies[0], ""); res.Code != 400 {
		t.Fatal("expected an invalid state error", res.Code)
	}
	if res := request("GET", "/_auth?error=access_denied&state="+state, cookies[0], ""); res.Code != 400 {
		t.Fatal("expected an OAuth denial", res.Code)
	}
	const lifetime = 30 * 24 * time.Hour
	earliestExpiry := time.Now().Add(lifetime).Unix()
	res := request("GET", "/_auth?code=abc&state="+state, cookies[0], "")
	_, token, _ := strings.Cut(strings.TrimSpace(res.Body.String()), "\n")
	session := parseGitHubSession(token)
	if res.Code != 200 || session == nil || session.ID != 42 || session.Login != "octocat" {
		t.Fatal("expected a signed login token for GitHub user 42")
	}
	if session.ExpiresAt < earliestExpiry || session.ExpiresAt > time.Now().Add(lifetime).Unix() {
		t.Fatalf("expected a 30-day token, got expiry %v", time.Unix(session.ExpiresAt, 0))
	}
	if expired := res.Result().Cookies(); len(expired) != 1 || expired[0].Name != githubStateCookie || expired[0].MaxAge != -1 {
		t.Fatal("expected the OAuth state cookie to be cleared")
	}
	if res := request("GET", "/_auth", nil, "Bearer "+token); res.Code != 200 || !strings.Contains(res.Body.String(), `"login":"octocat"`) {
		t.Fatal("login did not validate the token", res.Code)
	}
	if res := request("GET", "/_auth", nil, "Bearer invalid"); res.Code != 401 || !strings.Contains(res.Body.String(), `"login":"/_auth"`) {
		t.Fatal("expected an invalid token error with the sign-in URL", res.Code, res.Body)
	}

	if res := request("GET", "/_auth/verify", nil, ""); res.Code != 400 {
		t.Fatal("expected a missing login code error")
	}
	if res := request("POST", "/_auth/cli?code=", nil, ""); res.Code != 400 {
		t.Fatal("started a new login for an empty polling code")
	}
	for _, callback := range []string{"code=abc", "error=access_denied"} {
		t.Run(callback, func(t *testing.T) {
			start := request("POST", "/_auth/cli", nil, "")
			var attempt struct{ ID, Secret, Code string }
			if start.Code != 201 || json.Unmarshal(start.Body.Bytes(), &attempt) != nil || attempt.ID == "" || attempt.Secret == "" || len(attempt.Code) != 9 {
				t.Fatal("failed to start CLI login")
			}
			signIn, poll := "/_auth/verify?code="+attempt.ID, "/_auth/cli?code="+attempt.ID
			bearer := "Bearer " + attempt.Secret
			if res := request("POST", poll, nil, bearer); res.Code != 200 || !strings.Contains(res.Body.String(), `"pending":true`) {
				t.Fatal("login should be pending")
			}
			link := httptest.NewRequest("GET", "https://esm.sh"+signIn, nil)
			link.Header.Set("Sec-Fetch-User", "?1")
			link.Header.Set("Sec-Fetch-Site", "cross-site")
			blocked := httptest.NewRecorder()
			handler.ServeHTTP(blocked, link)
			if blocked.Code != 403 {
				t.Fatal("accepted a login started by another site")
			}
			form := request("GET", signIn, nil, "")
			if form.Code != 200 || !strings.Contains(form.Body.String(), `name="user_code"`) || !strings.Contains(form.Body.String(), `name="code" value="`+attempt.ID+`"`) {
				t.Fatal("expected the form to keep the session ID and ask for the CLI code")
			}
			if res := request("GET", signIn+"&user_code=wrong", nil, ""); res.Code != 403 {
				t.Fatal("accepted a wrong CLI code")
			}
			signInRes := request("GET", signIn+"&user_code="+strings.ToLower(attempt.Code), nil, "")
			redirect, err := signInRes.Result().Location()
			cookies := signInRes.Result().Cookies()
			if err != nil || signInRes.Code != 302 || !strings.HasPrefix(redirect.String(), githubOAuthAuthorizeURL+"?") ||
				redirect.Query().Get("prompt") != "select_account" || len(cookies) != 1 || redirect.Query().Get("state") != cookies[0].Value {
				t.Fatal("expected the confirmed login to redirect to GitHub with OAuth state")
			}
			path := "/_auth?" + callback + "&state=" + cookies[0].Value
			if res := request("GET", path, nil, ""); res.Code != 400 {
				t.Fatal("accepted callback without the browser cookie")
			}
			if callback == "code=abc" {
				offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if res := request("GET", "/_auth?error=access_denied&state="+cookies[0].Value, cookies[0], ""); res.Code != 409 {
						t.Error("second callback interrupted the exchange")
					}
					if !strings.Contains(request("POST", poll, nil, bearer).Body.String(), `"pending":true`) {
						t.Error("poll during exchange should still be pending")
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer offline.Close()
				githubOAuthTokenURL = offline.URL
				failed := request("GET", path, cookies[0], "")
				githubOAuthTokenURL = server.URL + "/token"
				if failed.Code != 502 || !strings.Contains(request("POST", poll, nil, bearer).Body.String(), `"pending":true`) {
					t.Fatal("failed exchange must allow a retry")
				}
			}
			browser := request("GET", path, cookies[0], "")
			if res := request("GET", signIn, nil, ""); res.Code != 409 {
				t.Fatal("reopened a completed login before collection")
			}
			if res := request("GET", "/_auth?error=access_denied&state="+cookies[0].Value, cookies[0], ""); res.Code != 409 {
				t.Fatal("a later callback could change the result")
			}
			if res := request("POST", poll, nil, "Bearer "+attempt.ID); res.Code != 401 {
				t.Fatal("accepted the public login ID as a polling secret")
			}
			res := request("POST", poll, nil, bearer)
			if callback == "code=abc" {
				var result struct{ Login, Token string }
				if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil || result.Login != "octocat" {
					t.Fatal("failed to collect the CLI login")
				}
				if session := parseGitHubSession(result.Token); session == nil || session.ID != 42 {
					t.Fatal("invalid CLI token")
				}
				if browser.Code != 200 || !strings.Contains(browser.Body.String(), "Signed in as octocat") || strings.Contains(browser.Body.String(), result.Token) {
					t.Fatal("invalid browser confirmation")
				}
			} else if browser.Code != 400 || res.Code != 403 {
				t.Fatal("expected the browser and CLI to report the denial")
			}
			if res := request("POST", poll, nil, bearer); res.Code != 410 {
				t.Fatal("collected a login twice")
			}
			if res := request("GET", signIn, nil, ""); res.Code != 410 {
				t.Fatal("reused an expired login link")
			}
		})
	}
}

func TestCloudflarePurge(t *testing.T) {
	oldZone, oldToken, oldBase := config.CloudflareZoneID, config.CloudflareAPIToken, cloudflareAPIBaseURL
	oldWorkDir := config.WorkDir
	defer func() {
		config.CloudflareZoneID, config.CloudflareAPIToken, cloudflareAPIBaseURL = oldZone, oldToken, oldBase
		config.WorkDir = oldWorkDir
	}()
	config.CloudflareZoneID = "zone"
	config.CloudflareAPIToken = "token"
	config.WorkDir = t.TempDir()

	var requests []map[string][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/client/v4/zones/zone/purge_cache" {
			t.Errorf("unexpected cloudflare request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected cloudflare request headers")
		}
		var body map[string][]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests = append(requests, body)
		if len(requests)%2 == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"success":false}`))
			return
		}
		w.Write([]byte(`{"success":true}`))
	}))
	defer server.Close()
	cloudflareAPIBaseURL = server.URL

	for _, test := range []struct {
		esm    EsmPath
		origin string
		want   []string
	}{
		{EsmPath{PkgName: "example", PkgVersion: "1.0.0"}, "https://esm.sh", []string{"esm.sh/example@1.0.0", "esm.sh/*example@1.0.0"}},
		{EsmPath{PkgName: "x-example", PkgVersion: "1.0.0"}, "http://cdn.example.com", []string{"cdn.example.com/x-example@1.0.0", "cdn.example.com/*x-example@1.0.0"}},
		{EsmPath{PkgName: "@scope/pkg", PkgVersion: "1.0.0"}, "https://esm.sh", []string{"esm.sh/@scope/pkg@1.0.0", "esm.sh/*@scope/pkg@1.0.0"}},
		{EsmPath{PkgName: "user/repo", PkgVersion: "abc1234", GhPrefix: true}, "https://esm.sh", []string{"esm.sh/gh/user/repo@abc1234", "esm.sh/*gh/user/repo@abc1234"}},
		{EsmPath{PkgName: "@scope/pkg", PkgVersion: "abc1234", PrPrefix: true}, "https://esm.sh", []string{"esm.sh/pr/@scope/pkg@abc1234", "esm.sh/*pr/@scope/pkg@abc1234"}},
	} {
		t.Run(test.esm.PackageId(), func(t *testing.T) {
			requests = nil
			fs, metaDB, logger := newPurgeTestEnv(t)
			pkgId := test.esm.PackageId()
			for _, key := range []string{
				"modules/" + pkgId + "/es2022/pkg.mjs",
				"modules/" + pkgId + "/X-abc/es2022/pkg.mjs",
				"modules/" + pkgId + "/X-" + strings.Repeat("a", 50) + "/es2022/pkg.mjs",
				"modules/*" + pkgId + "/es2022/pkg.mjs",
				"types/" + pkgId + "/index.d.ts",
			} {
				if err := fs.Put(normalizeSavePath(key), strings.NewReader("x")); err != nil {
					t.Fatal(err)
				}
			}
			for attempt := 0; attempt < 2; attempt++ {
				resp, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, test.esm, true, test.origin, "/"+pkgId)
				if err != nil {
					t.Fatal(err)
				}
				if (len(resp.Purged) == 0) != (attempt == 1) {
					t.Fatalf("unexpected artifacts on purge attempt %d: %v", attempt, resp.Purged)
				}
			}
			if len(requests) != 2 {
				t.Fatalf("expected both the initial purge and retry, got %d requests", len(requests))
			}
			for _, body := range requests {
				if len(body) != 1 || !slices.Equal(body["prefixes"], test.want) {
					t.Errorf("Cloudflare purge body = %v, want prefixes %v", body, test.want)
				}
			}
		})
	}
}

func TestCloudflarePurgeResponse(t *testing.T) {
	oldZone, oldToken, oldBase := config.CloudflareZoneID, config.CloudflareAPIToken, cloudflareAPIBaseURL
	defer func() {
		config.CloudflareZoneID, config.CloudflareAPIToken, cloudflareAPIBaseURL = oldZone, oldToken, oldBase
	}()
	config.CloudflareZoneID = "zone"
	config.CloudflareAPIToken = "token"

	for _, test := range []struct {
		name    string
		status  int
		body    string
		success bool
	}{
		{"success", 200, `{"success":true}`, true},
		{"api error", 200, `{"success":false,"errors":[{"message":"purge failed"}]}`, false},
		{"rate limited", 429, `{"success":false}`, false},
		{"http error", 500, `{"success":true}`, false},
		{"invalid json", 200, `<html>upstream error</html>`, false},
		{"missing success", 200, `{}`, false},
		{"empty body", 204, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				w.Write([]byte(test.body))
			}))
			defer server.Close()
			cloudflareAPIBaseURL = server.URL

			logger, err := log.New("")
			if err != nil {
				t.Fatal(err)
			}
			var output strings.Builder
			logger.SetOutput(&output)
			logger.SetLevelByName("debug")
			purgeCloudflareCache(logger, "https://esm.sh", "example@1.0.0")
			if !strings.Contains(output.String(), "Cloudflare purge:") || strings.Contains(output.String(), "evicted") != test.success {
				t.Fatalf("unexpected Cloudflare purge log: %s", output.String())
			}
		})
	}
}

func TestPurgeRejectsUnsafePackage(t *testing.T) {
	oldWorkDir := config.WorkDir
	config.WorkDir = filepath.Join(t.TempDir(), "work")
	t.Cleanup(func() { config.WorkDir = oldWorkDir })
	fs, metaDB, logger := newPurgeTestEnv(t)
	victim := filepath.Join(filepath.Dir(config.WorkDir), "victim@abc1234")
	if err := os.MkdirAll(victim, 0755); err != nil {
		t.Fatal(err)
	}
	esm := EsmPath{PkgName: "../../../victim", PkgVersion: "abc1234", PrPrefix: true}
	if _, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, true, "", "/pr/../../../victim@abc1234"); err == nil {
		t.Error("expected an invalid package error")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("directory outside npm store was removed: %v", err)
	}
	for _, pathname := range []string{"/pr/../../../victim@abc1234", "/pkg.pr.new/../victim@abc1234", "/pr/@scope/../victim@abc1234", "/pr/pkg\\..\\victim@abc1234"} {
		if _, _, _, _, _, err := parseEsmPathContext(context.Background(), newTestNpmRC(), pathname); err == nil {
			t.Errorf("accepted unsafe path %q", pathname)
		}
	}
}

func TestPurgeAllBuildMetadata(t *testing.T) {
	oldWorkDir := config.WorkDir
	config.WorkDir = t.TempDir()
	t.Cleanup(func() { config.WorkDir = oldWorkDir })
	for _, esm := range []EsmPath{
		{PkgName: "purge-meta", PkgVersion: "1.0.0"},
		{PkgName: "@scope/purge-meta", PkgVersion: "1.0.0"},
		{PkgName: "user/purge-meta", PkgVersion: "abc1234", GhPrefix: true},
		{PkgName: "@scope/purge-meta", PkgVersion: "abc1234", PrPrefix: true},
		{PkgName: "user/repo/@scope/purge-meta", PkgVersion: "abc1234", PrPrefix: true},
	} {
		t.Run(esm.PackageId(), func(t *testing.T) {
			fs, metaDB, logger := newPurgeTestEnv(t)
			pkgId := esm.PackageId()
			paths := []string{
				"/" + pkgId + "/X-" + strings.Repeat("a", 50) + "/es2022/pkg.mjs",
				"/*" + pkgId + "/es2022/pkg.mjs",
				"/" + pkgId + "/es2022/types-only.mjs",
				"/" + pkgId + "/es2022/redirect.mjs",
			}
			for i, key := range paths {
				if i < 2 {
					if err := fs.Put(normalizeSavePath("modules"+key), strings.NewReader("module")); err != nil {
						t.Fatal(err)
					}
				}
				if err := metaDB.Put(key, encodeBuildMeta(&BuildMeta{TypesOnly: i == 2})); err != nil {
					t.Fatal(err)
				}
				build := &BuildContext{path: key, metaDB: metaDB}
				if _, ok, err := build.Exists(); err != nil || !ok {
					t.Fatalf("missing seeded metadata: %v", err)
				}
				t.Cleanup(func() { cacheLRU.Remove(key) })
			}
			sibling := "/" + pkgId + "-other/es2022/pkg.mjs"
			if err := metaDB.Put(sibling, encodeBuildMeta(&BuildMeta{})); err != nil {
				t.Fatal(err)
			}
			if _, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, true, "", "/"+pkgId); err != nil {
				t.Fatal(err)
			}
			for _, key := range paths {
				build := &BuildContext{path: key, metaDB: metaDB}
				if _, ok, err := build.Exists(); err != nil || ok {
					t.Errorf("cached metadata survived purge: %s (%v)", key, err)
				}
				if _, err := NewBuildMetaDB(fs).Get(key); !errors.Is(err, storage.ErrNotFound) {
					t.Errorf("persisted metadata survived purge: %s (%v)", key, err)
				}
			}
			if _, err := NewBuildMetaDB(fs).Get(sibling); err != nil {
				t.Fatalf("sibling metadata was removed: %v", err)
			}
		})
	}
}

func TestPurgeLegacyMetadata(t *testing.T) {
	oldWorkDir := config.WorkDir
	config.WorkDir = t.TempDir()
	t.Cleanup(func() { config.WorkDir = oldWorkDir })
	fs, metaDB, logger := newPurgeTestEnv(t)
	esm := EsmPath{PkgName: "purge-legacy", PkgVersion: "1.0.0"}
	paths := []string{
		"/purge-legacy@1.0.0/es2022/warm.mjs",
		"/*purge-legacy@1.0.0/X-" + strings.Repeat("a", 50) + "/es2022/cold.mjs",
	}
	for _, key := range paths {
		hash := sha256.Sum256([]byte(key))
		if err := fs.Put("meta/"+hex.EncodeToString(hash[:]), strings.NewReader(string(encodeBuildMeta(&BuildMeta{})))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := metaDB.Get(paths[0]); err != nil {
		t.Fatalf("legacy metadata was not reused: %v", err)
	}
	if _, err := fs.Stat(normalizeMetaStoreKey(paths[0])); err != storage.ErrNotFound {
		t.Fatalf("legacy metadata was written back: %v", err)
	}
	if _, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, true, "", "/purge-legacy@1.0.0"); err != nil {
		t.Fatal(err)
	}
	for _, key := range paths {
		if _, err := NewBuildMetaDB(fs).Get(key); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("legacy metadata survived purge and restart: %s (%v)", key, err)
		}
	}
	if err := metaDB.Put(paths[0], encodeBuildMeta(&BuildMeta{ExportDefault: true})); err != nil {
		t.Fatal(err)
	}
	if _, err := NewBuildMetaDB(fs).Get(paths[0]); err != nil {
		t.Fatalf("purge marker blocked new metadata: %v", err)
	}
}

func TestPurgeDuringInstallMiss(t *testing.T) {
	useNegativeCache(t)
	previous, transport := config, http.DefaultTransport
	config = &Config{WorkDir: t.TempDir(), NpmQueryCacheTTL: 60}
	t.Cleanup(func() { config, http.DefaultTransport = previous, transport })
	rc := newTestNpmRC()
	fs, metaDB, logger := newPurgeTestEnv(t)
	for _, esm := range []EsmPath{
		{PkgName: "purge-tarball", PkgVersion: "1.0.0"},
		{PkgName: "owner/repo", PkgVersion: "abc1234", GhPrefix: true},
		{PkgName: "purge-preview", PkgVersion: "abc1234", PrPrefix: true},
	} {
		if !esm.GhPrefix && !esm.PrPrefix {
			setCacheItem("npm:"+esm.PackageId(), &npm.PackageJSON{
				Name: esm.PkgName, Version: esm.PkgVersion, Dist: npm.NpmPackageDist{Tarball: npmRegistry + "purge-tarball.tgz"},
			}, time.Minute)
		}
		http.DefaultTransport = ghTestTransport(func(*http.Request) (*http.Response, error) {
			if _, err := purgePackageCache(rc, metaDB, fs, logger, esm, false, "", ""); err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: 404, Body: http.NoBody}, nil
		})
		if _, err := rc.installPackage(esm.Package()); err == nil || !strings.HasSuffix(err.Error(), " not found") {
			t.Fatalf("%s: expected a missing tarball, got %v", esm.PackageId(), err)
		}
		if msg := rc.getCachedPackageNotFound(esm.Package()); msg != "" {
			t.Errorf("%s: old install restored a purged miss: %s", esm.PackageId(), msg)
		}
	}
}

func TestPurgeWaitsForMetadataLookup(t *testing.T) {
	oldWorkDir := config.WorkDir
	config.WorkDir = t.TempDir()
	t.Cleanup(func() { config.WorkDir = oldWorkDir })
	fs, metaDB, logger := newPurgeTestEnv(t)
	esm := EsmPath{PkgName: "purge-in-flight", PkgVersion: "1.0.0"}
	key := "/" + esm.PackageId() + "/es2022/index.mjs"
	if err := fs.Put(normalizeMetaStoreKey(key), strings.NewReader(string(encodeBuildMeta(&BuildMeta{})))); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	metaDB.storage = buildQueueTestStorage{Storage: fs, get: func() (*BuildMeta, error) {
		close(started)
		<-release
		return &BuildMeta{}, nil
	}}
	lookup := make(chan error, 1)
	go func() {
		_, err := metaDB.Get(key)
		lookup <- err
	}()
	<-started
	purged := make(chan error, 1)
	go func() {
		_, err := purgePackageCache(newTestNpmRC(), metaDB, fs, logger, esm, true, "", "/"+esm.PackageId())
		purged <- err
	}()
	completed := false
	select {
	case err := <-purged:
		completed = true
		t.Errorf("purge overtook the metadata lookup: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-lookup; err != nil {
		t.Error(err)
	}
	if !completed {
		if err := <-purged; err != nil {
			t.Error(err)
		}
	}
	if metaDB.cache.Contains(key) {
		t.Error("lookup repopulated metadata after the purge")
	}
	if _, err := NewBuildMetaDB(fs).Get(key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("metadata survived purge: %v", err)
	}
	if len(metaDB.locks.locks) != 0 {
		t.Error("idle package locks were retained")
	}
}

func TestPurgeEmptyCacheKeys(t *testing.T) {
	body, err := json.Marshal(purgeResponse{Purged: []string{}, CacheKeys: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]json.RawMessage
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatal(err)
	}
	if string(report["cacheKeys"]) != "[]" {
		t.Fatalf("missing cacheKeys array in purge response: %s", body)
	}
}

func TestPurgeRouteRegressions(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"name":"purge-missing","version":"1.0.0","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{"name":"purge-missing","version":"1.0.0"}}}`))
	}))
	defer registry.Close()
	oldConfig, oldNpmRC := config, defaultNpmRC
	cfg := *config
	cfg.WorkDir = t.TempDir()
	cfg.NpmRegistry = registry.URL + "/"
	cfg.GitHubClientID, cfg.GitHubClientSecret = "client", "secret"
	config, defaultNpmRC = &cfg, nil
	t.Cleanup(func() { config, defaultNpmRC = oldConfig, oldNpmRC })
	fs, _, logger := newPurgeTestEnv(t)
	handler := esmRouter(fs, logger)

	token := func(id int64) string {
		return signGitHubSession(&githubSession{ID: id, Login: "octocat", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	}
	post := func(body, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://esm.sh/purge", strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	t.Cleanup(func() { deleteCacheItemsWithPrefix("rate:") })

	t.Run("specifier", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"url":"https://esm.sh/react"}`, `{"specifier":"https://esm.sh/react"}`} {
			if res := post(body, token(45)); res.Code != 400 {
				t.Fatalf("%s: HTTP %d", body, res.Code)
			}
		}
		for _, specifier := range []string{"purge-missing", "purge-missing@1", "purge-missing@1.0.0"} {
			if res := post(`{"specifier":"`+specifier+`"}`, token(45)); res.Code != 200 {
				t.Fatalf("%s: HTTP %d: %s", specifier, res.Code, res.Body.String())
			}
		}
	})

	t.Run("authentication", func(t *testing.T) {
		expired := signGitHubSession(&githubSession{ID: 42, Login: "octocat", ExpiresAt: time.Now().Unix()})
		for _, bearer := range []string{"", "invalid", expired} {
			if res := post(`{"specifier":"purge-missing"}`, bearer); res.Code != 401 {
				t.Fatal("expected authentication error", res.Code)
			}
		}
		valid := token(42)
		secret := cfg.GitHubClientSecret
		cfg.GitHubClientSecret = ""
		defer func() { cfg.GitHubClientSecret = secret }()
		if res := post(`{"specifier":"purge-missing"}`, ""); res.Code != 403 {
			t.Fatal("expected anonymous purge disabled by default without OAuth configuration", res.Code)
		}
		cfg.PurgeAnonymous = true
		defer func() { cfg.PurgeAnonymous = false }()
		for i := range 6 {
			if res := post(`{"specifier":"purge-missing"}`, ""); res.Code == 401 || res.Code == 429 != (i == 5) {
				t.Fatal("expected anonymous purge limited per IP without OAuth configuration", i, res.Code)
			}
		}
		cfg.PurgeDisabled = true
		defer func() { cfg.PurgeDisabled = false }()
		if res := post(`{"specifier":"purge-missing"}`, valid); res.Code != 403 {
			t.Fatal("expected disabled purge", res.Code)
		}
	})

	t.Run("get purge", func(t *testing.T) {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "https://esm.sh/purge", nil))
		if res.Code != 405 || res.Header().Get("Allow") != "POST" {
			t.Errorf("GET /purge: HTTP %d", res.Code)
		}
	})

	t.Run("resolution only", func(t *testing.T) {
		t.Cleanup(func() { deleteCacheItemsWithPrefix("npm:purge-missing@") })
		res := post(`{"specifier":"purge-missing"}`, token(42))
		if res.Code != 200 {
			t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
		}
		var report purgeResponse
		if err := json.Unmarshal(res.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if report.Version != "1.0.0" || !report.ResolutionOnly {
			t.Fatalf("unexpected purge report: %+v", report)
		}
	})

	t.Run("per-account quota", func(t *testing.T) {
		for i := range 6 {
			res := post(`{"specifier":"purge-missing"}`, token(43))
			want := 200
			if i == 5 {
				want = 429
			}
			if res.Code != want {
				t.Fatalf("request %d: HTTP %d, want %d", i+1, res.Code, want)
			}
		}
		if res := post(`{"specifier":"purge-missing"}`, token(44)); res.Code != 200 {
			t.Fatal("expected an independent account quota", res.Code)
		}
	})
}
