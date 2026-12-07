package cli

import (
	"bytes"
	"errors"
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

Arguments:
  directory   Website directory containing index.html (default: current directory)

Options:
  --help, -h  Show help message
`

func deployCommand() error {
	args, help := parseCommandFlags(deployHelpMessage)
	if help {
		fmt.Print(deployHelpMessage)
		return nil
	}
	if len(args) > 1 {
		return errors.New(strings.TrimSpace(deployHelpMessage))
	}
	api, err := authenticatedAPI(os.Getenv("ESM_SH_ORIGIN"))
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
	index := files["index.html"]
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
	uploadSize := archive.Len()
	if err := api.post("deploy", archive, "application/gzip", http.StatusCreated, &out); err != nil {
		return err
	}
	if out.Warning != "" {
		fmt.Fprintln(os.Stderr, out.Warning)
	}
	fmt.Printf("✨ Deployed website to %s (version %d, %s)\n", out.URL, out.Version, formatUploadSize(uploadSize))
	return nil
}

func formatUploadSize(size int) string {
	switch {
	case size < 1_000:
		return fmt.Sprintf("%d B", size)
	case size < 1_000_000:
		return fmt.Sprintf("%.2f KB", float64(size)/1_000)
	default:
		return fmt.Sprintf("%.2f MB", float64(size)/1_000_000)
	}
}
