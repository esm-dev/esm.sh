package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/esm-dev/esm.sh/internal/website"
)

func TestLoginDeployAndPurge(t *testing.T) {
	dir := t.TempDir()
	site := filepath.Join(dir, "site")
	if err := os.Mkdir(site, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<!doctype html>\n<head></head>"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, ".private.json"), []byte("private"), 0644); err != nil {
		t.Fatal(err)
	}
	version := 0
	reservations := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-session" {
			t.Error("missing session")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/login":
			if r.Method != http.MethodGet {
				t.Errorf("login method %s", r.Method)
			}
			io.WriteString(w, `{"login":"test-user"}`)
		case "/purge":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["url"] != "@scope/pkg@1.2.3" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				t.Error("incorrect purge request", body, err)
			}
			io.WriteString(w, `{"package":"@scope/pkg","version":"1.2.3"}`)
		case "/deploy":
			if r.ContentLength == 0 {
				reservations++
				w.WriteHeader(201)
				io.WriteString(w, `{"appId":"maple-abc012"}`)
				return
			}
			files, err := website.ReadArchive(r.Body)
			if err != nil || len(files) != 1 {
				t.Error("unexpected archive", err)
				w.WriteHeader(400)
				return
			}
			id, _, err := website.AppID(files["index.html"])
			if id != "maple-abc012" || err != nil {
				t.Error("missing appid", err)
			}
			version++
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"appId": id, "version": version, "url": "https://maple-abc012.example/"})
		default:
			t.Error("unexpected request", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	for _, command := range []string{"login", "deploy", "deploy", "purge"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", command)
		if command == "purge" {
			cmd.Args = append(cmd.Args, "@scope/pkg@1.2.3")
		}
		cmd.Dir = site
		cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1", "ESM_SH_ORIGIN="+srv.URL, "HOME="+dir, "XDG_CONFIG_HOME="+dir, "AppData="+dir)
		cmd.Stdin = bytes.NewBufferString("test-session\n")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %s %v", command, output, err)
		}
		if command == "purge" && !bytes.Contains(output, []byte("Purged @scope/pkg@1.2.3")) {
			t.Fatal(string(output))
		}
		if command == "deploy" && !bytes.Contains(output, []byte(fmt.Sprintf("version %d", version))) {
			t.Fatal(string(output))
		}
	}
	if reservations != 1 || version != 2 {
		t.Fatal(reservations, version)
	}
}
