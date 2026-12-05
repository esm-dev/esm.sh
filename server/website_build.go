package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	"github.com/esm-dev/esm.sh/internal/website/oxide"
	"golang.org/x/net/html"
)

var tailwindImport = regexp.MustCompile(`(?i)@import\s+(?:url\(\s*)?["']tailwindcss(?:/[^"']+)?["']`)

func versionWebsiteURL(raw string, version int) string {
	if raw == "" || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" {
		return raw
	}
	ext := path.Ext(u.Path)
	if !website.IsModule(ext) && ext != ".css" {
		return raw
	}
	q := u.Query()
	q.Set("version", strconv.Itoa(version))
	u.RawQuery = q.Encode()
	return u.String()
}

func websiteHTML(source []byte, version int, fallback bool) []byte {
	var out bytes.Buffer
	baseOffset := 0
	importMapScript := false
	z := html.NewTokenizer(bytes.NewReader(source))
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			break
		}
		start := out.Len()
		out.Write(z.Raw())
		if importMapScript && kind == html.TextToken {
			var im importmap.ImportMapJson
			if json.Unmarshal(z.Raw(), &im) == nil {
				changed := false
				mapsToPin := []map[string]string{im.Imports}
				for _, imports := range im.Scopes {
					mapsToPin = append(mapsToPin, imports)
				}
				for _, imports := range mapsToPin {
					for key, value := range imports {
						if pinned := versionWebsiteURL(value, version); pinned != value {
							imports[key] = pinned
							changed = true
						}
					}
				}
				for key, hash := range im.Integrity {
					if pinned := versionWebsiteURL(key, version); pinned != key {
						im.Integrity[pinned] = hash
						changed = true
					}
				}
				if changed {
					encoded, _ := json.Marshal(im)
					out.Truncate(start)
					out.Write(encoded)
				}
			}
		}
		importMapScript = false
		if fallback && kind == html.DoctypeToken {
			baseOffset = out.Len()
		}
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		tag := z.Token()
		if fallback {
			switch tag.Data {
			case "html", "head":
				baseOffset = out.Len()
			case "base":
				for _, a := range tag.Attr {
					if a.Key == "href" {
						fallback = false
						break
					}
				}
			}
		}
		if tag.Data != "link" && tag.Data != "script" {
			continue
		}
		for i, attr := range tag.Attr {
			if tag.Data == "script" && attr.Key == "type" && strings.EqualFold(attr.Val, "importmap") {
				importMapScript = true
			}
			if tag.Data == "link" && attr.Key == "href" || tag.Data == "script" && attr.Key == "src" {
				if v := versionWebsiteURL(attr.Val, version); v != attr.Val {
					tag.Attr[i].Val = v
					out.Truncate(start)
					out.WriteString(tag.String())
					break
				}
			}
		}
	}
	if fallback {
		return slices.Insert(out.Bytes(), baseOffset, []byte(`<base href="/">`)...)
	}
	return out.Bytes()
}

func (s *websiteServer) builtFile(ctx context.Context, release, name string, files map[string][]byte, version int) ([]byte, error) {
	source := files[name]
	ext := path.Ext(name)
	if ext == ".js" || ext == ".mjs" || ext == ".css" && !tailwindImport.Match(source) {
		return source, nil
	}
	key := "website-builds/" + strings.TrimPrefix(release, "websites/") + "/" + name
	unlock, err := s.locks.LockContext(ctx, key)
	if err != nil {
		return nil, err
	}
	defer unlock()
	f, _, err := s.storage.Get(key)
	if err == nil {
		defer f.Close()
		return io.ReadAll(f)
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	select {
	case treeShakeSema <- struct{}{}:
		defer func() { <-treeShakeSema }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var code string
	if ext == ".css" {
		code, err = buildWebsiteCSS(ctx, name, files)
	} else {
		var im *importmap.ImportMap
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
		lang := ext[1:]
		code = string(source)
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
			var out *LoaderOutput
			if lang == "svelte" {
				out, err = transformSvelte(ctx, DefaultNpmRC(), compilerVersion, name, code)
			} else {
				out, err = transformVue(ctx, DefaultNpmRC(), compilerVersion, name, code)
			}
			if err != nil {
				return nil, err
			}
			lang, code = out.Lang, out.Code
		}
		result, e := transform(&ResolvedTransformOptions{TransformOptions: TransformOptions{Filename: name, Lang: lang, Code: code, Minify: config.Minify}, importMap: im, websiteVersion: version})
		err = e
		if err == nil {
			code = result.Code
		}
	}
	if err != nil {
		return nil, err
	}
	data := []byte(code)
	if err = s.storage.PutContext(ctx, key, bytes.NewReader(data)); err != nil {
		return nil, err
	}
	return data, nil
}

func buildWebsiteCSS(ctx context.Context, filename string, files map[string][]byte) (string, error) {
	const version = "4.1.17"
	npmrc := DefaultNpmRC()
	loader := generatedLoaderPath(npmrc, "tailwindcss@"+version+".js")
	err := doOnce(loader, func() error {
		if existsFile(loader) {
			return nil
		}
		ctx, release := withNpmPackageScope(ctx)
		defer release()
		if _, err := npmrc.installPackageContext(ctx, npm.Package{Name: "tailwindcss", Version: version}); err != nil {
			return err
		}
		wd := path.Join(npmrc.StoreDir(), "tailwindcss@"+version)
		return buildLoader(wd, tailwindLoader, loader)
	})
	if err != nil {
		return "", err
	}
	candidates := map[string]struct{}{}
	styles := map[string]string{}
	for name, data := range files {
		ext := path.Ext(name)
		switch {
		case ext == ".css":
			styles["/"+name] = string(data)
		case ext == ".html" || ext == ".htm" || website.IsModule(ext) || ext == ".json" || ext == ".md" || ext == ".mdx" || ext == ".markdown" || ext == ".txt":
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
	out, err := runLoaderContext(ctx, loader, "/"+filename, string(payload))
	if err != nil {
		return "", err
	}
	return out.Code, nil
}

const tailwindLoader = `
import { compile } from "tailwindcss";
import index from "tailwindcss/index.css" with { type: "text" };
import theme from "tailwindcss/theme.css" with { type: "text" };
import preflight from "tailwindcss/preflight.css" with { type: "text" };
import utilities from "tailwindcss/utilities.css" with { type: "text" };

try {
 const { styles, candidates } = await new Response(Deno.stdin.readable).json();
 const filename = Deno.args[0];
 const builtin = {index, theme, preflight, utilities};
 const base = (file) => file.slice(0, file.lastIndexOf("/") + 1);
 const compiler = await compile(styles[filename], {
   base: base(filename),
   loadStylesheet(id, from) {
     if (id === "tailwindcss" || id.startsWith("tailwindcss/") || from === "tailwindcss/") {
       const name = id === "tailwindcss" ? "index" : id.replace(/^(tailwindcss\/|\.\/)/, "").replace(/\.css$/, "");
       if (Object.hasOwn(builtin, name)) return {path: "tailwindcss/" + name, base: "tailwindcss/", content: builtin[name]};
     } else {
       const url = new URL(id, "https://website.local" + from);
       if (url.origin === "https://website.local" && Object.hasOwn(styles, url.pathname)) {
         return {path: url.pathname, base: base(url.pathname), content: styles[url.pathname]};
       }
     }
     throw new Error("Unknown stylesheet " + id);
   }
 });
 console.log("1\n" + compiler.build(candidates));
} catch (e) {
 console.log("0\n" + e.message);
}
`
