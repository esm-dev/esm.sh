package website

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/website/oxide"
	esbuild "github.com/ije/esbuild-internal/api"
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

// [warning] a pinned release must also pin the relative imports of plain JS, or it loads files from the latest release.
func NeedsBuild(name string, source []byte, version int) bool {
	switch ext := path.Ext(name); ext {
	case ".js", ".mjs":
		return version > 0 && bytes.Contains(source, []byte("import"))
	case ".css":
		return tailwindImport.Match(source)
	default:
		return IsModule(ext)
	}
}

func Build(ctx context.Context, name string, files map[string][]byte, version int, options TransformOptions, load Loader) ([]byte, error) {
	ext := path.Ext(name)
	if ext == ".css" {
		css, err := buildCSS(ctx, name, files, load)
		if err != nil {
			return nil, err
		}
		return []byte(css), nil
	}
	var im *importmap.ImportMap
	var err error
	if ext == ".jsx" || ext == ".tsx" || ext == ".svelte" || ext == ".vue" {
		z := html.NewTokenizer(bytes.NewReader(files["index.html"]))
		for kind := z.Next(); kind != html.ErrorToken; kind = z.Next() {
			if kind != html.StartTagToken {
				continue
			}
			tag := z.Token()
			if tag.Data != "script" {
				continue
			}
			for _, attr := range tag.Attr {
				if attr.Key == "type" && strings.EqualFold(attr.Val, "importmap") && z.Next() == html.TextToken {
					im, err = importmap.Parse(nil, z.Text())
					if err != nil {
						return nil, fmt.Errorf("invalid import map: %w", err)
					}
					break
				}
			}
			if im != nil {
				break
			}
		}
	}
	lang := ext[1:]
	if lang == "js" || lang == "mjs" {
		// [warning] plain JS may be a classic script: minifying or tree shaking may remove or rename its globals.
		lang, options.Minify, options.KeepUnused = "js", false, true
	}
	code := string(files[name])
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
	result, err := Transform(options, nil, version, esbuild.ESNext)
	if err != nil {
		return nil, err
	}
	return []byte(result.Code), nil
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
