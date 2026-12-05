package cli

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/esm-dev/esm.sh/internal/website"
	"golang.org/x/term"
)

func remoteCommand(command string) error {
	args, help := parseCommandFlags()
	usage := "Usage: esm.sh " + command
	switch command {
	case "deploy":
		usage += " [directory]"
	case "purge":
		usage += " <package|url>"
	}
	if help {
		fmt.Println(usage)
		return nil
	}
	if len(args) > 1 || command == "login" && len(args) != 0 || command == "purge" && (len(args) == 0 || strings.TrimSpace(args[0]) == "") {
		return errors.New(usage)
	}
	origin := strings.TrimRight(os.Getenv("ESM_SH_ORIGIN"), "/")
	if origin == "" {
		origin = "https://esm.sh"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return errors.New("ESM_SH_ORIGIN must be an HTTPS origin or a local HTTP origin")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	sessionFile := filepath.Join(dir, "esm.sh", "sessions", fmt.Sprintf("%x", sha256.Sum256([]byte(origin))))
	client := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if command == "login" {
		fmt.Printf("Open %s/login and sign in with GitHub.\nPaste the session token: ", origin)
		var token []byte
		if term.IsTerminal(int(os.Stdin.Fd())) {
			token, err = term.ReadPassword(int(os.Stdin.Fd()))
		} else {
			token, err = bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadBytes('\n')
			if err == io.EOF {
				err = nil
			}
		}
		fmt.Println()
		if err != nil {
			return err
		}
		token = bytes.TrimSpace(token)
		req, _ := http.NewRequest("GET", origin+"/login", nil)
		req.Header.Set("Authorization", "Bearer "+string(token))
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		var user struct{ Login string }
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&user) != nil || user.Login == "" {
			return errors.New("invalid or expired login")
		}
		if err = os.MkdirAll(filepath.Dir(sessionFile), 0700); err != nil {
			return err
		}
		sessions, err := os.OpenRoot(filepath.Dir(sessionFile))
		if err != nil {
			return err
		}
		defer sessions.Close()
		if err = replaceWebsiteFile(sessions, filepath.Base(sessionFile), token, 0600); err != nil {
			return err
		}
		fmt.Println("Signed in as " + user.Login)
		return nil
	}
	token, err := os.ReadFile(sessionFile)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("run esm.sh login first")
	}
	if err != nil {
		return err
	}
	post := func(body io.Reader, contentType string, wantStatus int, result any) error {
		req, err := http.NewRequest(http.MethodPost, origin+"/"+command, body)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+string(token))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != wantStatus {
			var failure struct{ Message string }
			json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&failure)
			return fmt.Errorf("%s: %s %s", command, res.Status, failure.Message)
		}
		return json.NewDecoder(res.Body).Decode(result)
	}
	if command == "purge" {
		body, err := json.Marshal(map[string]string{"url": args[0]})
		if err != nil {
			return err
		}
		var out struct {
			Package, Version string
			ResolutionOnly   bool
		}
		if err := post(bytes.NewReader(body), "application/json", http.StatusOK, &out); err != nil {
			return err
		}
		if out.ResolutionOnly {
			fmt.Printf("Refreshed version resolution for %s@%s\n", out.Package, out.Version)
		} else {
			fmt.Printf("Purged %s@%s\n", out.Package, out.Version)
		}
		return nil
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
		if err := post(nil, "", http.StatusCreated, &out); err != nil {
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
		if err = replaceWebsiteFile(root, "index.html", updated, info.Mode().Perm()); err != nil {
			return err
		}
		files["index.html"] = updated
	}
	archive, err := website.Archive(files)
	if err != nil {
		return err
	}
	if err := post(archive, "application/gzip", http.StatusCreated, &out); err != nil {
		return err
	}
	if out.Warning != "" {
		fmt.Fprintln(os.Stderr, out.Warning)
	}
	fmt.Printf("Deployed version %d to %s\n", out.Version, out.URL)
	return nil
}

func replaceWebsiteFile(root *os.Root, name string, data []byte, mode fs.FileMode) error {
	tmp := ".esm-deploy-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
