package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/ije/gox/log"
)

func TestParsePurgeInput(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"react", "/react"},
		{"react@19.0.0", "/react@19.0.0"},
		{"react@19.0.0/es2022/react.mjs", "/react@19.0.0/es2022/react.mjs"},
		{"https://esm.sh/react@19.0.0", "/react@19.0.0"},
		{"https://esm.sh/react@19.0.0/es2022/react.mjs?dev", "/react@19.0.0/es2022/react.mjs"},
		{"esm.sh/@scope/pkg@1.0.0", "/@scope/pkg@1.0.0"},
		{"@scope/pkg", "/@scope/pkg"},
		{"gh/user/repo@main", "/gh/user/repo@main"},
		{"https://esm.sh/gh/user/repo@abc1234", "/gh/user/repo@abc1234"},
		{"/*react@1.0.0", "/react@1.0.0"},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			got, err := parsePurgeInput(test.input)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.expected {
				t.Fatalf("parsePurgeInput(%q) = %q, want %q", test.input, got, test.expected)
			}
		})
	}
	if _, err := parsePurgeInput(""); err == nil {
		t.Fatal("expected an error for empty input")
	}
}

// solvePowForTest solves a challenge the same way the purge page does.
func solvePowForTest(challenge *powChallengeResponse) string {
	target := strings.Repeat("0", challenge.Difficulty)
	for nonce := 0; ; nonce++ {
		sum := sha256.Sum256([]byte(challenge.Salt + strconv.Itoa(nonce)))
		if strings.HasPrefix(hex.EncodeToString(sum[:]), target) {
			return strconv.Itoa(nonce)
		}
	}
}

func TestPowChallenge(t *testing.T) {
	challenge, err := newPowChallenge("purge")
	if err != nil {
		t.Fatalf("expected a challenge to be minted: %v", err)
	}
	nonce := solvePowForTest(challenge)

	// a rejected request does not use up the solution
	if powVerify("purge", challenge.ID, nonce, func() bool { return false }) {
		t.Fatal("expected a rejected request to fail")
	}
	// a correctly solved challenge passes and is consumed (single-use), even by a replay that runs while allow does
	replayed := false
	if !powVerify("purge", challenge.ID, nonce, func() bool {
		replayed = powVerify("purge", challenge.ID, nonce, nil)
		return true
	}) {
		t.Fatal("expected the solved challenge to verify")
	}
	if replayed {
		t.Fatal("expected a parallel replay to be rejected")
	}
	if powVerify("purge", challenge.ID, nonce, nil) {
		t.Fatal("expected the challenge to be single-use")
	}

	// an unsolved challenge is rejected
	unsolved, err := newPowChallenge("purge")
	if err != nil {
		t.Fatalf("expected a challenge to be minted: %v", err)
	}
	nonce = "0"
	for {
		sum := sha256.Sum256([]byte(unsolved.Salt + nonce))
		if !strings.HasPrefix(hex.EncodeToString(sum[:]), strings.Repeat("0", unsolved.Difficulty)) {
			break
		}
		nonce += "0"
	}
	if powVerify("purge", unsolved.ID, nonce, nil) {
		t.Fatal("expected an invalid nonce to be rejected")
	}

	// a challenge is only valid for the scope it was minted for
	scoped, err := newPowChallenge("purge")
	if err != nil {
		t.Fatalf("expected a challenge to be minted: %v", err)
	}
	if powVerify("other", scoped.ID, solvePowForTest(scoped), nil) {
		t.Fatal("expected a challenge to be rejected by another scope")
	}

	// an unknown scope cannot be minted
	if _, err := newPowChallenge("nope"); !errors.Is(err, errUnknownPowScope) {
		t.Fatalf("expected an unknown scope error, got %v", err)
	}

	// an expired challenge is rejected
	expired := &powChallengeResponse{Salt: "s", Difficulty: powPolicies["purge"].difficulty}
	payload := "s." + strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	expired.ID = payload + "." + powSign("purge", payload)
	if powVerify("purge", expired.ID, solvePowForTest(expired), nil) {
		t.Fatal("expected an expired challenge to be rejected")
	}

	// a forged or tampered challenge is rejected
	forged, err := newPowChallenge("purge")
	if err != nil {
		t.Fatal(err)
	}
	forgedNonce := solvePowForTest(forged)
	if powVerify("purge", forged.ID[:len(forged.ID)-1]+"x", forgedNonce, nil) {
		t.Fatal("expected a tampered signature to be rejected")
	}
	if powVerify("purge", "s.9999999999.bad", "0", nil) {
		t.Fatal("expected a forged challenge to be rejected")
	}

	// minting challenges keeps no server state
	for range powSolvedMaxSize + 1 {
		if _, err := newPowChallenge("purge"); err != nil {
			t.Fatalf("expected unlimited challenges to be minted: %v", err)
		}
	}
	if !powVerify("purge", forged.ID, forgedNonce, nil) {
		t.Fatal("expected a challenge to verify after many were minted")
	}
}

func TestPurgeRateAllowed(t *testing.T) {
	t.Cleanup(func() { deleteCacheItemsWithPrefix("purge-rate:") })
	for i := range 5 {
		if !purgeRateAllowed(fmt.Sprintf("ip:2001:db8::%x", i+1)) {
			t.Fatalf("purge %d was rate limited too early", i+1)
		}
	}
	if purgeRateAllowed("ip:2001:db8::ffff") {
		t.Fatal("expected addresses of one IPv6 /64 to share the rate limit")
	}
	if !purgeRateAllowed("ip:2001:db8:0:1::1") || !purgeRateAllowed("ip:192.0.2.1") || !purgeRateAllowed("user:octocat") {
		t.Fatal("expected other clients to keep their own rate limit")
	}
}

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
	setCacheItem("404:example@latest", "boom", time.Minute)
	setCacheItem("npm:example@1.0.0", &npm.PackageJSON{Version: "1.0.0"}, time.Minute)
	setCacheItem("404:example@1.0.0", "boom", time.Minute)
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
		"404:example@1.0.0",
		"npm:example@latest",
		"404:example@latest",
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

func enablePurgeOAuth(t *testing.T) {
	t.Helper()
	previous := *config
	config.GithubClientID, config.GithubClientSecret = "client-id", "client-secret"
	t.Cleanup(func() { *config = previous })
}

func TestPurgeSession(t *testing.T) {
	enablePurgeOAuth(t)
	oldSecret := config.GithubClientSecret
	config.GithubClientSecret = "test-secret"
	defer func() { config.GithubClientSecret = oldSecret }()

	session := &githubSession{Login: "octocat", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	value := signGithubSession(session)
	if got := parseGithubSession(value); got == nil || got.Login != "octocat" {
		t.Fatalf("expected a valid session, got %+v", got)
	}

	// a tampered signature must be rejected
	tampered := []byte(value)
	tampered[len(tampered)-1] ^= 1
	if parseGithubSession(string(tampered)) != nil {
		t.Fatal("expected a tampered session to be rejected")
	}
	// an expired session must be rejected
	expired := signGithubSession(&githubSession{Login: "octocat", ExpiresAt: time.Now().Unix()})
	if parseGithubSession(expired) != nil {
		t.Fatal("expected an expired session to be rejected")
	}
	// a session signed with another secret must be rejected
	config.GithubClientSecret = "other-secret"
	if parseGithubSession(value) != nil {
		t.Fatal("expected a session signed with another secret to be rejected")
	}
}

func TestPurgeOAuthLoginRedirect(t *testing.T) {
	enablePurgeOAuth(t)
	oldOrigin := config.CdnOrigin
	config.CdnOrigin = "https://esm.sh"
	defer func() { config.CdnOrigin = oldOrigin }()

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "https://esm.sh/purge/login", nil)
	githubOAuthLogin(w, r)
	res := w.Result()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("expected a redirect, got %d", res.StatusCode)
	}
	location := res.Header.Get("Location")
	if !strings.HasPrefix(location, githubOAuthAuthorizeURL) ||
		!strings.Contains(location, "client_id=client-id") ||
		!strings.Contains(location, "scope=read%3Auser") {
		t.Fatalf("unexpected authorize redirect: %s", location)
	}
	var state string
	for _, cookie := range res.Cookies() {
		if cookie.Name == purgeOAuthStateCookie {
			state = cookie.Value
		}
	}
	if state == "" {
		t.Fatal("expected an oauth state cookie")
	}
}

func TestPurgeOAuthCallback(t *testing.T) {
	enablePurgeOAuth(t)
	oldOrigin := config.CdnOrigin
	oldTokenURL, oldUserURL := githubOAuthTokenURL, githubUserAPIURL
	defer func() {
		config.CdnOrigin = oldOrigin
		githubOAuthTokenURL, githubUserAPIURL = oldTokenURL, oldUserURL
	}()
	config.CdnOrigin = "https://esm.sh"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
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

	logger, err := log.New("")
	if err != nil {
		t.Fatal(err)
	}
	logger.SetOutput(io.Discard)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "https://esm.sh/purge/callback?code=abc&state=state", nil)
	r.AddCookie(&http.Cookie{Name: purgeOAuthStateCookie, Value: "state"})
	githubOAuthCallback(w, r, logger)
	res := w.Result()
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/purge" {
		t.Fatalf("expected a redirect to /purge, got %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, cookie := range res.Cookies() {
		if cookie.Name == githubSessionCookie {
			sessionCookie = cookie
		}
	}
	if sessionCookie == nil || sessionCookie.MaxAge != 24*60*60 {
		t.Fatal("expected a 24-hour purge cookie")
	}
	if session := parseGithubSession(sessionCookie.Value); session == nil || session.Login != "octocat" {
		t.Fatal("expected a signed session for octocat")
	}
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "https://esm.sh/purge/callback?code=abc&state=cli.state", nil)
	r.AddCookie(&http.Cookie{Name: purgeOAuthStateCookie, Value: "cli.state"})
	const lifetime = 30 * 24 * time.Hour
	earliestExpiry := time.Now().Add(lifetime).Unix()
	githubOAuthCallback(w, r, logger)
	_, token, _ := strings.Cut(strings.TrimSpace(w.Body.String()), "\n")
	session := parseGithubSession(token)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || session == nil || session.ID != 42 {
		t.Fatal("CLI callback did not issue a private session for GitHub user 42")
	}
	if session.ExpiresAt < earliestExpiry || session.ExpiresAt > time.Now().Add(lifetime).Unix() {
		t.Fatalf("expected a 30-day CLI token, got expiry %v", time.Unix(session.ExpiresAt, 0))
	}
}

func TestPurgeOAuthCallbackRejectsBadState(t *testing.T) {
	enablePurgeOAuth(t)

	logger, err := log.New("")
	if err != nil {
		t.Fatal(err)
	}
	logger.SetOutput(io.Discard)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "https://esm.sh/purge/callback?code=abc&state=forged", nil)
	r.AddCookie(&http.Cookie{Name: purgeOAuthStateCookie, Value: "state"})
	githubOAuthCallback(w, r, logger)
	if location := w.Result().Header.Get("Location"); !strings.Contains(location, "error=") {
		t.Fatalf("expected an error redirect, got %q", location)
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
					t.Errorf("cloudflare purge body = %v, want prefixes %v", body, test.want)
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
			if !strings.Contains(output.String(), "cloudflare purge:") || strings.Contains(output.String(), "evicted") != test.success {
				t.Fatalf("unexpected cloudflare purge log: %s", output.String())
			}
		})
	}
}

func TestPowChallengeRoute(t *testing.T) {
	previousConfig, previousNpmRC := config, defaultNpmRC
	testConfig := *config
	testConfig.WorkDir = t.TempDir()
	config, defaultNpmRC = &testConfig, nil
	t.Cleanup(func() { config, defaultNpmRC = previousConfig, previousNpmRC })

	fs, err := storage.NewFSStorage(filepath.Join(config.WorkDir, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger := new(log.Logger)
	logger.SetOutput(io.Discard)
	handler := esmRouter(fs, logger)

	request := func(target string) *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://localhost"+target, nil))
		return res
	}

	t.Run("generic scope", func(t *testing.T) {
		res := request("/pow/challenge?scope=purge")
		if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
		}
		var challenge powChallengeResponse
		if err := json.Unmarshal(res.Body.Bytes(), &challenge); err != nil {
			t.Fatal(err)
		}
		if challenge.ID == "" || challenge.Scope != "purge" || challenge.Difficulty != powPolicies["purge"].difficulty {
			t.Fatalf("unexpected challenge: %+v", challenge)
		}
	})

	t.Run("unknown scope", func(t *testing.T) {
		if res := request("/pow/challenge?scope=nope"); res.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", res.Code, res.Body.String())
		}
	})

	t.Run("purge page is self-contained", func(t *testing.T) {
		res := request("/purge")
		if res.Code != 200 || !strings.HasPrefix(res.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("/purge: HTTP %d content-type %q", res.Code, res.Header().Get("Content-Type"))
		}
		body := res.Body.String()
		if strings.Contains(body, "shared.css") || strings.Contains(body, "shared.mjs") {
			t.Fatal("expected the purge page to inline its assets")
		}
		for _, inline := range []string{"solvePow", "fetchPowChallenge"} {
			if !strings.Contains(body, inline) {
				t.Fatalf("expected the purge page to inline %s", inline)
			}
		}
	})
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
		if _, _, _, _, _, err := parseEsmPath(newTestNpmRC(), pathname); err == nil {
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
		t.Fatalf("missing cacheKeys array required by purge page: %s", body)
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
	cfg.PurgeAPI = PurgeAPIConfig{Enable: true}
	config, defaultNpmRC = &cfg, nil
	t.Cleanup(func() { config, defaultNpmRC = oldConfig, oldNpmRC })
	fs, _, logger := newPurgeTestEnv(t)
	handler := esmRouter(fs, logger)

	t.Run("negative cache", func(t *testing.T) {
		key := "404:purge-missing@latest"
		setCacheItem(key, "package not found", time.Minute)
		t.Cleanup(func() {
			deleteCacheItem(key)
			deleteCacheItemsWithPrefix("npm:purge-missing@")
		})
		challenge, err := newPowChallenge("purge")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(purgeRequest{URL: "purge-missing", Challenge: challenge.ID, Nonce: solvePowForTest(challenge)})
		req := httptest.NewRequest(http.MethodPost, "https://esm.sh/purge", strings.NewReader(string(body)))
		req.RemoteAddr = "192.0.2.100:1234"
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != 200 {
			t.Fatalf("HTTP %d: %s", res.Code, res.Body.String())
		}
		var report purgeResponse
		if err := json.Unmarshal(res.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if report.Version != "1.0.0" || !report.ResolutionOnly || !slices.Contains(report.CacheKeys, key) {
			t.Fatalf("unexpected purge report: %+v", report)
		}
	})

	t.Run("spoofed forwarded address", func(t *testing.T) {
		t.Cleanup(func() { deleteCacheItemsWithPrefix("purge-rate:ip:") })
		for i := range 6 {
			// the quota is counted after the proof-of-work, the invalid url fails later with 400
			challenge, err := newPowChallenge("purge")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(purgeRequest{URL: "", Challenge: challenge.ID, Nonce: solvePowForTest(challenge)})
			req := httptest.NewRequest(http.MethodPost, "https://esm.sh/purge", strings.NewReader(string(body)))
			req.RemoteAddr = "192.0.2.101:1234"
			req.Header.Set("X-Real-IP", "198.51.100."+string(rune('1'+i)))
			req.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i)))
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			want := 400
			if i == 5 {
				want = 429
			}
			if res.Code != want {
				t.Fatalf("request %d: HTTP %d, want %d", i+1, res.Code, want)
			}
		}
	})
}
