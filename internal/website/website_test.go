package website

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"testing"
)

func TestArchiveLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		size  int64
		kind  byte
	}{
		{"index.html", 101, 0, tar.TypeReg}, {"index.html", 1, MaxSize + 1, tar.TypeReg}, {"index.html", 1, 0, tar.TypeSymlink}, {"../index.html", 1, 0, tar.TypeReg},
	} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for i := range tc.count {
			name := tc.name
			if i > 0 {
				name = fmt.Sprintf("%d.txt", i)
			}
			err := tw.WriteHeader(&tar.Header{Name: name, Size: tc.size, Mode: 0644, Typeflag: tc.kind})
			if err != nil {
				t.Fatal(err)
			}
		}
		tw.Close()
		gz.Close()
		if _, err := ReadArchive(&buf); err == nil {
			t.Fatalf("accepted %v", tc)
		}
	}
}

func TestAppID(t *testing.T) {
	for _, src := range []string{`<meta name="appid" content="maple-abc012">`, `<META CONTENT="maple-abc012" NAME="appid">`, `<meta name="appid" name="maple-abc012">`} {
		id, _, err := AppID([]byte(src))
		if err != nil || id != "maple-abc012" {
			t.Fatal(id, err)
		}
	}
	for _, src := range []string{`<meta name="appid" content="mine">`, `<meta name="appid" content="maple-abc012"><meta name="appid" content="lake-abc012">`} {
		if _, _, err := AppID([]byte(src)); err == nil {
			t.Fatal("accepted invalid appid")
		}
	}
}
