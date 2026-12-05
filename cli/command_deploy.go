package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/esm-dev/esm.sh/internal/website"
)

func deployCommand() error {
	const usage = "Usage: esm.sh deploy [directory]"
	args, help := parseCommandFlags()
	if help {
		fmt.Println(usage)
		return nil
	}
	if len(args) > 1 {
		return errors.New(usage)
	}
	api, err := authenticatedAPI()
	if err != nil {
		return err
	}
	rootDir := "."
	if len(args) > 0 {
		rootDir = args[0]
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return err
	}
	defer root.Close()
	files := map[string][]byte{}
	var size int64
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !website.Supported(name) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if len(files) == website.MaxFiles || info.Size() > website.MaxSize-size {
			return errors.New("website exceeds 100 files or 50 MiB")
		}
		f, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, website.MaxSize-size+1))
		if err != nil {
			return err
		}
		size += int64(len(data))
		if size > website.MaxSize {
			return errors.New("website exceeds 50 MiB")
		}
		files[name] = data
		return nil
	})
	if err != nil {
		return err
	}
	index, ok := files["index.html"]
	if !ok {
		return errors.New("index.html is required")
	}
	id, insert, err := website.AppID(index)
	if err != nil {
		return err
	}
	var out struct {
		AppID   string
		Version int
		URL     string
		Warning string
	}
	if id == "" {
		if err := api.post("deploy", nil, "", http.StatusCreated, &out); err != nil {
			return err
		}
		if !website.ValidID.MatchString(out.AppID) || len(out.AppID) > 63 {
			return errors.New("server returned an invalid appid")
		}
		tag := []byte("\n<meta name=\"appid\" content=\"" + out.AppID + "\">\n")
		if size+int64(len(tag)) > website.MaxSize {
			return errors.New("website exceeds 50 MiB with appid")
		}
		updated := make([]byte, 0, len(index)+len(tag))
		updated = append(updated, index[:insert]...)
		updated = append(updated, tag...)
		updated = append(updated, index[insert:]...)
		// [warning] preserve the issued ID locally before uploading so a failed deploy can be retried.
		info, err := root.Stat("index.html")
		if err != nil {
			return err
		}
		current, err := root.ReadFile("index.html")
		if err != nil {
			return err
		}
		if !bytes.Equal(current, index) {
			return errors.New("index.html changed during deploy")
		}
		if err = replaceFile(root, "index.html", updated, info.Mode().Perm()); err != nil {
			return err
		}
		files["index.html"] = updated
	}
	archive, err := website.Archive(files)
	if err != nil {
		return err
	}
	if err := api.post("deploy", archive, "application/gzip", http.StatusCreated, &out); err != nil {
		return err
	}
	if out.Warning != "" {
		fmt.Fprintln(os.Stderr, out.Warning)
	}
	fmt.Printf("Deployed version %d to %s\n", out.Version, out.URL)
	return nil
}
