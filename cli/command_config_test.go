package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const origin = "https://cdn.example:8443"
	for _, tc := range []struct {
		args    string
		listed  string
		wantErr bool
	}{
		{"", "https://esm.sh", false}, {"list", "https://esm.sh", false},
		{"set cdnOrigin " + origin + "/", "", false}, {"list", origin, false},
		{"unset cdnOrigin https://other.example", "", true}, {"list", origin, false},
		{"unset cdnOrigin " + origin, "", false}, {"list", "https://esm.sh", false},
		{"set cdnOrigin invalid", "", false}, {"list", "https://esm.sh", false},
		{"set apiToken secret", "", true}, {"unset cdnOrigin", "", true}, {"list extra", "", true},
	} {
		var out bytes.Buffer
		err := configCommand(strings.Fields(tc.args), &out)
		if (err != nil) != tc.wantErr {
			t.Fatalf("config %s: %v", tc.args, err)
		}
		if tc.listed != "" {
			var settings map[string]string
			if err := json.Unmarshal(out.Bytes(), &settings); err != nil || settings["cdnOrigin"] != tc.listed {
				t.Fatalf("config %s: %s", tc.args, out.String())
			}
		}
	}
	filename := filepath.Join(home, ".esm.sh", "config")
	if err := os.WriteFile(filename, []byte(`{"cdnOrigin":123,"future":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if origin, err := configuredCDNOrigin(); err != nil || origin != "https://esm.sh" {
		t.Fatal(origin, err)
	}
	if err := configCommand([]string{"unset", "cdnOrigin", "https://esm.sh"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	data, err := os.ReadFile(filename)
	if err != nil || json.Unmarshal(data, &saved) != nil || len(saved) != 1 || string(saved["future"]) != "true" {
		t.Fatalf("unexpected config after unset: %s, %v", data, err)
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for _, origin := range []string{"https://esm.sh", "http://localhost:8080", "https://[::1]:1234", "http://cdn.example", "https://例え.jp"} {
		if got := normalizeOrigin(origin + "/"); got != origin {
			t.Errorf("%q normalized to %q", origin, got)
		}
	}
	for _, origin := range []string{"", "example.com", "//example.com", "file://example.com", "https://:80", "https://bad host", "https://example..com", "https://[bad]", "https://a:123:4", "https://cdn.example:65536", "https://a:", "https://user:pass@a", "https://a/path", "https://a/%2F", "https://a?", "https://a#"} {
		if got := normalizeOrigin(origin); got != "" {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
}

func TestConfiguredImportOrigin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(t.TempDir())
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("meta") {
			io.WriteString(w, `{"name":"app","version":"1.2.3","integrity":"sha384-test"}`)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		io.WriteString(w, "export default 42")
	}))
	defer cdn.Close()
	if err := configCommand([]string{"set", "cdnOrigin", cdn.URL}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := updateImportMap([]string{"app"}, false, true, true, false); err != nil {
		t.Fatal(err)
	}
	if err := tidy(false); err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile("index.html")
	if err != nil || !bytes.Contains(html, []byte(cdn.URL+"/app@1.2.3/es2022/app.mjs")) || !bytes.Contains(html, []byte("sha384-test")) || bytes.Contains(html, []byte(`"cdn":`)) {
		t.Fatalf("incorrect import map: %s, %v", html, err)
	}
	if err := updateImportMap([]string{"app"}, false, true, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("vendor", "app_1.2.3", "es2022", "app.mjs")); err != nil {
		t.Fatal(err)
	}
}
