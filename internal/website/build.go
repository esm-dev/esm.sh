package website

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/website/oxide"
	esbuild "github.com/ije/esbuild-internal/api"
	esbuild_config "github.com/ije/esbuild-internal/config"
	"github.com/ije/esbuild-internal/js_ast"
	"github.com/ije/esbuild-internal/js_parser"
	"github.com/ije/esbuild-internal/logger"
	"golang.org/x/net/html"
)

const TailwindVersion = "4.3.5"

//go:embed loaders/tailwind.js
var TailwindLoader string

//go:embed loaders/svelte.js
var SvelteLoader string

//go:embed loaders/vue.js
var VueLoader string

var tailwindImport = regexp.MustCompile(`(?i)@import\s+(?:url\(\s*)?["']tailwindcss(?:/[^"']+)?["']`)

type Loader func(ctx context.Context, compiler, version, filename, code string) (string, string, error)

// CompileError is a deterministic source error. Other build errors may be transient.
type CompileError struct{ Err error }

func (e CompileError) Error() string { return e.Err.Error() }

// esbuild runs on the request goroutine, limit the concurrent runs
var transformSema = make(chan struct{}, runtime.NumCPU())

// [warning] a pinned release must also pin the relative imports of plain JS and CSS, or it loads files from the latest release.
func NeedsBuild(name string, source []byte, version int) bool {
	switch ext := path.Ext(name); ext {
	case ".js", ".mjs":
		if version == 0 || !bytes.Contains(source, []byte("import")) && !bytes.Contains(source, []byte("export")) {
			return false
		}
		ast, ok := js_parser.Parse(logger.NewDeferLog(logger.DeferLogNoVerboseOrDebug, nil), logger.Source{Contents: string(source)}, js_parser.OptionsFromConfig(&esbuild_config.Options{}))
		// [warning] never convert a classic script, esbuild may add `export default` and break its globals.
		// A script with only dynamic imports can be either kind, so it stays unchanged.
		return ok && len(ast.ImportRecords) > 0 && (ext == ".mjs" || ast.ExportsKind == js_ast.ExportsESM)
	case ".css":
		return tailwindImport.Match(source) || version > 0 && (bytes.Contains(source, []byte("@import")) || bytes.Contains(source, []byte("url(")))
	default:
		return IsModule(ext)
	}
}

func Build(ctx context.Context, name string, files map[string][]byte, version int, options TransformOptions, load Loader) ([]byte, error) {
	ext := path.Ext(name)
	code := string(files[name])
	if ext == ".css" {
		if tailwindImport.MatchString(code) {
			css, err := buildCSS(ctx, name, files, load)
			if err != nil || version == 0 {
				return []byte(css), err
			}
			code = css
		}
		options.Filename, options.Lang, options.Code = name, "css", code
		return transform(ctx, options, nil, version)
	}
	var im, local *importmap.ImportMap
	if version > 0 || ext == ".jsx" || ext == ".tsx" || ext == ".svelte" || ext == ".vue" {
		if page, raw := pageImportMap(name, files); raw != nil {
			var m importmap.ImportMapJson
			err := json.Unmarshal(raw, &m)
			if err == nil {
				im, err = importmap.Parse(nil, raw)
			}
			if err != nil {
				return nil, CompileError{fmt.Errorf("invalid import map in %s: %w", page, err)}
			}
			if version > 0 {
				local = localImportMap("/"+page, m.Imports)
			}
		}
	}
	lang := ext[1:]
	if lang == "js" || lang == "mjs" {
		// [warning] plain JS may be a classic script: minifying or tree shaking may remove or rename its globals.
		lang, options.Minify, options.KeepUnused = "js", false, true
	}
	if lang == "svelte" || lang == "vue" {
		compilerVersion := "3.5.13"
		if lang == "svelte" {
			compilerVersion = "5.25.0"
		}
		if im != nil {
			if spec, ok := im.Imports.Get(lang); ok {
				if dep, err := importmap.ParseEsmPath(spec); err == nil && dep.Name == lang && npm.IsExactVersion(dep.Version) {
					compilerVersion = dep.Version
				}
			}
		}
		var err error
		lang, code, err = load(ctx, lang, compilerVersion, name, code)
		if err != nil {
			return nil, err
		}
	}
	options.Filename, options.Lang, options.Code = name, lang, code
	if options.SourceMap == "inline" {
		options.Filename = path.Base(name)
	}
	if im != nil && options.JSXImportSource == "" && (lang == "jsx" || lang == "tsx") {
		options.JSXImportSource = jsxImportSource(im.Imports)
	}
	return transform(ctx, options, local, version)
}

func transform(ctx context.Context, options TransformOptions, im *importmap.ImportMap, version int) ([]byte, error) {
	select {
	case transformSema <- struct{}{}:
		defer func() { <-transformSema }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	result, err := Transform(options, im, version, esbuild.ESNext)
	if err != nil {
		return nil, CompileError{err}
	}
	return []byte(result.Code), nil
}

// pageImportMap returns the import map of the page that loads the module, else of index.html, else of any page.
func pageImportMap(name string, files map[string][]byte) (page string, raw []byte) {
	pages := []string{}
	for n := range files {
		if ext := path.Ext(n); (ext == ".html" || ext == ".htm") && n != "index.html" {
			pages = append(pages, n)
		}
	}
	slices.Sort(pages)
	for _, p := range append([]string{"index.html"}, pages...) {
		var m []byte
		loads := false
		z := html.NewTokenizer(bytes.NewReader(files[p]))
		for kind := z.Next(); kind != html.ErrorToken; kind = z.Next() {
			if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
				continue
			}
			tag := z.Token()
			if tag.Data != "script" && tag.Data != "link" {
				continue
			}
			for _, a := range tag.Attr {
				if tag.Data == "script" && a.Key == "type" && strings.EqualFold(a.Val, "importmap") && m == nil && z.Next() == html.TextToken {
					m = bytes.Clone(z.Raw())
				} else if a.Key == "src" || a.Key == "href" {
					if u, err := url.Parse(a.Val); err == nil && !u.IsAbs() && u.Host == "" && u.Path != "" {
						if !strings.HasPrefix(u.Path, "/") {
							u.Path = path.Join("/", path.Dir(p), u.Path)
						}
						loads = loads || u.Path[1:] == name
					}
				}
			}
		}
		if m != nil && raw == nil {
			page, raw = p, m
		}
		if m != nil && loads {
			return p, m
		}
	}
	return
}

// localImportMap keeps the local targets of a page import map. Transform resolves them so a pinned release can pin them.
func localImportMap(page string, imports map[string]string) *importmap.ImportMap {
	local := map[string]string{}
	for key, value := range imports {
		if strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") || strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") {
			local[key] = value
		}
	}
	if len(local) == 0 {
		return nil
	}
	data, _ := json.Marshal(importmap.ImportMapJson{Imports: local})
	im, _ := importmap.Parse(&url.URL{Path: page}, data)
	return im
}

func buildCSS(ctx context.Context, filename string, files map[string][]byte, load Loader) (string, error) {
	candidates := map[string]struct{}{}
	styles := map[string]string{}
	for name, data := range files {
		ext := path.Ext(name)
		switch {
		case ext == ".css":
			styles["/"+name] = string(data)
		case ext == ".html" || ext == ".htm" || IsModule(ext) || ext == ".json" || ext == ".md" || ext == ".mdx" || ext == ".markdown" || ext == ".txt":
			oxide.ScanCandidates(data, ext, candidates)
		}
	}
	classes := make([]string, 0, len(candidates))
	for class := range candidates {
		classes = append(classes, class)
	}
	slices.Sort(classes)
	payload, err := json.Marshal(map[string]any{"styles": styles, "candidates": classes})
	if err != nil {
		return "", err
	}
	_, css, err := load(ctx, "tailwindcss", TailwindVersion, "/"+filename, string(payload))
	return css, err
}
