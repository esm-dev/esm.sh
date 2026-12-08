package web

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"golang.org/x/net/html"
)

var esmTarget = regexp.MustCompile(`/(es20[0-9]{2}|esnext|deno|denonext|node)/`)

func devImports(imports, root map[string]string, config importmap.Config, defaultCDN string) {
	cdn := cmp.Or(config.CDNOrigin(), defaultCDN)
	for key, raw := range imports {
		if !strings.HasPrefix(raw, importmap.DefaultCDNOrigin+"/") && (cdn == "" || !strings.HasPrefix(raw, cdn+"/")) {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		segment, rest, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		pkgName, options, _ := strings.Cut(segment, "&")
		name, _, _ := strings.Cut(strings.TrimPrefix(pkgName, "*"), "@")
		switch name {
		case "react", "react-dom", "preact", "vue", "svelte":
		default:
			continue
		}
		pkg, _, _ := strings.Cut(key, "/")
		main := imports[pkg]
		if main == "" {
			main = root[pkg]
		}
		target := config.Target
		if match := esmTarget.FindStringSubmatch(main); match != nil {
			target = match[1]
		} else if m, err := url.Parse(main); err == nil && m.Query().Has("target") {
			target = m.Query().Get("target")
		}
		if strings.HasSuffix(u.Path, ".mjs") && esmTarget.MatchString(u.Path) {
			if !strings.HasSuffix(u.Path, ".development.mjs") {
				u.Path = strings.TrimSuffix(u.Path, ".mjs") + ".development.mjs"
			}
		} else if strings.HasSuffix(u.Path, "/") {
			args, _ := url.ParseQuery(options)
			args.Set("dev", "")
			if target != "" && !args.Has("target") {
				args.Set("target", target)
			}
			u.Path = "/" + pkgName + "&" + args.Encode() + "/" + rest
		} else {
			q := u.Query()
			q.Set("dev", "")
			if target != "" && !q.Has("target") {
				q.Set("target", target)
			}
			u.RawQuery = q.Encode()
		}
		imports[key] = u.String()
	}
	for _, pkg := range []string{"react", "preact"} {
		if imports[pkg+"/jsx-dev-runtime"] != "" || imports[pkg+"/"] != "" {
			continue
		}
		raw := imports[pkg+"/jsx-runtime"]
		if raw == "" {
			raw = imports[pkg]
		}
		u, err := url.Parse(raw)
		if err != nil || raw == "" {
			continue
		}
		if strings.Contains(u.Path, "/jsx-runtime") {
			u.Path = strings.Replace(u.Path, "/jsx-runtime", "/jsx-dev-runtime", 1)
		} else if esmTarget.MatchString(u.Path) && strings.HasSuffix(u.Path, ".mjs") {
			u.Path = path.Join(path.Dir(u.Path), "jsx-dev-runtime.development.mjs")
		} else if u.IsAbs() {
			u.Path = strings.TrimSuffix(u.Path, "/") + "/jsx-dev-runtime"
		} else {
			continue
		}
		imports[pkg+"/jsx-dev-runtime"] = u.String()
	}
}

// devHTML uses defaultCDN for the imports without `config.cdn`, the CLI adds them from its saved CDN.
func devHTML(source []byte, defaultCDN string) ([]byte, string) {
	var out bytes.Buffer
	var framework string
	z := html.NewTokenizer(bytes.NewReader(source))
	for kind := z.Next(); kind != html.ErrorToken; kind = z.Next() {
		out.Write(z.Raw())
		if kind != html.StartTagToken {
			continue
		}
		tag := z.Token()
		if tag.Data != "script" {
			continue
		}
		for _, attr := range tag.Attr {
			if attr.Key != "type" || !strings.EqualFold(attr.Val, "importmap") {
				continue
			}
			var im importmap.ImportMapJson
			if z.Next() != html.TextToken || json.Unmarshal(z.Raw(), &im) != nil {
				out.Write(z.Raw())
				break
			}
			devImports(im.Imports, im.Imports, im.Config, defaultCDN)
			for _, scope := range im.Scopes {
				devImports(scope, im.Imports, im.Config, defaultCDN)
			}
			for key := range im.Imports {
				if pkg, ok := strings.CutSuffix(key, "/jsx-runtime"); ok {
					if framework != "" && framework != pkg {
						framework = "mixed"
						break
					}
					framework = pkg
				}
			}
			if framework == "" {
				react := im.Imports["react"] != "" || im.Imports["react/"] != ""
				preact := im.Imports["preact"] != "" || im.Imports["preact/"] != ""
				switch {
				case react && !preact:
					framework = "react"
				case preact && !react:
					framework = "preact"
				}
			}
			var fields map[string]json.RawMessage
			json.Unmarshal(z.Raw(), &fields)
			if im.Imports != nil {
				fields["imports"], _ = json.Marshal(im.Imports)
			}
			if im.Scopes != nil {
				fields["scopes"], _ = json.Marshal(im.Scopes)
			}
			data, _ := json.Marshal(fields)
			out.Write(data)
			break
		}
	}
	if framework == "react" || framework == "preact" {
		return out.Bytes(), framework
	}
	return out.Bytes(), ""
}
