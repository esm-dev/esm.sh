package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/esm-dev/esm.sh/internal/nodejs"
	"github.com/esm-dev/esm.sh/internal/website"
	esbuild "github.com/ije/esbuild-internal/api"
	"golang.org/x/sync/singleflight"
)

var compilers singleflight.Group

func (s *Handler) loadCompiler(ctx context.Context, compiler, version, filename, code string) (string, string, error) {
	var script string
	deps := map[string]string{}
	switch compiler {
	case "react", "preact":
		script = tsxLoader
		deps["@esm.sh/tsx"] = "1.5.4"
	case "svelte":
		script = website.SvelteLoader
		deps["svelte"] = version
	case "vue":
		script = website.VueLoader
		deps["@vue/compiler-sfc"] = version
		deps["@esm.sh/vue-compiler"] = "1.0.1"
	case "tailwindcss":
		script = website.TailwindLoader
		deps["@jridgewell/gen-mapping"] = "0.3.13"
		deps["tailwindcss"] = version
	default:
		return "", "", fmt.Errorf("unknown compiler %q", compiler)
	}

	dir, err := os.UserCacheDir()
	if err != nil {
		return "", "", err
	}
	cache := filepath.Join(dir, "esm.sh")
	setup, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	binary, err := exec.LookPath("bun")
	bun := err == nil
	if !bun {
		binary, err = exec.LookPath("node")
		if err != nil {
			binary, err = nodejs.Install(setup, cache)
			if err != nil {
				return "", "", err
			}
		}
	}

	manifest, _ := json.Marshal(map[string]any{"private": true, "dependencies": deps})
	key := sha256.Sum256(append(manifest, script...))
	dir = filepath.Join(cache, "compilers")
	module := filepath.Join(dir, fmt.Sprintf("%x.mjs", key[:16]))
	_, err, _ = compilers.Do(module, func() (any, error) {
		if _, err := os.Stat(module); err == nil {
			return nil, nil
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
		stage, err := os.MkdirTemp(dir, ".build-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(stage)
		if err := os.WriteFile(filepath.Join(stage, "package.json"), manifest, 0644); err != nil {
			return nil, err
		}
		var install *exec.Cmd
		if bun {
			install = exec.CommandContext(setup, binary, "install", "--ignore-scripts")
		} else {
			npm, err := exec.LookPath("npm")
			if err == nil && runtime.GOOS == "windows" {
				npm = filepath.Join(filepath.Dir(npm), "node_modules/npm/bin/npm-cli.js")
				_, err = os.Stat(npm)
			}
			if err != nil {
				npm, err = nodejs.InstallNPM(setup, cache)
				if err != nil {
					return nil, err
				}
			}
			if filepath.Ext(npm) == ".js" {
				install = exec.CommandContext(setup, binary, npm)
			} else {
				install = exec.CommandContext(setup, npm)
			}
			install.Args = append(install.Args, "install", "--ignore-scripts", "--no-audit", "--no-fund")
			install.Env = append(os.Environ(), "PATH="+filepath.Dir(binary)+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
		install.Dir = stage
		if out, err := install.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("install %s compiler: %w\n%s", compiler, err, out)
		}
		result := esbuild.Build(esbuild.BuildOptions{
			Stdin:    &esbuild.StdinOptions{Contents: script, ResolveDir: stage},
			Format:   esbuild.FormatESModule,
			Platform: esbuild.PlatformBrowser,
			Target:   esbuild.ES2022,
			Bundle:   true,
			Plugins: []esbuild.Plugin{{
				Name: "node-builtins",
				Setup: func(build esbuild.PluginBuild) {
					build.OnResolve(esbuild.OnResolveOptions{Filter: ".*"}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
						if strings.HasPrefix(args.Path, "node:") || nodejs.BuiltinModules[args.Path] {
							return esbuild.OnResolveResult{Path: "node:" + strings.TrimPrefix(args.Path, "node:"), External: true}, nil
						}
						return esbuild.OnResolveResult{}, nil
					})
				},
			}},
		})
		if len(result.Errors) > 0 {
			return nil, errors.New(result.Errors[0].Text)
		}
		temp := filepath.Join(stage, "compiler.mjs")
		if err := os.WriteFile(temp, result.OutputFiles[0].Contents, 0644); err != nil {
			return nil, err
		}
		if err := os.Rename(temp, module); err != nil {
			if _, statErr := os.Stat(module); statErr != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err != nil {
		return "", "", err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, module, filename)
	cmd.Dir = dir
	if s.config.Dev {
		cmd.Args = append(cmd.Args, "--dev", compiler)
	}
	cmd.Stdin = strings.NewReader(code)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("%s compiler: %w %s", compiler, err, strings.TrimSpace(stderr.String()))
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
