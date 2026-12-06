package cli

import (
	"bytes"
	"fmt"
	"io"
	"net"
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
	t.Setenv("ESM_SH_ORIGIN", "")
	const origin = "https://cdn.example:8443"
	for _, tc := range []struct {
		args    string
		want    string
		wantErr bool
	}{
		{"", "", false}, {"list", "", false},
		{"set cdnOrigin " + origin + "/", "", false}, {"list", "cdn = " + origin + "\n", false},
		{"unset cdn", "", false}, {"list", "", false},
		{"set cdn " + origin, "", false}, {"unset cdnOrigin", "", false},
		{"unset cdn", "", false}, {"", "", false},
		{"set cdn invalid", "", false}, {"list", "cdn = https://esm.sh\n", false},
		{"set other value", "", true}, {"unset unknown", "", true}, {"unset cdn extra", "", true},
		{"set cdn", "", true}, {"list extra", "", true},
	} {
		var out bytes.Buffer
		err := configCommand(strings.Fields(tc.args), &out)
		if (err != nil) != tc.wantErr {
			t.Fatalf("config %s: %v", tc.args, err)
		}
		if out.String() != tc.want {
			t.Fatalf("config %s: got %q, want %q", tc.args, out.String(), tc.want)
		}
	}
	file := filepath.Join(home, ".esm.sh", "config")
	if entries, err := os.ReadDir(filepath.Dir(file)); err != nil || len(entries) != 1 || entries[0].Name() != "config" {
		t.Fatalf("expected only config after set and unset, got %v (%v)", entries, err)
	}
	if err := os.WriteFile(file, []byte("cdnOrigin = https://cdn.example\nfuture = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := apiOrigin(); got != "https://cdn.example" || err != nil {
		t.Fatal(got, err)
	}
	t.Setenv("ESM_SH_ORIGIN", origin)
	if got, err := apiOrigin(); got != origin || err != nil {
		t.Fatal(got, err)
	}
	if err := configCommand([]string{"unset", "cdn"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "future = true\n" {
		t.Fatalf("unexpected saved config: %s, %v", data, err)
	}
	t.Setenv("ESM_SH_ORIGIN", "")
	if err := configCommand([]string{"set", "cdn", "http://cdn.example"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := apiOrigin(); err == nil {
		t.Fatal("accepted a public HTTP origin for an authenticated command")
	}
}

func TestConfigQuotedValues(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".esm.sh")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config")
	const note = `note = "first line
second \"quoted\" line = test #2"`
	input := "# config\r\n" + note + "\n\n\tcdnOrigin= \"https://old.example\" ; local CDN\r\n"
	if err := os.WriteFile(file, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := configuredCDNOrigin(); err != nil || got != "https://old.example" {
		t.Fatal(got, err)
	}
	if err := configCommand([]string{"set", "cdn", "https://new.example"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := "cdn = https://new.example\n" + note + "\n"
	data, err := os.ReadFile(file)
	if err != nil || string(data) != want {
		t.Fatalf("saved config: %q, %v", data, err)
	}
	var out bytes.Buffer
	if err := configCommand([]string{"list"}, &out); err != nil || out.String() != want {
		t.Fatalf("list: %q, %v", out.String(), err)
	}
	for _, invalid := range []string{"cdn", "cdn = \"unfinished\n", "cdn value", `cdn = "value" extra`, `{"cdn":"https://cdn.example"}`} {
		if err := os.WriteFile(file, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if err := configCommand([]string{"unset", "cdn"}, io.Discard); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != invalid {
			t.Fatalf("changed invalid config: %q, %v", data, err)
		}
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for _, origin := range []string{"https://esm.sh", "http://localhost:8080", "http://cdn.example", "https://例え.jp", "https://123.example"} {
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
	origin := fmt.Sprintf("http://localhost:%d", cdn.Listener.Addr().(*net.TCPAddr).Port)
	if err := configCommand([]string{"set", "cdnOrigin", origin}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := updateImportMap([]string{"app"}, false, true, true, false); err != nil {
		t.Fatal(err)
	}
	if err := tidy(false); err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile("index.html")
	if err != nil || !bytes.Contains(html, []byte(origin+"/app@1.2.3/es2022/app.mjs")) || !bytes.Contains(html, []byte("sha384-test")) || bytes.Contains(html, []byte(`"cdn":`)) {
		t.Fatalf("incorrect import map: %s, %v", html, err)
	}
	if err := updateImportMap([]string{"app"}, false, true, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("vendor", "app_1.2.3", "es2022", "app.mjs")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".esm.sh", "config"), []byte("cdn = \"unfinished"), 0600); err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf(`<script type="importmap">{"config":{"cdn":%q},"imports":{}}</script>`, cdn.URL)
	if err := os.WriteFile("index.html", []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	if err := updateImportMap([]string{"app"}, false, true, true, false); err != nil {
		t.Fatal(err)
	}
	if err := tidy(false); err != nil {
		t.Fatal(err)
	}
	html, err = os.ReadFile("index.html")
	if err != nil || !bytes.Contains(html, []byte(cdn.URL+"/app@1.2.3/es2022/app.mjs")) || !bytes.Contains(html, []byte("sha384-test")) {
		t.Fatalf("project CDN did not take precedence: %s, %v", html, err)
	}
}
