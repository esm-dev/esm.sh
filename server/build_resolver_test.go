package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	esbuild "github.com/ije/esbuild-internal/api"
	"github.com/ije/gox/log"
	"github.com/ije/gox/set"
)

func TestResolveExternalModuleSideEffects(t *testing.T) {
	for _, specifier := range []string{"example", "example/init"} {
		for _, tt := range []struct {
			name    string
			listed  []string
			pure    bool
			missing bool
			keep    bool
		}{
			{name: "listed", listed: []string{"./init.js"}, keep: true},
			{name: "listed without dot", listed: []string{"init.js"}, keep: true},
			{name: "glob", listed: []string{"*.js"}, keep: true},
			{name: "dot glob", listed: []string{"./*.js"}, keep: true},
			{name: "globstar", listed: []string{"./**/init.js"}, keep: true},
			{name: "unmatched glob", listed: []string{"*.css", "./lib/*.js"}},
			{name: "unlisted", listed: []string{"./other.js"}},
			{name: "unspecified", keep: true},
			{name: "false", pure: true},
			{name: "unresolved", listed: []string{"./other.js"}, missing: true, keep: true},
		} {
			t.Run(specifier+"/"+tt.name, func(t *testing.T) {
				wd := t.TempDir()
				pkgDir := filepath.Join(wd, "node_modules", "example")
				if err := os.MkdirAll(pkgDir, 0755); err != nil {
					t.Fatal(err)
				}
				if !tt.missing {
					if err := os.WriteFile(filepath.Join(pkgDir, "init.js"), []byte("globalThis.initialized = true; export {};"), 0644); err != nil {
						t.Fatal(err)
					}
				}
				ctx := &BuildContext{
					wd: wd, target: "es2022", esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
					pkgJson: &npm.PackageJSON{
						Name: "example", Version: "1.0.0", Type: "module", Main: "./init.js",
						SideEffects: *set.NewReadOnly(tt.listed...), SideEffectsFalse: tt.pure,
					},
				}
				resolved, sideEffects, err := ctx.resolveExternalModule(specifier, esbuild.ResolveJSImportStatement, false, false)
				if err != nil {
					t.Fatal(err)
				}
				result := esbuild.Build(esbuild.BuildOptions{
					Stdin:  &esbuild.StdinOptions{Contents: fmt.Sprintf("import %q; export const value = 1;", specifier)},
					Bundle: true, Format: esbuild.FormatESModule,
					Plugins: []esbuild.Plugin{{Name: "external", Setup: func(build esbuild.PluginBuild) {
						build.OnResolve(esbuild.OnResolveOptions{Filter: ".*"}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
							return esbuild.OnResolveResult{Path: resolved, External: true, SideEffects: sideEffects}, nil
						})
					}}},
				})
				if len(result.Errors) != 0 {
					t.Fatal(result.Errors)
				}
				output := string(result.OutputFiles[0].Contents)
				if strings.Contains(output, resolved) != tt.keep {
					t.Fatalf("import retained = %v, want %v:\n%s", !tt.keep, tt.keep, output)
				}
			})
		}
	}
}

func TestResolveExternalModuleScopedFork(t *testing.T) {
	for _, dependency := range []string{"", "dependencies", "peerDependencies"} {
		for _, subpath := range []string{"", "/tsl"} {
			t.Run(dependency+subpath, func(t *testing.T) {
				pkg := &npm.PackageJSON{Name: "@scope/three", Version: "1.0.0"}
				want := "/@scope/three@1.0.0/es2022/"
				switch dependency {
				case "dependencies":
					pkg.Dependencies = map[string]string{"three": "2.0.0"}
					want = "/three@2.0.0/es2022/"
				case "peerDependencies":
					pkg.PeerDependencies = map[string]string{"three": "2.0.0"}
					want = "/three@2.0.0/es2022/"
				}
				if subpath == "" {
					want += "three.mjs"
				} else {
					want += "tsl.mjs"
				}
				ctx := &BuildContext{target: "es2022", esmPath: EsmPath{PkgName: pkg.Name, PkgVersion: pkg.Version}, pkgJson: pkg}
				got, _, err := ctx.resolveExternalModule("three"+subpath, esbuild.ResolveJSImportStatement, false, false)
				if err != nil || got != want {
					t.Fatalf("resolved = %q, %v; want %q", got, err, want)
				}
			})
		}
	}
}

func TestBuildModuleScopedForkSubpath(t *testing.T) {
	wd := t.TempDir()
	pkgDir := filepath.Join(wd, "node_modules", "@scope", "three")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "addon.js"), []byte(`export { value } from "three/tsl";`), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := storage.NewFSStorage(filepath.Join(wd, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger, err := log.New("")
	if err != nil {
		t.Fatal(err)
	}
	logger.SetOutput(io.Discard)
	ctx := &BuildContext{
		wd: wd, target: "es2022", storage: fs, logger: logger, npmrc: &NpmRC{},
		esmPath: EsmPath{PkgName: "@scope/three", PkgVersion: "1.0.0", SubPath: "addon"},
		pkgJson: &npm.PackageJSON{Name: "@scope/three", Version: "1.0.0", Type: "module", Types: "./index.d.ts"},
	}
	meta, _, err := ctx.buildModule(false)
	if err != nil {
		t.Fatal(err)
	}
	f, _, err := fs.Get(ctx.getSavePath())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	output, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	const want = "/@scope/three@1.0.0/es2022/tsl.mjs"
	if len(meta.Imports) != 1 || meta.Imports[0] != want || !strings.Contains(string(output), want) {
		t.Fatalf("expected subpath import, got %v:\n%s", meta.Imports, output)
	}
}

func TestResolveEntryWildcardSuffix(t *testing.T) {
	wd := t.TempDir()
	pkgDir := filepath.Join(wd, "node_modules", "example", "src")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, filename := range []string{"one.js", "one.d.ts"} {
		if err := os.WriteFile(filepath.Join(pkgDir, filename), []byte("export {};"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct{ pattern, subpath string }{
		{"./features/*-feature", "features/one-feature"},
		{"./*.js", "one.js"},
		{"./features/*.js", "features/one.js"},
		{"./features/*.mjs", "features/one.mjs"},
		{"./features/*.cjs", "features/one.cjs"},
		{"./features/*-feature.js", "features/one-feature.js"},
	} {
		for i, conditions := range []any{
			"./src/*.js",
			npm.NewJSONObject([]string{"types", "import"}, map[string]any{"types": "./src/*.d.ts", "import": "./src/*.js"}),
		} {
			t.Run(fmt.Sprintf("%s/%d", tt.pattern, i), func(t *testing.T) {
				esm, _, _, _, _, err := parseEsmPathSyntax("/example@1.0.0/" + tt.subpath)
				if err != nil {
					t.Fatal(err)
				}
				ctx := &BuildContext{
					wd: wd, target: "es2022", esmPath: esm,
					pkgJson: &npm.PackageJSON{
						Name: "example", Version: "1.0.0", Type: "module",
						Exports: npm.NewJSONObject([]string{tt.pattern}, map[string]any{tt.pattern: conditions}),
					},
				}
				if entry := ctx.resolveEntry(esm); entry.main != "./src/one.js" || entry.types != "./src/one.d.ts" || !entry.module {
					t.Fatalf("unexpected entry: %+v", entry)
				}
			})
		}
	}
	for _, tt := range []struct {
		pattern, subpath, want string
		match                  bool
	}{
		{"./features/*", "features/one", "one", true},
		{"./features/*-feature", "features/one-feature", "one", true},
		{"./features/*-feature", "features/nested/one-feature", "nested/one", true},
		{"./features/*-feature", "features/one", "", false},
		{"./features/*-feature", "other/one-feature", "", false},
		{"./features/*features", "features", "", false},
	} {
		if got, ok := matchAsteriskExport(tt.pattern, tt.subpath); got != tt.want || ok != tt.match {
			t.Errorf("match(%q, %q) = %q, %v; want %q, %v", tt.pattern, tt.subpath, got, ok, tt.want, tt.match)
		}
	}
}

func TestResolveExternalAllSelfModule(t *testing.T) {
	for _, tt := range []struct {
		name, specifier, external, want string
		noExports                       bool
	}{
		{name: "private", specifier: "@scope/example/dist/shared-hash", want: "./dist/shared-hash.mjs"},
		{name: "explicit package", specifier: "@scope/example/dist/shared-hash", external: "@scope/example", want: "@scope/example/dist/shared-hash"},
		{name: "explicit namespace", specifier: "@scope/example/dist/shared-hash", external: "@scope", want: "@scope/example/dist/shared-hash"},
		{name: "main", specifier: "@scope/example", want: "@scope/example"},
		{name: "public", specifier: "@scope/example/public", want: "@scope/example/public"},
		{name: "wildcard", specifier: "@scope/example/features/one", want: "@scope/example/features/one"},
		{name: "no exports", specifier: "@scope/example/dist/shared-hash", noExports: true, want: "@scope/example/dist/shared-hash"},
		{name: "dependency", specifier: "dependency/private", want: "dependency/private"},
		{name: "builtin", specifier: "node:fs", want: "node:fs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := &npm.PackageJSON{
				Name: "@scope/example", Version: "1.0.0", Type: "module",
				Exports: npm.NewJSONObject([]string{".", "./public", "./features/*"}, map[string]any{
					".": "./index.js", "./public": "./public.js", "./features/*": "./features/*.js",
				}),
			}
			if tt.noExports {
				pkg.Exports = npm.JSONObject{}
			}
			ctx := &BuildContext{
				target: "es2022", externalAll: true, pkgJson: pkg,
				esmPath: EsmPath{PkgName: pkg.Name, PkgVersion: pkg.Version},
			}
			if tt.external != "" {
				ctx.args.External = *set.NewReadOnly(tt.external)
			}
			got, _, err := ctx.resolveExternalModule(tt.specifier, esbuild.ResolveJSImportStatement, false, false)
			if err != nil || got != tt.want {
				t.Fatalf("resolved = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestBuildModuleExternalAllSplitting(t *testing.T) {
	wd := t.TempDir()
	pkgDir := filepath.Join(wd, "node_modules", "@scope", "example", "dist")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	for filename, contents := range map[string]string{
		"index.js":       `export { state } from "./shared-hash.js";`,
		"other.js":       `export { state } from "./shared-hash.js";`,
		"shared-hash.js": `import { value } from "dependency"; export const state = { value };`,
	} {
		if err := os.WriteFile(filepath.Join(pkgDir, filename), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := storage.NewFSStorage(filepath.Join(wd, "storage"))
	if err != nil {
		t.Fatal(err)
	}
	logger, err := log.New("")
	if err != nil {
		t.Fatal(err)
	}
	logger.SetOutput(io.Discard)
	pkg := &npm.PackageJSON{
		Name: "@scope/example", Version: "1.0.0", Type: "module", Types: "./index.d.ts",
		Exports:      npm.NewJSONObject([]string{".", "./other"}, map[string]any{".": "./dist/index.js", "./other": "./dist/other.js"}),
		Dependencies: map[string]string{"dependency": "1.0.0"},
	}
	for _, subPath := range []string{"", "other", "dist/shared-hash"} {
		t.Run(subPath, func(t *testing.T) {
			ctx := &BuildContext{
				wd: wd, target: "es2022", externalAll: true, storage: fs, logger: logger, npmrc: &NpmRC{}, pkgJson: pkg,
				esmPath: EsmPath{PkgName: pkg.Name, PkgVersion: pkg.Version, SubPath: subPath},
			}
			ctx.analyzeSplitting()
			if ctx.splitting == nil || !ctx.splitting.Has("dist/shared-hash.js") {
				t.Fatal("shared module was not split")
			}
			meta, _, err := ctx.buildModule(false)
			if err != nil {
				t.Fatal(err)
			}
			f, _, err := fs.Get(ctx.getSavePath())
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			output, err := io.ReadAll(f)
			if err != nil {
				t.Fatal(err)
			}
			want := `"./dist/shared-hash.mjs"`
			if subPath == "dist/shared-hash" {
				want = `"dependency"`
				if len(meta.Imports) != 0 {
					t.Fatalf("dependency must remain external, got %v", meta.Imports)
				}
			} else if len(meta.Imports) != 1 || meta.Imports[0] != "/*@scope/example@1.0.0/es2022/dist/shared-hash.mjs" {
				t.Errorf("unexpected shared module imports: %v", meta.Imports)
			}
			if !strings.Contains(string(output), want) {
				t.Fatalf("missing %s:\n%s", want, output)
			}
		})
	}
}

func TestResolveExternalModulePatterns(t *testing.T) {
	wd := t.TempDir()
	deps := map[string]string{"css-in-js-utils": "2.0.1", "css-in-js-utils-extra": "1.0.0", "@scope/pkg": "1.0.0", "@scope/pkg-extra": "1.0.0", "@scope-extra/pkg": "1.0.0"}
	for name := range deps {
		pkgDir := filepath.Join(wd, "node_modules", name)
		if err := os.MkdirAll(pkgDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(fmt.Sprintf(`{"name":%q,"version":%q}`, name, deps[name])), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		external, specifier string
		match               bool
	}{
		{"css-in-js-utils/*", "css-in-js-utils/lib/isPrefixedValue", true},
		{"css-in-js-utils/*", "css-in-js-utils", false},
		{"css-in-js-utils/*", "css-in-js-utils-extra/lib/isPrefixedValue", false},
		{"css-in-js-utils/lib/*", "css-in-js-utils/lib/nested/value", true},
		{"css-in-js-utils/lib/*", "css-in-js-utils/library/value", false},
		{"css-in-js-utils", "css-in-js-utils", true},
		{"css-in-js-utils", "css-in-js-utils/lib/isPrefixedValue", true},
		{"css-in-js-utils", "css-in-js-utils-extra", false},
		{"css-in-js-utils/lib/isPrefixedValue", "css-in-js-utils/lib/isPrefixedValue", true},
		{"css-in-js-utils/lib/isPrefixedValue", "css-in-js-utils/lib/other", false},
		{"@scope/pkg/*", "@scope/pkg/sub", true},
		{"@scope/pkg/*", "@scope/pkg", false},
		{"@scope/pkg/*", "@scope/pkg-extra/sub", false},
		{"@scope/pkg", "@scope/pkg/sub", true},
		{"@scope", "@scope/pkg", true},
		{"@scope", "@scope/pkg/sub", true},
		{"@scope", "@scope-extra/pkg/sub", false},
		{"@scope/*", "@scope/pkg", true},
		{"@scope/*", "@scope/pkg/sub", true},
		{"@scope/*", "@scope-extra/pkg/sub", false},
	} {
		t.Run(tt.external+":"+tt.specifier, func(t *testing.T) {
			ctx := &BuildContext{
				wd: wd, target: "es2022",
				esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
				pkgJson: &npm.PackageJSON{Name: "example", Version: "1.0.0", Dependencies: deps},
				args:    BuildArgs{External: *set.NewReadOnly(tt.external)},
			}
			got, _, err := ctx.resolveExternalModule(tt.specifier, esbuild.ResolveJSImportStatement, false, false)
			if err != nil || (got == tt.specifier) != tt.match {
				t.Fatalf("resolved = %q, %v; want external = %v", got, err, tt.match)
			}
		})
	}
}

func TestBuildExternalWildcard(t *testing.T) {
	for _, tt := range []struct {
		name string
		mode BundleMode
	}{
		{"default", BundleDefault},
		{"bundle", BundleDeps},
		{"nobundle", BundleFalse},
		{"types", BundleDefault},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wd := t.TempDir()
			const code = `export { default } from "css-in-js-utils/lib/isPrefixedValue";`
			for name, contents := range map[string]string{
				"example/package.json":                   `{"name":"example","version":"1.0.0","dependencies":{"css-in-js-utils":"2.0.1"}}`,
				"example/index.js":                       code,
				"example/index.d.ts":                     code,
				"css-in-js-utils/package.json":           `{"name":"css-in-js-utils","version":"2.0.1","type":"module"}`,
				"css-in-js-utils/lib/isPrefixedValue.js": `export default function isPrefixedValue() { return true; }`,
			} {
				filename := filepath.Join(wd, "node_modules", name)
				if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filename, []byte(contents), 0644); err != nil {
					t.Fatal(err)
				}
			}
			fs, err := storage.NewFSStorage(filepath.Join(wd, "storage"))
			if err != nil {
				t.Fatal(err)
			}
			logger, err := log.New("")
			if err != nil {
				t.Fatal(err)
			}
			logger.SetOutput(io.Discard)
			ctx := &BuildContext{
				wd: wd, target: "es2022", bundleMode: tt.mode, storage: fs, logger: logger, npmrc: &NpmRC{},
				esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
				pkgJson: &npm.PackageJSON{Name: "example", Version: "1.0.0", Type: "module", Main: "./index.js", Types: "./index.d.ts", Dependencies: map[string]string{"css-in-js-utils": "2.0.1"}},
				args:    BuildArgs{External: *set.NewReadOnly("css-in-js-utils/*")},
			}
			if err := resolveBuildArgs(context.Background(), nil, wd, &ctx.args, ctx.esmPath); err != nil {
				t.Fatal(err)
			}
			var savePath string
			if tt.name == "types" {
				ctx.target = "types"
				meta, err := ctx.buildTypes()
				if err != nil {
					t.Fatal(err)
				}
				savePath = normalizeSavePath("types" + meta.Dts)
			} else {
				meta, _, err := ctx.buildModule(false)
				if err != nil {
					t.Fatal(err)
				}
				if len(meta.Imports) != 0 {
					t.Errorf("unexpected CDN imports: %v", meta.Imports)
				}
				savePath = ctx.getSavePath()
			}
			f, _, err := fs.Get(savePath)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			output, err := io.ReadAll(f)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(output), `"css-in-js-utils/lib/isPrefixedValue"`) {
				t.Fatalf("missing bare import in output:\n%s", output)
			}
		})
	}
}

func TestResolveEntryModulePath(t *testing.T) {
	for _, subPath := range []string{"", "sub"} {
		for _, tt := range []struct {
			name   string
			module string
			file   string
		}{
			{"explicit", "./es/index.js", "es/index.js"},
			{"extensionless js", "./es/index", "es/index.js"},
			{"extensionless mjs", "./es/index", "es/index.mjs"},
			{"directory js", "./es", "es/index.js"},
			{"directory mjs", "./es", "es/index.mjs"},
			{"missing", "./missing", ""},
		} {
			t.Run(subPath+"/"+tt.name, func(t *testing.T) {
				wd := t.TempDir()
				pkgDir := filepath.Join(wd, "node_modules", "example", subPath)
				files := map[string]string{"main.cjs": "module.exports = {};"}
				if tt.file != "" {
					files[tt.file] = "export const blue = [];"
				}
				pkg := &npm.PackageJSON{Name: "example", Version: "1.0.0", Main: "./main.cjs", Module: tt.module}
				if subPath != "" {
					files["package.json"] = fmt.Sprintf(`{"main":"./main.cjs","module":%q}`, tt.module)
					pkg.Main, pkg.Module = "", ""
				}
				for name, content := range files {
					filename := filepath.Join(pkgDir, name)
					if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
						t.Fatal(err)
					}
				}
				ctx := &BuildContext{
					wd: wd, target: "es2022", pkgJson: pkg,
					esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0", SubPath: subPath},
				}
				entry := ctx.resolveEntry(ctx.esmPath)
				want := tt.file
				if want == "" {
					want = "main.cjs"
				}
				want = "./" + filepath.ToSlash(filepath.Join(subPath, want))
				if entry.main != want || entry.module != (tt.file != "") {
					t.Fatalf("entry = %+v, want main %q, module %v", entry, want, tt.file != "")
				}
			})
		}
	}
}

func TestResolveEntryBrowserPath(t *testing.T) {
	wd := t.TempDir()
	pkgDir := filepath.Join(wd, "node_modules", "example")
	if err := os.MkdirAll(filepath.Join(pkgDir, "browser"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]string{
		"main.cjs":         "module.exports = {};",
		"browser/index.js": "export const value = 1;",
	} {
		if err := os.WriteFile(filepath.Join(pkgDir, name), []byte(code), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{".", "./main.cjs"} {
		for _, browser := range []string{"./browser/index.js", "./browser/index", "./browser", "./missing", ""} {
			for _, target := range []string{"es2022", "node"} {
				t.Run(key+"/"+browser+"/"+target, func(t *testing.T) {
					ctx := &BuildContext{
						wd: wd, target: target, esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
						pkgJson: &npm.PackageJSON{Name: "example", Main: "./main.cjs", Browser: map[string]string{key: browser}},
					}
					entry := ctx.resolveEntry(ctx.esmPath)
					want, module := "./main.cjs", false
					if target == "es2022" && browser != "./missing" && browser != "" {
						want, module = "./browser/index.js", true
					}
					if entry.main != want || entry.module != module {
						t.Fatalf("entry = %+v, want main %q, module %v", entry, want, module)
					}
				})
			}
		}
	}
}

func TestResolveDTSRegistryError(t *testing.T) {
	for _, tt := range []struct {
		status  int
		wantErr bool
	}{
		{404, false},
		{503, true},
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()
			ctx := &BuildContext{
				npmrc:   &NpmRC{globalRegistry: &NpmRegistry{NpmRegistryConfig: NpmRegistryConfig{Registry: srv.URL + "/"}}},
				esmPath: EsmPath{PkgName: "dts-registry-error", PkgVersion: "1.2.3"},
				pkgJson: &npm.PackageJSON{Name: "dts-registry-error", Version: "1.2.3"},
			}
			dts, err := ctx.resolveDTS(BuildEntry{})
			if (err != nil) != tt.wantErr || dts != "" {
				t.Fatalf("resolveDTS = %q, %v; want error = %v", dts, err, tt.wantErr)
			}
		})
	}
}

func TestResolveExternalModuleUnsupportedDependency(t *testing.T) {
	ctx := &BuildContext{
		wd: t.TempDir(), target: "es2022",
		esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
		pkgJson: &npm.PackageJSON{Name: "example", Version: "1.0.0", Dependencies: map[string]string{"local": "file:../local"}},
	}
	got, _, err := ctx.resolveExternalModule("local", esbuild.ResolveJSImportStatement, false, false)
	if err != nil || !strings.HasPrefix(got, "/error.js?type=unsupported-file-dependency&name=local&") {
		t.Fatalf("resolved = %q, %v; want the error module", got, err)
	}
}

func TestResolveDependencySpecs(t *testing.T) {
	workDir := config.WorkDir
	config.WorkDir = t.TempDir()
	t.Cleanup(func() { config.WorkDir = workDir })
	npmrc := &NpmRC{globalRegistry: &NpmRegistry{NpmRegistryConfig: NpmRegistryConfig{Registry: npmRegistry}}}
	writeStorePackage(t, npmrc, npm.Package{Name: "real-pkg", Version: "1.0.0"}, `{"name":"real-pkg","version":"1.0.0"}`)
	writeStorePackage(t, npmrc, npm.Package{Name: "owner/gh-pkg", Version: "abcdef1", Github: true}, `{"name":"gh-pkg","version":"0.1.0","type":"module"}`)
	ctx := &BuildContext{
		npmrc: npmrc, wd: t.TempDir(), target: "es2022",
		esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
		pkgJson: &npm.PackageJSON{Name: "example", Version: "1.0.0", Dependencies: map[string]string{
			"alias": "npm:real-pkg@1.0.0",
			"gh":    "github:owner/gh-pkg#abcdef1",
			"url":   "https://example.com/pkg.tgz",
		}},
	}
	for _, tt := range []struct {
		specifier string
		want      string
		module    bool
	}{
		{"alias/sub", "real-pkg@1.0.0/sub", false},
		{"gh", "gh/owner/gh-pkg@abcdef1", true},
		{"url", "", false},
	} {
		t.Run(tt.specifier, func(t *testing.T) {
			esm, p, err := ctx.resolveDependency(tt.specifier, false)
			if tt.want == "" {
				if err == nil {
					t.Fatalf("resolved to %s, want an error", esm.String())
				}
				return
			}
			if err != nil || esm.String() != tt.want || (p.Type == "module") != tt.module {
				t.Fatalf("resolved to %s, %v; want %s", esm.String(), err, tt.want)
			}
		})
	}
}

func TestResolveEntryEmptyExportsArray(t *testing.T) {
	var raw npm.PackageJSONRaw
	if err := json.Unmarshal([]byte(`{"name":"empty-exports","version":"1.0.0","exports":{".":[]}}`), &raw); err != nil {
		t.Fatal(err)
	}
	ctx := &BuildContext{wd: t.TempDir(), target: "es2022", pkgJson: raw.ToNpmPackage()}
	ctx.resolveEntry(EsmPath{PkgName: "empty-exports", PkgVersion: "1.0.0"})
}

func TestResolveJSONModuleInstallsExactVersion(t *testing.T) {
	workDir := config.WorkDir
	config.WorkDir = t.TempDir()
	t.Cleanup(func() { config.WorkDir = workDir })
	npmrc := &NpmRC{globalRegistry: &NpmRegistry{NpmRegistryConfig: NpmRegistryConfig{Registry: npmRegistry}}}
	writeStorePackage(t, npmrc, npm.Package{Name: "json-dep", Version: "1.2.0"}, `{"name":"json-dep","version":"1.2.0","main":"./data.json"}`)
	if err := os.WriteFile(filepath.Join(npmrc.StoreDir(), "json-dep@1.2.0", "node_modules", "json-dep", "data.json"), []byte(`{}`), 0644); err != nil {
		t.Fatal(err)
	}
	key := "npm:json-dep@^1.0.0"
	setCacheItem(key, &npm.PackageJSON{Name: "json-dep", Version: "1.2.0"}, time.Minute)
	t.Cleanup(func() { deleteCacheItem(key) })
	ctx := &BuildContext{
		npmrc: npmrc, wd: t.TempDir(), target: "es2022",
		esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0"},
		pkgJson: &npm.PackageJSON{Name: "example", Version: "1.0.0", Dependencies: map[string]string{"json-dep": "^1.0.0"}},
	}
	got, _, err := ctx.resolveExternalModule("json-dep", esbuild.ResolveJSImportStatement, true, false)
	if err != nil || got != "/json-dep@^1.0.0/data.json" {
		t.Fatalf("resolved = %q, %v", got, err)
	}
	if existsDir(filepath.Join(npmrc.StoreDir(), "json-dep@^1.0.0")) {
		t.Fatal("installed with the version range")
	}
}

func TestResolveEntryRegressions(t *testing.T) {
	for _, tt := range []struct {
		name    string
		pkgJson string
		files   []string
		subPath string
		dev     bool
		want    string
	}{
		{"browser key with ext", `{"main":"lib/index.js","browser":{"./lib/index.js":"./lib/browser.js"}}`, []string{"lib/index.js", "lib/browser.js"}, "", false, "./lib/browser.js"},
		{"browser key for extensionless main", `{"main":"./lib/index","browser":{"./lib/index.js":"./lib/browser.js"}}`, []string{"lib/index.js", "lib/browser.js"}, "", false, "./lib/browser.js"},
		{"extensionless browser key", `{"main":"./lib/index.js","browser":{"./lib/index":"./lib/browser.js"}}`, []string{"lib/index.js", "lib/browser.js"}, "", false, "./lib/browser.js"},
		{"browser condition in dev", `{"exports":{".":{"browser":"./browser.js","import":"./index.mjs","require":"./index.cjs"}}}`, []string{"browser.js", "index.mjs", "index.cjs"}, "", true, "./browser.js"},
		{"extensionless mjs export", `{"exports":{"./foo":"./lib/foo"}}`, []string{"lib/foo.mjs"}, "foo", false, "./lib/foo.mjs"},
		{"longest pattern prefix", `{"exports":{"./*":"./dist/*.js","./internal/*":"./internal/*.js"}}`, []string{"dist/internal/a.js", "internal/a.js"}, "internal/a", false, "./internal/a.js"},
		{"css export", `{"exports":{"./a.css":"dist/a.css"}}`, []string{"a.css", "dist/a.css"}, "a.css", false, "./dist/a.css"},
		{"css export outside the package", `{"exports":{"./a.css":"../../outside"}}`, []string{"a.css", "../../outside"}, "a.css", false, "a.css"},
		{"export outside the package", `{"exports":{"./foo":"../../outside"}}`, []string{"foo.js", "../../outside"}, "foo", false, "./foo.js"},
		{"css default export outside the package", `{"exports":{"./a.css":{"default":"../../outside"}}}`, []string{"a.css", "../../outside"}, "a.css", false, "a.css"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wd := t.TempDir()
			for _, name := range tt.files {
				filename := filepath.Join(wd, "node_modules", "example", name)
				if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filename, []byte("module.exports = {};"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			var raw npm.PackageJSONRaw
			if err := json.Unmarshal([]byte(tt.pkgJson), &raw); err != nil {
				t.Fatal(err)
			}
			raw.Name, raw.Version = "example", "1.0.0"
			ctx := &BuildContext{
				wd: wd, target: "es2022", dev: tt.dev, pkgJson: raw.ToNpmPackage(),
				esmPath: EsmPath{PkgName: "example", PkgVersion: "1.0.0", SubPath: tt.subPath},
			}
			if entry := ctx.resolveEntry(ctx.esmPath); entry.main != tt.want {
				t.Fatalf("entry = %+v, want main %q", entry, tt.want)
			}
		})
	}
}

func TestHasSideEffects(t *testing.T) {
	ctx := &BuildContext{pkgJson: &npm.PackageJSON{SideEffects: *set.NewReadOnly("*.css", "./src/polyfills/**/*.js", "register.js")}}
	for path, want := range map[string]bool{
		"./style.css":                  true,
		"./a/b/style.css":              true,
		"./src/polyfills/a.js":         true,
		"./src/polyfills/x/y/a.js":     true,
		"./lib/register.js":            true,
		"./index.js":                   false,
		"./src/a.js":                   false,
		"./src/polyfills/a.mjs":        false,
		"./lib/register.js.map":        false,
		"./style.css/index.js":         false,
		"./src/polyfills.js":           false,
		"./src/polyfills/a.js/foo.cjs": false,
	} {
		if got := ctx.hasSideEffects(path); got != want {
			t.Errorf("hasSideEffects(%q) = %v, want %v", path, got, want)
		}
	}
	// many "**" groups must not backtrack exponentially
	ctx.pkgJson.SideEffects = *set.NewReadOnly(strings.Repeat("**/a/", 16) + "b")
	if ctx.hasSideEffects(strings.Repeat("a/", 60) + "c") {
		t.Error("unexpected match")
	}
	if !ctx.hasSideEffects(strings.Repeat("x/a/", 16) + "b") {
		t.Error("expected match")
	}
	// a canceled build stops matching
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	ctx.ctx = canceled
	if !ctx.hasSideEffects("./index.js") {
		t.Error("expected a canceled build to stop matching")
	}
}

func TestReplaceAsterisk(t *testing.T) {
	budget := 8
	if got := replaceAsterisk("./dist/*/*.js", "foo", &budget); got != "./dist/foo/foo.js" || budget != 2 {
		t.Errorf("got %q, budget %d", got, budget)
	}
	// the budget is shared by all targets of a pattern
	obj := resloveAsteriskPathMapping(npm.NewJSONObject([]string{"import", "require"}, map[string]any{"import": "./esm/*.js", "require": "./cjs/*.js"}), "foo", new(4))
	if v, _ := obj.Get("import"); v != "./esm/foo.js" {
		t.Errorf("import = %q", v)
	}
	if v, _ := obj.Get("require"); v != "./cjs/*.js" {
		t.Errorf("require = %q", v)
	}
	// many "*" with a long match must not allocate
	target, diff := strings.Repeat("*", 1<<16), strings.Repeat("a", 1<<16)
	if got := replaceAsterisk(target, diff, new(maxAsteriskGrowth)); got != target {
		t.Error("expected the target as-is")
	}
}

func TestResolveTypesVersions(t *testing.T) {
	wd := t.TempDir()
	pkgDir := filepath.Join(wd, "node_modules", "example")
	for _, filename := range []string{"index.js", "index.d.ts", "ts4.9/index.d.ts", "ts4.10/index.d.ts", "any/index.d.ts"} {
		os.MkdirAll(filepath.Dir(filepath.Join(pkgDir, filename)), 0755)
		if err := os.WriteFile(filepath.Join(pkgDir, filename), []byte("export {};"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for want, typesVersions := range map[string]map[string]any{
		"./ts4.10/index.d.ts": {
			">=4.9":  map[string]any{"index.d.ts": []any{"ts4.9/index.d.ts"}},
			">=4.10": map[string]any{"index.d.ts": []any{"ts4.10/index.d.ts"}},
		},
		"./any/index.d.ts": {"*": map[string]any{"index.d.ts": []any{"any/index.d.ts"}}},
	} {
		esm := EsmPath{PkgName: "example", PkgVersion: "1.0.0"}
		ctx := &BuildContext{
			wd: wd, target: "es2022", esmPath: esm,
			pkgJson: &npm.PackageJSON{Name: "example", Version: "1.0.0", Main: "./index.js", Types: "./index.d.ts", TypesVersions: typesVersions},
		}
		if entry := ctx.resolveEntry(esm); entry.types != want {
			t.Errorf("types = %q, want %q", entry.types, want)
		}
	}
}
