package cli

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/esm-dev/esm.sh/internal/website"
)

const deployHelpMessage = `Publish a new version of a no-build website

Usage: esm.sh deploy [options] [directory]

Examples:
  esm.sh login
  esm.sh deploy ./blog
  esm.sh deploy --name=blog ./blog

Arguments:
  directory   Website directory containing index.html (default: current directory)

Options:
  --name=<website-name>  Use this name after your GitHub username
  --help, -h             Show help message
`

func deployCommand() error {
	endpoint := "deploy"
	flag.Func("name", "website name", func(name string) error {
		if !website.ValidSiteName.MatchString(name) {
			return errors.New("use only lowercase letters and digits")
		}
		endpoint = "deploy?name=" + name
		return nil
	})
	args, help := parseCommandFlags(deployHelpMessage)
	if help {
		fmt.Print(deployHelpMessage)
		return nil
	}
	if len(args) > 1 {
		return errors.New(strings.TrimSpace(deployHelpMessage))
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
	var directory website.Directory
	files, size, err := directory.Read(root)
	if err != nil {
		return err
	}
	if n := len(directory.Skipped); n > 0 {
		more := ""
		if n > 10 {
			more = fmt.Sprintf(" and %d more", n-10)
		}
		fmt.Fprintf(os.Stderr, "Skipped unsupported files or symlinks: %s%s\n", strings.Join(directory.Skipped[:min(n, 10)], ", "), more)
	}
	index := files["index.html"]
	page, err := website.ParseIndexHTML(index)
	if err != nil {
		return err
	}
	id := page.AppID
	if id == "" {
		// run every local check before reserving an ID, each reservation uses the account quota.
		id = page.LegacyAppID
		if size+int64(len(page.WithAppID(index, cmp.Or(id, strings.Repeat("x", 63))))-len(index)) > website.MaxSize {
			return errors.New("website exceeds 50 MiB with appid")
		}
		info, err := root.Stat("index.html")
		if err != nil {
			return err
		}
		probe := ".esm-" + rand.Text()
		f, err := root.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		f.Close()
		root.Remove(probe)
		if id == "" {
			var reservation struct{ AppID string }
			if err := api.post(endpoint, nil, "", http.StatusCreated, &reservation); err != nil {
				return err
			}
			id = reservation.AppID
			if !website.ValidID(id) {
				return errors.New("server returned an invalid appid")
			}
		}
		// preserve the issued ID locally before uploading so a failed deploy can be retried.
		current, err := root.ReadFile("index.html")
		if err != nil {
			return err
		}
		if !bytes.Equal(current, index) {
			return errors.New("index.html changed during deploy")
		}
		updated := page.WithAppID(index, id)
		if err = replaceFile(root, "index.html", updated, info.Mode().Perm()); err != nil {
			return err
		}
		files["index.html"] = updated
	}
	archive, err := website.Archive(files)
	if err != nil {
		return err
	}
	uploadSize := archive.Len()
	var out struct {
		AppID   string
		Version int
		URL     string
		Warning string
	}
	if err := api.post(endpoint, archive, "application/gzip", http.StatusCreated, &out); err != nil {
		return err
	}
	if out.AppID != id || out.Version < 1 || out.URL == "" {
		return errors.New("invalid deployment response, check the website before retrying")
	}
	if out.Warning != "" {
		fmt.Fprintln(os.Stderr, out.Warning)
	}
	sizeText := fmt.Sprintf("%.2f MB", float64(uploadSize)/1_000_000)
	if uploadSize < 1_000 {
		sizeText = fmt.Sprintf("%d B", uploadSize)
	} else if uploadSize < 1_000_000 {
		sizeText = fmt.Sprintf("%.2f KB", float64(uploadSize)/1_000)
	}
	fmt.Printf("✨ Deployed website to %s (version %d, %s)\n", out.URL, out.Version, sizeText)
	return nil
}
