package website

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	esbuild "github.com/ije/esbuild-internal/api"
	esbuild_config "github.com/ije/esbuild-internal/config"
	"github.com/ije/esbuild-internal/js_ast"
	"github.com/ije/esbuild-internal/js_parser"
	"github.com/ije/esbuild-internal/logger"
	"github.com/ije/gox/set"
	"github.com/ije/gox/utils"
)

type TransformOptions struct {
	Filename        string          `json:"filename"`
	Lang            string          `json:"lang"`
	Code            string          `json:"code"`
	ImportMapRaw    json.RawMessage `json:"importMap"`
	JSXImportSource string          `json:"jsxImportSource"`
	Target          string          `json:"target"`
	SourceMap       string          `json:"sourceMap"`
	Minify          bool            `json:"minify"`
	HotContext      bool            `json:"-"`
	KeepUnused      bool            `json:"-"`
}

type TransformOutput struct {
	Code string `json:"code"`
	Map  string `json:"map"`
}

func jsxImportSource(imports *importmap.Imports) string {
	for _, key := range imports.Keys() {
		if pkg, ok := strings.CutSuffix(key, "/jsx-runtime"); ok {
			return pkg
		}
	}
	for _, pkg := range []string{"react", "preact", "solid-js", "mono-jsx/dom", "mono-jsx", "vue"} {
		if imports.Has(pkg + "/") {
			return pkg
		}
	}
	return "react"
}

// IgnoreSourceMapComment stops esbuild from loading the input source map of the code.
// esbuild follows a `sourceMappingURL` comment, and the sources listed in that
// source map, to any file on the disk and copies them into the output.
func IgnoreSourceMapComment(code string, loader esbuild.Loader) string {
	if !strings.Contains(code, " sourceMappingURL=") {
		return code
	}
	if loader == esbuild.LoaderCSS {
		// CSS can hide an appended comment in an open string or url token
		return strings.ReplaceAll(code, " sourceMappingURL=", " sourceMappingURL:")
	}
	// the last comment wins and esbuild skips a URL with this scheme
	return code + "\n//# sourceMappingURL=about:blank"
}

func Transform(options TransformOptions, importMap *importmap.ImportMap, version int, target esbuild.Target) (out *TransformOutput, err error) {
	loader := esbuild.LoaderJS
	sourceCode := options.Code

	if options.Lang == "" && options.Filename != "" {
		filename, _ := utils.SplitByFirstByte(options.Filename, '?')
		_, basename := utils.SplitByLastByte(filename, '/')
		_, options.Lang = utils.SplitByLastByte(basename, '.')
	}
	switch options.Lang {
	case "js":
		loader = esbuild.LoaderJS
	case "jsx":
		loader = esbuild.LoaderJSX
	case "ts":
		loader = esbuild.LoaderTS
	case "tsx":
		loader = esbuild.LoaderTSX
	case "css":
		loader = esbuild.LoaderCSS
	default:
		err = errors.New("unsupported language:" + options.Lang)
		return
	}

	if options.JSXImportSource == "" && (loader == esbuild.LoaderJSX || loader == esbuild.LoaderTSX) && importMap != nil {
		options.JSXImportSource = jsxImportSource(importMap.Imports)
	}

	sourceMap := esbuild.SourceMapNone
	switch options.SourceMap {
	case "external":
		sourceMap = esbuild.SourceMapExternal
	case "inline":
		sourceMap = esbuild.SourceMapInline
	}

	filename := options.Filename
	if filename == "" {
		filename = "source." + options.Lang
	}
	stdin := &esbuild.StdinOptions{
		Sourcefile: filename,
		Contents:   IgnoreSourceMapComment(sourceCode, loader),
		Loader:     loader,
	}
	solidJSXRuntimes := set.New[string]()
	treeShaking := esbuild.TreeShakingTrue
	if options.KeepUnused {
		treeShaking = esbuild.TreeShakingFalse
	}
	opts := esbuild.BuildOptions{
		Stdin:             stdin,
		Platform:          esbuild.PlatformBrowser,
		Format:            esbuild.FormatESModule,
		Target:            target,
		JSX:               esbuild.JSXAutomatic,
		JSXImportSource:   strings.TrimSuffix(options.JSXImportSource, "/"),
		MinifyWhitespace:  options.Minify,
		MinifySyntax:      options.Minify,
		MinifyIdentifiers: options.Minify,
		Sourcemap:         sourceMap,
		Bundle:            true,
		TreeShaking:       treeShaking,
		Outdir:            "/esbuild",
		Write:             false,
		Plugins: []esbuild.Plugin{
			{
				Name: "resolver",
				Setup: func(build esbuild.PluginBuild) {
					build.OnResolve(esbuild.OnResolveOptions{Filter: ".*"}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
						path := args.Path
						if importMap != nil {
							if resolved, ok := importMap.Resolve(path, nil); ok && (strings.HasPrefix(resolved, "https://") || strings.HasPrefix(resolved, "http://") || strings.HasPrefix(resolved, "/") && !strings.HasPrefix(resolved, "//")) {
								path = resolved
							}
						}
						if args.Kind == esbuild.ResolveCSSImportRule || args.Kind == esbuild.ResolveCSSURLToken {
							// CSS resolves bare paths like `url(logo.png)` relatively
							path = VersionURL(path, version)
						} else {
							path = versionedImport(path, version)
						}
						runtimePath := path
						if strings.HasPrefix(path, "https://") || strings.HasPrefix(path, "http://") {
							if u, err := url.Parse(path); err == nil {
								runtimePath = u.Path
							}
						}
						pkgName, subPath, _ := strings.Cut(strings.TrimPrefix(runtimePath, "/"), "/")
						pkgName, _, _ = strings.Cut(pkgName, "@")
						if pkgName == "solid-js" && (subPath == "jsx-runtime" || subPath == "jsx-dev-runtime") {
							solidJSXRuntimes.Add(path)
						}
						return esbuild.OnResolveResult{Path: path, External: true}, nil
					})
				},
			},
		},
	}
	if options.HotContext {
		opts.Banner = map[string]string{"js": `import.meta.hot = (await import("/@hmr")).default(import.meta.url);`}
	}
	ret := esbuild.Build(opts)
	if len(ret.Errors) > 0 {
		err = errors.New("failed to validate code: " + ret.Errors[0].Text)
		return
	}
	if len(ret.OutputFiles) == 0 {
		err = errors.New("failed to validate code: no output files")
		return
	}
	out = &TransformOutput{}
	for _, file := range ret.OutputFiles {
		if strings.HasSuffix(file.Path, ".js") || strings.HasSuffix(file.Path, ".css") {
			if err = ValidateSolidJSX(file.Contents, solidJSXRuntimes); err != nil {
				return nil, err
			}
			out.Code = string(file.Contents)
		} else if strings.HasSuffix(file.Path, ".map") {
			out.Map = string(file.Contents)
		}
	}
	return
}

func ValidateSolidJSX(code []byte, runtimes *set.Set[string]) error {
	if runtimes.Len() == 0 {
		return nil
	}
	log := logger.NewDeferLog(logger.DeferLogNoVerboseOrDebug, nil)
	ast, ok := js_parser.Parse(log, logger.Source{Contents: string(code)}, js_parser.OptionsFromConfig(&esbuild_config.Options{}))
	if ok {
		for _, part := range ast.Parts {
			for _, stmt := range part.Stmts {
				imported, ok := stmt.Data.(*js_ast.SImport)
				if !ok || imported.Items == nil || !runtimes.Has(ast.ImportRecords[imported.ImportRecordIndex].Path.Text) {
					continue
				}
				for _, item := range *imported.Items {
					if item.Alias == "jsx" || item.Alias == "jsxs" || item.Alias == "jsxDEV" {
						return errors.New("Solid JSX is not supported. Compile it with babel-preset-solid first.")
					}
				}
			}
		}
	}
	return nil
}
