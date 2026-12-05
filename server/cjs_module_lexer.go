package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/esm-dev/esm.sh/internal/deno"
	"github.com/ije/gox/set"
	"github.com/ije/gox/term"
	"github.com/ije/gox/utils"
)

var cjsModuleLexerVersion = "1.2.1"
var cjsModuleLexerIgnoredPackages = set.New(
	"@babel/types",
	"cheerio",
	"graceful-fs",
	"he",
	"lodash",
	"lz-string",
	"maplibre-gl",
	"pako",
	"postcss-selector-parser",
	"prop-types",
	"react-draggable",
	"safe-buffer",
	"stream-browserify",
	"typescript",
	"vscode-oniguruma",
	"vscode-textmate",
	"web-streams-ponyfill",
)

type cjsModuleLexerResult struct {
	Exports  []string `json:"exports,omitempty"`
	Reexport string   `json:"reexport,omitempty"`
}

func cjsModuleLexer(b *BuildContext, cjsEntry string) (ret cjsModuleLexerResult, err error) {
	useDeno := cjsModuleLexerIgnoredPackages.Has(b.esmPath.PkgName)
	version := cjsModuleLexerVersion
	if useDeno {
		version = "deno-" + deno.Version
	}
	h := sha1.New()
	// warning: bump the suffix when the cached export filtering changes
	h.Write([]byte(version + "-2"))
	h.Write([]byte(cjsEntry))
	h.Write([]byte(b.getNodeEnv()))
	cacheFileName := path.Join(b.wd, ".cjs-module-lexer", base64.RawURLEncoding.EncodeToString(h.Sum(nil))+".json")

	// check the cache first
	if utils.ParseJSONFile(cacheFileName, &ret) == nil {
		return
	}
	ret = cjsModuleLexerResult{}

	start := time.Now()
	defer func() {
		if err == nil {
			if DEBUG {
				b.logger.Debugf("[cjsModuleLexer] parse %s in %s", path.Join(b.esmPath.PkgName, cjsEntry), time.Since(start))
			}
			// write to a temp file first, a truncated cache file would never be repaired
			if data, e := json.Marshal(ret); e == nil && ensureDir(path.Dir(cacheFileName)) == nil {
				tmpFile := fmt.Sprintf("%s.%d.tmp", cacheFileName, time.Now().UnixNano())
				if os.WriteFile(tmpFile, data, 0644) != nil || os.Rename(tmpFile, cacheFileName) != nil {
					os.Remove(tmpFile)
				}
			}
		}
	}()

	if useDeno {
		denoPath := deno.Path(config.WorkDir)
		err = doOnce("check-deno", func() (err error) {
			return deno.Ensure(denoPath)
		})
		if err != nil {
			return
		}
		// The specifier is built from package metadata, so encode it as a JS
		// string literal instead of interpolating it into one.
		var specifier []byte
		specifier, err = json.Marshal("npm:" + path.Join(b.esmPath.PackageId(), cjsEntry))
		if err != nil {
			return
		}
		// a unique `.mjs` file: concurrent builds must not share it, and deno treats a `.cjs` script as CommonJS
		var f *os.File
		f, err = os.CreateTemp(b.wd, "reveal-*.mjs")
		if err != nil {
			return
		}
		js := f.Name()
		defer os.Remove(js)
		_, err = fmt.Fprintf(f, `console.log(JSON.stringify(Object.keys((await import(%s)).default)))`, specifier)
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			return
		}
		cancelCtx, cancel := context.WithTimeout(b.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(cancelCtx,
			denoPath,
			"run",
			"--allow-env",
			// This child imports an untrusted package: withhold the variables
			// server/config.go reads esm.sh's own credentials from.
			"--deny-env=NPM_TOKEN,NPM_USER,NPM_PASSWORD,NPM_REGISTRY,STORAGE_ACCESS_KEY_ID,STORAGE_SECRET_ACCESS_KEY,GITHUB_CLIENT_SECRET,CLOUDFLARE_API_TOKEN,PURGE_GITHUB_CLIENT_SECRET,PURGE_CLOUDFLARE_API_TOKEN,AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY,AWS_SESSION_TOKEN",
			"--no-prompt",
			"--no-config",
			"--no-lock",
			"--quiet",
			js)
		cmd.Env = append(os.Environ(), "DENO_NO_UPDATE_CHECK=1")
		var data []byte
		data, err = cmd.Output()
		if err != nil {
			err = errors.New("cjsModuleLexer(fallback mode): " + err.Error())
			return
		}
		var namedExports []string
		err = json.Unmarshal(data, &namedExports)
		if err != nil {
			err = errors.New("cjsModuleLexer(fallback mode): " + err.Error())
			return
		}
		for _, name := range namedExports {
			if isJsIdentifier(name) && name != "default" {
				ret.Exports = append(ret.Exports, name)
			}
		}
		return
	}

	err = doOnce("install-cjs-module-lexer", func() (err error) {
		err = installCjsModuleLexerContext(b.Context())
		return
	})
	if err != nil {
		return
	}

	retried := false
RETRY:

	ctx, cancel := context.WithTimeout(b.Context(), time.Minute)
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	defer cancel()

	cmd := exec.CommandContext(ctx, path.Join(config.WorkDir, fmt.Sprintf("bin/cjs-module-lexer-%s", cjsModuleLexerVersion)), path.Join(b.esmPath.PkgName, cjsEntry))
	cmd.Dir = b.wd
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = append(os.Environ(), "NODE_ENV="+b.getNodeEnv())

	err = cmd.Run()
	if err != nil {
		if stderr.Len() > 0 {
			msg := strings.TrimSpace(stderr.String())
			if header, message, ok := strings.Cut(msg, "\n"); ok && strings.HasPrefix(header, "thread 'main' ") && strings.Contains(header, " panicked at ") {
				formattedMessage, _, _ := strings.Cut(message, "\n")
				if strings.HasPrefix(formattedMessage, "failed to resolve reexport: NotFound(") && !retried {
					retried = true
					// install dependencies and retry
					err = b.npmrc.installDependenciesContext(b.Context(), b.wd, b.pkgJson, true, b.args.Deps)
					if err != nil {
						return
					}
					goto RETRY
				}
				err = fmt.Errorf("cjsModuleLexer: %s", formattedMessage)
			} else {
				err = fmt.Errorf("cjsModuleLexer: %s", msg)
			}
		} else {
			err = fmt.Errorf("cjsModuleLexer: %v", err)
		}
		return
	}

	r := bufio.NewReader(stdout)
	for {
		line, e := r.ReadString('\n')
		if e != nil {
			break
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "@") {
			ret.Reexport = line[1:]
			break
		} else if isJsIdentifier(line) && line != "default" {
			ret.Exports = append(ret.Exports, line)
		}
	}
	return
}

func installCjsModuleLexerContext(ctx context.Context) (err error) {
	installDir := path.Join(config.WorkDir, "bin")
	installPath := path.Join(installDir, fmt.Sprintf("cjs-module-lexer-%s", cjsModuleLexerVersion))

	// use dev version of cjs-module-lexer if exists
	// clone https://github.com/esm-dev/cjs-module-lexer to the same directory of esm.sh and run `cargo build --release -p native`
	if DEBUG {
		localBuild := "../cjs-module-lexer/target/release/native"
		if existsFile(localBuild) {
			if err = ensureDir(installDir); err != nil {
				return err
			}
			_, err = utils.CopyFile(localBuild, path.Join(installDir, "cjs-module-lexer-dev"))
			if err == nil {
				cjsModuleLexerVersion = "dev"
			}
			return
		}
	}

	if existsFile(installPath) {
		return
	}

	url, err := getCjsModuleLexerDownloadURL()
	if err != nil {
		return
	}

	if DEBUG {
		fmt.Println(term.Dim(fmt.Sprintf("Downloading %s...", path.Base(url))))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()

	if res.StatusCode != 200 {
		return fmt.Errorf("failed to download cjs-module-lexer: %s", res.Status)
	}

	gr, err := gzip.NewReader(&contextReader{ctx: ctx, reader: res.Body})
	if err != nil {
		return fmt.Errorf("failed to decompress cjs-module-lexer: %v", err)
	}
	defer gr.Close()

	if err = ensureDir(installDir); err != nil {
		return err
	}
	f, err := os.CreateTemp(installDir, ".cjs-module-lexer-*")
	if err != nil {
		return fmt.Errorf("failed to create cjs-module-lexer: %v", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()

	if _, err = io.Copy(f, &contextReader{ctx: ctx, reader: gr}); err != nil {
		return err
	}
	if err = f.Chmod(0755); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), installPath)
}

func getCjsModuleLexerDownloadURL() (string, error) {
	var arch string
	var os string

	switch runtime.GOARCH {
	case "arm64":
		arch = "aarch64"
	case "amd64", "386":
		arch = "x86_64"
	default:
		return "", errors.New("unsupported architecture: " + runtime.GOARCH)
	}

	switch runtime.GOOS {
	case "darwin":
		os = "apple-darwin"
	case "linux":
		os = "unknown-linux-gnu"
	default:
		return "", errors.New("unsupported os: " + runtime.GOOS)
	}

	return fmt.Sprintf("https://github.com/esm-dev/cjs-module-lexer/releases/download/v%s/cjs-module-lexer-%s-%s.gz", cjsModuleLexerVersion, arch, os), nil
}
