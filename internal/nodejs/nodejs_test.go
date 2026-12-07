package nodejs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestInstall(t *testing.T) {
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	for name, content := range map[string]string{"bin/node": "node", "lib/other": "other"} {
		if err := tw.WriteHeader(&tar.Header{Name: "release/" + name, Mode: 0755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		url, entry string
		data       []byte
		whole      bool
	}{
		{"/node.tar.gz", "bin/node", tgz.Bytes(), false},
		{"/npm.tgz", "bin/node", tgz.Bytes(), true},
		{"/node.exe", "node.exe", []byte("node"), false},
	} {
		t.Run(tc.url[1:], func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Write(tc.data)
			}))
			defer server.Close()
			dir := filepath.Join(t.TempDir(), "release")
			url := server.URL + tc.url
			if _, err := install(t.Context(), dir, tc.entry, url, "invalid", tc.whole); err == nil {
				t.Fatal("accepted incorrect checksum")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("published a failed install")
			}
			sum := fmt.Sprintf("%x", sha256.Sum256(tc.data))
			for range 2 {
				binary, err := install(t.Context(), dir, tc.entry, url, sum, tc.whole)
				if err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(binary); err != nil || string(data) != "node" {
					t.Fatal(string(data), err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "lib/other")); (err == nil) != tc.whole {
				t.Fatal("unexpected package contents", err)
			}
			if got := requests.Load(); got != 2 {
				t.Fatalf("got %d downloads, want 2", got)
			}
		})
	}
}
