package website

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

const (
	MaxFiles   = 100
	MaxSize    = 50 << 20
	MaxArchive = MaxSize + 1<<20
)

func ReadArchive(src io.Reader) (map[string][]byte, error) {
	gz, err := gzip.NewReader(src)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: MaxArchive}
	tr := tar.NewReader(limited)
	files := make(map[string][]byte)
	var size int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") || strings.Contains("/"+name, "/.") || !Supported(name) {
			return nil, fmt.Errorf("invalid website file %q", name)
		}
		if _, ok := files[name]; ok {
			return nil, fmt.Errorf("duplicate file %q", name)
		}
		if len(files) >= MaxFiles || h.Size > MaxSize-size {
			return nil, errors.New("website exceeds 100 files or 50 MiB")
		}
		size += h.Size
		data := make([]byte, h.Size)
		if _, err = io.ReadFull(tr, data); err != nil {
			return nil, err
		}
		files[name] = data
	}
	var padding [512]byte
	for {
		n, err := limited.Read(padding[:])
		if len(bytes.Trim(padding[:n], "\x00")) != 0 {
			return nil, errors.New("unexpected data after tar archive")
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if limited.N == 0 {
		return nil, errors.New("archive exceeds size limit")
	}
	if _, ok := files["index.html"]; !ok {
		return nil, errors.New("index.html is required")
	}
	return files, nil
}

func Archive(files map[string][]byte) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0644}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}
