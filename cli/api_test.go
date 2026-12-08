package cli

import "testing"

func TestAPIOrigin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if origin, err := apiOrigin(""); err != nil || origin != "https://esm.sh" {
		t.Fatalf("default API origin: %q, %v", origin, err)
	}
	for _, origin := range []string{"https://esm.sh", "http://localhost:8080", "https://cdn.example:1234", "https://例え.jp"} {
		if got, err := apiOrigin(origin + "/"); err != nil || got != origin {
			t.Errorf("%q normalized to %q", origin, got)
		}
	}
	for _, host := range []string{"127.0.0.1", "192.0.2.1:443", "127.0.0.1.", "127.1", "0x7f000001", "2130706433", "[::1]:1234", "[2001:db8::1]"} {
		if _, err := apiOrigin("https://" + host); err == nil {
			t.Errorf("accepted IP host %q", host)
		}
	}
	for _, origin := range []string{"http://cdn.example", "example.com", "//example.com", "file://example.com", "https://:80", "https://bad host", "https://example..com", "https://[bad]", "https://a:123:4", "https://cdn.example:65536", "https://a:", "https://user:pass@a", "https://a/path", "https://a/%2F", "https://a?", "https://a#"} {
		if _, err := apiOrigin(origin); err == nil {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
}
