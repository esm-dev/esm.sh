package website

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/esm-dev/esm.sh/internal/mime"
	"golang.org/x/net/html"
)

const CacheTenMinutes = "public, max-age=600, stale-if-error=86400"
const CacheImmutable = "public, max-age=31536000, immutable"

func WriteStatus(w http.ResponseWriter, code int, message string) {
	h := w.Header()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	if code >= 500 {
		// never cache server errors with the headers set before the failure
		h.Del("Cache-Control")
	}
	h.Set("Content-Length", strconv.Itoa(len(message)))
	w.WriteHeader(code)
	w.Write([]byte(message))
}

func VersionURL(raw string, version int) string {
	if version == 0 || raw == "" || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" {
		return raw
	}
	ext := path.Ext(u.Path)
	if !IsModule(ext) && ext != ".css" {
		return raw
	}
	q := u.Query()
	q.Set("rev", strconv.Itoa(version))
	u.RawQuery = q.Encode()
	return u.String()
}

func versionedImport(specifier string, version int) string {
	if version > 0 && (strings.HasPrefix(specifier, "./") || strings.HasPrefix(specifier, "../") || strings.HasPrefix(specifier, "/")) {
		return VersionURL(specifier, version)
	}
	return specifier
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
		if version > 0 && importMapScript && kind == html.TextToken {
			var im importmap.ImportMapJson
			if json.Unmarshal(z.Raw(), &im) == nil {
				changed := false
				mapsToPin := []map[string]string{im.Imports}
				for scope, imports := range im.Scopes {
					mapsToPin = append(mapsToPin, imports)
					if pinned := VersionURL(scope, version); pinned != scope {
						if _, ok := im.Scopes[pinned]; !ok {
							im.Scopes[pinned] = imports
							changed = true
						}
					}
				}
				for _, imports := range mapsToPin {
					for key, value := range imports {
						if pinned := VersionURL(value, version); pinned != value {
							imports[key] = pinned
							changed = true
						}
						if pinned := versionedImport(key, version); pinned != key {
							if _, ok := imports[pinned]; !ok {
								imports[pinned] = imports[key]
								changed = true
							}
						}
					}
				}
				for key, hash := range im.Integrity {
					if pinned := VersionURL(key, version); pinned != key {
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
				if v := VersionURL(attr.Val, version); v != attr.Val {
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

func ServeFiles(w http.ResponseWriter, r *http.Request, files map[string][]byte, version int, pinned bool, fallback string, build func(context.Context, string) ([]byte, error)) {
	var err error
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	data, ok := files[name]
	if !ok && path.Ext(name) == "" {
		if data, ok = files[name+".html"]; ok {
			name += ".html"
		} else if data, ok = files[name+"/index.html"]; ok {
			if !strings.HasSuffix(r.URL.Path, "/") {
				u := *r.URL
				u.Path += "/"
				http.Redirect(w, r, u.RequestURI(), http.StatusFound)
				return
			}
			name += "/index.html"
		}
	}
	status := 200
	if !ok {
		if file, found := files[strings.TrimPrefix(fallback, "/")]; fallback != "" && found {
			name = strings.TrimPrefix(fallback, "/")
			data = file
		} else {
			status = 404
			name = "404.html"
			data = files[name]
			if data == nil {
				WriteStatus(w, 404, "not found")
				return
			}
			if string(bytes.TrimSpace(data)) == "@index.html" {
				name = "index.html"
				data = files[name]
				status = 200
			}
		}
	}
	ext := path.Ext(name)
	ct := mime.GetContentType(name)
	switch {
	case ext == ".html" || ext == ".htm":
		data = websiteHTML(data, version, !ok)
	case IsModule(ext) || ext == ".css":
		if IsModule(ext) {
			ct = "application/javascript; charset=utf-8"
		}
		data, err = build(r.Context(), name)
		if err != nil {
			WriteStatus(w, 500, err.Error())
			return
		}
	}
	if pinned && status == 200 {
		w.Header().Set("Cache-Control", CacheImmutable)
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	if r.Method != "HEAD" {
		w.Write(data)
	}
}
