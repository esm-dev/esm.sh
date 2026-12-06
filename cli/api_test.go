package cli

import "testing"

func TestAPIOrigin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ESM_SH_ORIGIN", "")
	if origin, err := apiOrigin(); err != nil || origin != "https://esm.sh" {
		t.Fatalf("default API origin: %q, %v", origin, err)
	}
	for _, origin := range []string{"https://esm.sh", "http://localhost:8080", "https://[::1]:1234", "https://例え.jp"} {
		t.Setenv("ESM_SH_ORIGIN", origin+"/")
		if got, err := apiOrigin(); err != nil || got != origin {
			t.Errorf("%q normalized to %q", origin, got)
		}
	}
	for _, origin := range []string{"http://cdn.example", "example.com", "//example.com", "file://example.com", "https://:80", "https://bad host", "https://example..com", "https://[bad]", "https://a:123:4", "https://cdn.example:65536", "https://a:", "https://user:pass@a", "https://a/path", "https://a/%2F", "https://a?", "https://a#"} {
		t.Setenv("ESM_SH_ORIGIN", origin)
		if _, err := apiOrigin(); err == nil {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
}
