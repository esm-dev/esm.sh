package website

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
)

type Directory struct {
	files    map[string][]byte
	info     map[string]fs.FileInfo
	Revision int
	NoLimits bool
	Skipped  []string
}

func (dir *Directory) Read(root *os.Root) (map[string][]byte, int64, error) {
	files := map[string][]byte{}
	stats := map[string]fs.FileInfo{}
	changed := false
	var skipped []string
	var size int64
	maxFiles, maxSize := MaxFiles, int64(MaxSize)
	if dir.NoLimits {
		// [warning] the deploy limits must not break the local dev server.
		maxFiles, maxSize = math.MaxInt, math.MaxInt64>>1
	}
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !Supported(name) {
			if !d.IsDir() {
				skipped = append(skipped, name)
			}
			return nil
		}
		if !dir.NoLimits && !validName(name) {
			return fmt.Errorf("invalid website file %q", name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if len(files) == maxFiles || info.Size() > maxSize-size {
			return errors.New("website exceeds 100 files or 50 MiB")
		}
		stats[name] = info
		if prev := dir.info[name]; prev != nil && prev.ModTime().Equal(info.ModTime()) && int64(len(dir.files[name])) == info.Size() && prev.Size() == info.Size() && os.SameFile(prev, info) {
			files[name] = dir.files[name]
			size += int64(len(files[name]))
			return nil
		}
		changed = true
		f, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxSize-size+1))
		if err != nil {
			return err
		}
		size += int64(len(data))
		if size > maxSize {
			return errors.New("website exceeds 50 MiB")
		}
		files[name] = data
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	_, ok := files["index.html"]
	if !ok {
		return nil, 0, errors.New("index.html is required")
	}
	dir.Skipped = skipped
	if changed || len(files) != len(dir.files) {
		dir.Revision++
		dir.files, dir.info = files, stats
	}
	return dir.files, size, nil
}
