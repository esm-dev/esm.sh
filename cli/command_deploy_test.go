package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/esm-dev/esm.sh/internal/website"
)

func TestLoginDeployAndPurge(t *testing.T) {
	dir := t.TempDir()
	site := filepath.Join(dir, "myapp")
	var version, reservations, polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/cli" {
			if r.Method != http.MethodPost {
				t.Errorf("login method %s", r.Method)
			}
			if !r.URL.Query().Has("id") {
				if r.Header.Get("Authorization") != "" {
					t.Error("unexpected credentials on login start")
				}
				w.WriteHeader(http.StatusCreated)
				io.WriteString(w, `{"id":"abcd2345xyz","secret":"poll-secret"}`)
				return
			}
			if r.URL.Query().Get("id") != "abcd2345xyz" || r.Header.Get("Authorization") != "Bearer poll-secret" {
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
		case "/purge":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["url"] != "@scope/pkg@1.2.3" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				t.Error("incorrect purge request", body, err)
			}
			io.WriteString(w, `{"package":"@scope/pkg","version":"1.2.3"}`)
		case "/deploy":
			if r.ContentLength == 0 {
				reservations.Add(1)
				w.WriteHeader(201)
				io.WriteString(w, `{"appId":"maple-abc012"}`)
				return
			}
			files, err := website.ReadArchive(r.Body)
			if err != nil || files["index.html"] == nil || files["app/main.js"] == nil || files[".private.json"] != nil {
				t.Error("unexpected archive", err)
				w.WriteHeader(400)
				return
			}
			id, _, err := website.AppID(files["index.html"])
			if id != "maple-abc012" || err != nil {
				t.Error("missing appid", err)
			}
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"appId": id, "version": version.Add(1), "url": "https://maple-abc012.example/"})
		default:
			t.Error("unexpected request", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	for _, command := range []string{"config", "init", "login", "deploy", "deploy", "purge"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", command)
		if command == "purge" {
			cmd.Args = append(cmd.Args, "@scope/pkg@1.2.3")
		}
		cmd.Dir = site
		if command == "config" {
			cmd.Args = append(cmd.Args, "set", "cdnOrigin", srv.URL)
		}
		if command == "init" || command == "config" {
			cmd.Dir = dir
		}
		cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1", "ESM_SH_ORIGIN=", "HOME="+dir, "USERPROFILE="+dir, "XDG_CONFIG_HOME="+dir, "AppData="+dir)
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
			if !bytes.Contains(output, []byte(srv.URL+"/auth?session=abcd2345xyz")) || !bytes.Contains(output, []byte("Signed in as test-user")) {
				t.Fatal("missing sign-in URL or confirmation", string(output))
			}
			if bytes.Contains(output, []byte("poll-secret")) || bytes.Contains(output, []byte("test-session")) {
				t.Fatal("login printed credentials")
			}
			filename := filepath.Join(dir, ".esm.sh", "authInfo")
			data, err := os.ReadFile(filename)
			if err != nil || string(data) != srv.URL+":test-session\n" {
				t.Fatal("login did not save the token in ~/.esm.sh/authInfo", err)
			}
			if info, err := os.Stat(filename); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
				t.Fatal("expected owner-only permissions on authInfo", err)
			}
		}
		if command == "purge" && !bytes.Contains(output, []byte("Purged @scope/pkg@1.2.3")) {
			t.Fatal(string(output))
		}
		if command == "deploy" && !bytes.Contains(output, []byte(fmt.Sprintf("version %d", version.Load()))) {
			t.Fatal(string(output))
		}
	}
	if reservations.Load() != 1 || version.Load() != 2 {
		t.Fatal(reservations.Load(), version.Load())
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", "purge", "@scope/pkg@1.2.3")
	cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1", "HOME="+dir, "USERPROFILE="+dir, "ESM_SH_ORIGIN=http://cdn.example")
	if output, err := cmd.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("require HTTPS")) {
		t.Fatalf("expected the HTTP override to be refused before sending a token: %s", output)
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
	var group sync.WaitGroup
	for origin, token := range origins {
		group.Go(func() {
			if _, err := authToken(origin, token); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	for origin, want := range origins {
		if token, err := authToken(origin, ""); err != nil || token != want {
			t.Fatal("wrong token for", origin, err)
		}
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
	if err := os.WriteFile(file, []byte(`{"https://cdn.example":"one","https://cdn.example:8443":"two","http://[::1]:8080":"three"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ origin, token string }{
		{"https://cdn.example", "one"}, {"https://cdn.example:8443", "two"}, {"http://[::1]:8080", "three"},
	} {
		if got, err := authToken(tc.origin, ""); got != tc.token || err != nil {
			t.Fatal("could not retrieve the token for", tc.origin, err)
		}
	}
	if _, err := authToken("https://cdn.example:8443", "updated"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "http://[::1]:8080:three\nhttps://cdn.example:one\nhttps://cdn.example:8443:updated\n" {
		t.Fatal("unexpected token records after migration and update", err)
	}
}
