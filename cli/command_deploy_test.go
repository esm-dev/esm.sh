package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/esm-dev/esm.sh/internal/website"
)

func TestLoginDeployAndPurge(t *testing.T) {
	dir := t.TempDir()
	site := filepath.Join(dir, "myapp")
	var version, reservations, polls atomic.Int32
	var uploadSize atomic.Int64
	var incomplete atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_auth/cli" {
			if r.Method != http.MethodPost {
				t.Errorf("login method %s", r.Method)
			}
			if !r.URL.Query().Has("code") {
				if r.Header.Get("Authorization") != "" {
					t.Error("unexpected credentials on login start")
				}
				w.WriteHeader(http.StatusCreated)
				io.WriteString(w, `{"id":"abcd2345xyz","secret":"poll-secret","code":"ABCD-2345"}`)
				return
			}
			if r.URL.Query().Get("code") != "abcd2345xyz" || r.Header.Get("Authorization") != "Bearer poll-secret" {
				t.Error("incorrect login credentials")
			}
			if polls.Add(1) == 1 {
				io.WriteString(w, `{"pending":true}`)
				return
			}
			io.WriteString(w, `{"login":"test-user","token":"test-session"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-session" {
			t.Error("missing session")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/_auth":
			if r.Method != http.MethodGet {
				t.Errorf("whoami used %s", r.Method)
			}
			io.WriteString(w, `{"id":42,"login":"test-user"}`)
		case "/purge":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["specifier"] != "@scope/pkg@1.2.3" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				t.Error("incorrect purge request", body, err)
			}
			io.WriteString(w, `{"package":"@scope/pkg","version":"1.2.3"}`)
		case "/deploy":
			if got := r.URL.Query().Get("name"); got != "docsv2" {
				t.Errorf("deploy name = %q, want docsv2", got)
			}
			if r.ContentLength == 0 {
				if reservations.Add(1) > 1 {
					w.WriteHeader(http.StatusConflict)
					io.WriteString(w, `{"message":"website name is already taken"}`)
					return
				}
				w.WriteHeader(201)
				io.WriteString(w, `{"appId":"test-user-docsv2"}`)
				return
			}
			uploadSize.Store(r.ContentLength)
			files, err := website.ReadArchive(r.Body)
			if err != nil || files["index.html"] == nil || files["main.js"] == nil || files[".private.json"] != nil {
				t.Error("unexpected archive", err)
				w.WriteHeader(400)
				return
			}
			page, err := website.ParseIndexHTML(files["index.html"])
			if page.AppID != "test-user-docsv2" || err != nil {
				t.Error("missing appid", err)
			}
			w.WriteHeader(201)
			if incomplete.Load() {
				io.WriteString(w, `{"version":3,"url":"https://test-user-docsv2.example/"}`)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"appId": page.AppID, "version": version.Add(1), "url": "https://test-user-docsv2.example/"})
		default:
			t.Error("unexpected request", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	origin := fmt.Sprintf("http://localhost:%d", srv.Listener.Addr().(*net.TCPAddr).Port)
	for _, command := range []string{"config", "init", "login", "whoami", "deploy", "deploy", "purge"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", command)
		if command == "deploy" {
			cmd.Args = append(cmd.Args, "--name=docsv2")
		}
		if command == "purge" {
			cmd.Args = append(cmd.Args, "@scope/pkg@1.2.3")
		}
		cmd.Dir = site
		if command == "config" {
			cmd.Args = append(cmd.Args, "set", "cdnOrigin", origin)
		}
		if command == "init" || command == "config" {
			cmd.Dir = dir
		}
		cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1", "HOME="+dir, "USERPROFILE="+dir, "XDG_CONFIG_HOME="+dir, "AppData="+dir)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %s %v", command, output, err)
		}
		if command == "init" {
			if err := os.WriteFile(filepath.Join(site, ".private.json"), []byte("private"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if command == "login" {
			if string(output) != "Open "+origin+"/_auth/verify?code=abcd2345xyz, enter the code ABCD-2345, and sign in with GitHub.\nSigned in as test-user\n" {
				t.Fatal("unexpected login output")
			}
			filename := filepath.Join(dir, ".esm.sh", "authInfo")
			data, err := os.ReadFile(filename)
			if err != nil || string(data) != "["+origin+"]test-session\n" {
				t.Fatal("login did not save the token in ~/.esm.sh/authInfo", err)
			}
			if info, err := os.Stat(filename); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
				t.Fatal("expected owner-only permissions on authInfo", err)
			}
		}
		if command == "purge" && !bytes.Contains(output, []byte("Purged @scope/pkg@1.2.3")) {
			t.Fatal(string(output))
		}
		if command == "whoami" && string(output) != "test-user\n" {
			t.Fatal("expected only the GitHub username on stdout")
		}
		if command == "deploy" {
			want := fmt.Sprintf("✨ Deployed website to https://test-user-docsv2.example/ (version %d, %d B)\n", version.Load(), uploadSize.Load())
			if string(output) != want {
				t.Fatalf("got %q, want %q", output, want)
			}
		}
	}
	if reservations.Load() != 1 || version.Load() != 2 {
		t.Fatal(reservations.Load(), version.Load())
	}
	newSite := t.TempDir()
	const source = "<html><title>New website</title></html>"
	index := filepath.Join(newSite, "index.html")
	if err := os.WriteFile(index, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	deploy := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", "deploy", "--name=docsv2", newSite)
	deploy.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1", "HOME="+dir, "USERPROFILE="+dir)
	if output, err := deploy.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("website name is already taken")) {
		t.Fatalf("expected a name conflict, got %s (%v)", output, err)
	}
	if data, err := os.ReadFile(index); err != nil || string(data) != source || version.Load() != 2 {
		t.Fatal("a failed reservation changed the new site or published a version", err)
	}
	incomplete.Store(true)
	retry := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", "deploy", "--name=docsv2", site)
	retry.Env = deploy.Env
	if output, err := retry.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("invalid deployment response")) {
		t.Fatalf("expected an incomplete deployment response to fail, got %s (%v)", output, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".esm.sh", "config"), []byte("cdn = http://cdn.example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", "whoami")
	cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1", "HOME="+dir, "USERPROFILE="+dir)
	if output, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("require HTTPS")) {
		t.Fatalf("expected the HTTP origin to be refused before sending a token: %s", output)
	}
}

func TestAuthInfoOrigins(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("AppData", filepath.Join(home, "config"))
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://esm.sh"
	legacy := filepath.Join(dir, "esm.sh", "sessions", fmt.Sprintf("%x", sha256.Sum256([]byte(origin))))
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("old-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := authToken("https://unknown.example", ""); err == nil {
		t.Fatal("expected a separate login for a new origin")
	}
	if token, err := authToken(origin, ""); err != nil || token != "old-token" {
		t.Fatal("could not migrate the old token", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("expected the old session file to be removed", err)
	}
	origins := map[string]string{origin: "new-token", "https://cdn.example": "other-token"}
	for origin, token := range origins {
		if _, err := authToken(origin, token); err != nil {
			t.Fatal(err)
		}
	}
	for origin, want := range origins {
		if token, err := authToken(origin, ""); err != nil || token != want {
			t.Fatal("wrong token for", origin, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(home, ".esm.sh")); err != nil || len(entries) != 1 || entries[0].Name() != "authInfo" {
		t.Fatalf("expected only authInfo after login, got %v (%v)", entries, err)
	}
}

func TestAuthInfoJSONMigration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".esm.sh")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "authInfo")
	if err := os.WriteFile(file, []byte(`{"https://cdn.example":"one","https://cdn.example:8443":"two","http://localhost:8080":"three:part]end"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ origin, token string }{
		{"https://cdn.example", "one"}, {"https://cdn.example:8443", "two"}, {"http://localhost:8080", "three:part]end"},
	} {
		if got, err := authToken(tc.origin, ""); got != tc.token || err != nil {
			t.Fatal("could not retrieve the token for", tc.origin, err)
		}
	}
	if _, err := authToken("https://cdn.example:8443", "updated"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "[http://localhost:8080]three:part]end\n[https://cdn.example]one\n[https://cdn.example:8443]updated\n" {
		t.Fatal("unexpected token records after migration and update", err)
	}
}

func TestDeployChecksBeforeReserve(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a read-only directory")
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(201)
		io.WriteString(w, `{"appId":"test-user-blog"}`)
	}))
	defer srv.Close()
	origin := fmt.Sprintf("http://localhost:%d", srv.Listener.Addr().(*net.TCPAddr).Port)
	home, site := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, err := authToken(origin, "test-session"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".esm.sh", "config"), []byte("cdn = "+origin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"index.html": "<html></html>", "notes.xyz": "", ".env": ""} {
		if err := os.WriteFile(filepath.Join(site, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(site, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(site, 0755) })
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", "deploy", site)
	cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1")
	output, err := cmd.CombinedOutput()
	if err == nil || requests.Load() != 0 {
		t.Fatalf("expected a local failure before the reservation: %s (%v, %d requests)", output, err, requests.Load())
	}
	if !bytes.Contains(output, []byte("Skipped unsupported files or symlinks: notes.xyz\n")) {
		t.Fatalf("missing skipped files warning: %s", output)
	}
}
