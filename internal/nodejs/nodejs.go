package nodejs

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sync/singleflight"
)

const version = "26.14.0"

// BuiltinModules lists the Node.js built-in modules.
var BuiltinModules = map[string]bool{
	"assert":              true,
	"assert/strict":       true,
	"async_hooks":         true,
	"buffer":              true,
	"child_process":       true,
	"cluster":             true,
	"console":             true,
	"constants":           true,
	"crypto":              true,
	"dgram":               true,
	"diagnostics_channel": true,
	"dns":                 true,
	"dns/promises":        true,
	"domain":              true,
	"events":              true,
	"fs":                  true,
	"fs/promises":         true,
	"http":                true,
	"http2":               true,
	"https":               true,
	"inspector":           true,
	"inspector/promises":  true,
	"module":              true,
	"net":                 true,
	"os":                  true,
	"path":                true,
	"path/posix":          true,
	"path/win32":          true,
	"perf_hooks":          true,
	"process":             true,
	"punycode":            true,
	"querystring":         true,
	"readline":            true,
	"readline/promises":   true,
	"repl":                true,
	"stream":              true,
	"stream/consumers":    true,
	"stream/promises":     true,
	"stream/web":          true,
	"string_decoder":      true,
	"sys":                 true,
	"timers":              true,
	"timers/promises":     true,
	"tls":                 true,
	"trace_events":        true,
	"tty":                 true,
	"url":                 true,
	"util":                true,
	"util/types":          true,
	"v8":                  true,
	"vm":                  true,
	"wasi":                true,
	"worker_threads":      true,
	"zlib":                true,
}

var checksums = map[string]string{
	"darwin-arm64": "1c65aaa7d4f1a86e3448f09c536ea45f6e23e2ef472390eee080e9a8deb9a1fe",
	"darwin-x64":   "beb83702da2b17cef03a9b714ece776ccdc4cc424c21d6403e4f5d12d9a74ce8",
	"linux-arm64":  "206121672327663b8b41d73a3a72bd412f4e5d336aad55cbdb3abe4af06787c7",
	"linux-x64":    "a7fa9204c3f21869de0e3e6658ad8fbd119ade99de373d5791c3b72a7f34341c",
	"win-arm64":    "9293a4d810886722876081fb58cbc0eef998dbc680e49dbe05d7a38af5b909b3",
	"win-x64":      "14c768f33959dd5678c37be4d8c31784f6821dedd3b7fe49831858d6d1345623",
}

var installs singleflight.Group

func Install(ctx context.Context, cache string) (string, error) {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	platform := runtime.GOOS + "-" + arch
	base := "https://nodejs.org/dist/v" + version + "/"
	name := "node-v" + version + "-"
	entry := "bin/node"
	url := base + name + platform + ".tar.gz"
	if runtime.GOOS == "windows" {
		platform = "win-" + arch
		entry, url = "node.exe", base+platform+"/node.exe"
	}
	sum, ok := checksums[platform]
	if !ok {
		return "", fmt.Errorf("install Bun or Node.js for %s/%s", runtime.GOOS, arch)
	}
	return install(ctx, filepath.Join(cache, name+platform), entry, url, sum, false)
}

func InstallNPM(ctx context.Context, cache string) (string, error) {
	const release = "npm-10.9.4"
	return install(ctx, filepath.Join(cache, release), "bin/npm-cli.js", "https://registry.npmjs.org/npm/-/"+release+".tgz",
		"4bfba8a0c823024d1926ec9d97a37a00eb60fd2adf44b3d34a686fc32e8f51e4", true)
}

func install(ctx context.Context, dir, entry, url, checksum string, wholePackage bool) (string, error) {
	binary := filepath.Join(dir, entry)
	_, err, _ := installs.Do(dir, func() (any, error) {
		if _, err := os.Stat(binary); err == nil {
			return nil, nil
		}
		parent := filepath.Dir(dir)
		if err := os.MkdirAll(parent, 0755); err != nil {
			return nil, err
		}
		stage, err := os.MkdirTemp(parent, ".install-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(stage)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("download %s: %s", url, res.Status)
		}
		write := func(name string, mode os.FileMode, src io.Reader) error {
			local, err := filepath.Localize(name)
			if err != nil {
				return err
			}
			dest := filepath.Join(stage, local)
			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				return err
			}
			f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
			if err != nil {
				return err
			}
			_, err = io.Copy(f, src)
			return errors.Join(err, f.Close())
		}
		hash := sha256.New()
		data := io.TeeReader(res.Body, hash)
		if strings.HasSuffix(url, ".exe") {
			if err := write(entry, 0755, data); err != nil {
				return nil, err
			}
		} else {
			gz, err := gzip.NewReader(data)
			if err != nil {
				return nil, err
			}
			defer gz.Close()
			tr := tar.NewReader(gz)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					return nil, err
				}
				_, name, ok := strings.Cut(h.Name, "/")
				if ok && h.Typeflag == tar.TypeReg && (wholePackage || name == entry) {
					if err := write(name, os.FileMode(h.Mode), tr); err != nil {
						return nil, err
					}
				}
			}
			if _, err := io.Copy(io.Discard, data); err != nil {
				return nil, err
			}
		}
		if fmt.Sprintf("%x", hash.Sum(nil)) != checksum {
			return nil, fmt.Errorf("checksum mismatch for %s", url)
		}
		if _, err := os.Stat(filepath.Join(stage, entry)); err != nil {
			return nil, err
		}
		if err := os.Rename(stage, dir); err != nil {
			if _, statErr := os.Stat(binary); statErr != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	return binary, err
}
