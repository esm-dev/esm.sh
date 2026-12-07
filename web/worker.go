package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/esm-dev/esm.sh/internal/deno"
	"github.com/esm-dev/esm.sh/internal/website"
)

func (s *Handler) loadCompiler(ctx context.Context, compiler, version, filename, code string) (string, string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", "", err
	}
	binary := deno.Path(filepath.Join(dir, "esm.sh"))
	if err := deno.Ensure(binary); err != nil {
		return "", "", err
	}
	var script string
	imports := map[string]string{}
	args := []string{"run", "--no-config", "--no-lock", "--no-prompt", "--quiet", "--node-modules-dir=none"}
	switch compiler {
	case "react", "preact":
		data, err := efs.ReadFile("internal/tsx.js")
		if err != nil {
			return "", "", err
		}
		script = string(data)
		args = append(args, "--unstable-raw-imports", "--min-dep-age=0")
	case "svelte":
		script = website.SvelteLoader
		imports["svelte/compiler"] = "npm:svelte@" + version + "/compiler"
	case "vue":
		script = website.VueLoader
		imports["@vue/compiler-sfc"] = "npm:@vue/compiler-sfc@" + version + "/dist/compiler-sfc.esm-browser.js"
		imports["@esm.sh/vue-compiler"] = "npm:@esm.sh/vue-compiler@1.0.1"
	case "tailwindcss":
		script = website.TailwindLoader
		if s.config.Dev {
			imports["@jridgewell/gen-mapping"] = "npm:@jridgewell/gen-mapping@0.3.13"
		}
		for _, subpath := range []string{"", "/index.css", "/theme.css", "/preflight.css", "/utilities.css"} {
			imports["tailwindcss"+subpath] = "npm:tailwindcss@" + version + subpath
		}
	default:
		return "", "", fmt.Errorf("unknown compiler %q", compiler)
	}
	im, err := json.Marshal(map[string]any{"imports": imports})
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	module := "data:text/javascript;base64," + base64.StdEncoding.EncodeToString([]byte(script))
	args = append(args, "--import-map=data:application/json;base64,"+base64.StdEncoding.EncodeToString(im), module, filename)
	cmd := exec.CommandContext(ctx, binary, args...)
	if s.config.Dev {
		cmd.Args = append(cmd.Args, "--dev", compiler)
	}
	cmd.Stdin = strings.NewReader(code)
	cmd.Env = append(os.Environ(), "DENO_NO_UPDATE_CHECK=1", "DENO_NO_PACKAGE_JSON=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		message := strings.ReplaceAll(strings.TrimSpace(stderr.String()), module, compiler+".js")
		return "", "", fmt.Errorf("%s compiler: %w %s", compiler, err, message)
	}
	flag, text, ok := bytes.Cut(out, []byte{'\n'})
	if !ok {
		return "", "", errors.New("invalid compiler output")
	}
	switch string(flag) {
	case "1":
		return "js", string(text), nil
	case "2":
		return "ts", string(text), nil
	default:
		return "", "", errors.New(string(text))
	}
}
