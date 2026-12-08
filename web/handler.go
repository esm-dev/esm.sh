package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/esm-dev/esm.sh/internal/website"
	"golang.org/x/sync/singleflight"
)

type Config struct {
	AppDir   string
	Fallback string
	Dev      bool
	CDN      string
}

type Handler struct {
	config    Config
	mu        sync.Mutex
	dir       website.Directory
	devFiles  map[string][]byte
	framework string
	builds    map[string][]byte
	group     singleflight.Group
}

func NewHandler(config Config) *Handler {
	if config.AppDir == "" {
		config.AppDir = "."
	}
	return &Handler{config: config}
}

func (s *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		website.WriteStatus(w, 405, "method not allowed")
		return
	}
	if s.config.Dev {
		switch r.URL.Path {
		case "/@hmr-ws":
			s.ServeHmrWS(w, r)
			return
		case "/@hmr", "/@refresh", "/@prefresh", "/@vdr":
			s.ServeInternalJS(w, r, r.URL.Path[2:])
			return
		}
	}
	root, err := os.OpenRoot(s.config.AppDir)
	if err != nil {
		website.WriteStatus(w, 500, err.Error())
		return
	}
	defer root.Close()
	s.mu.Lock()
	previous := s.dir.Revision
	files, _, err := s.dir.Read(root)
	revision := s.dir.Revision
	if revision != previous {
		s.builds = make(map[string][]byte)
		if s.config.Dev {
			names, _ := json.Marshal(slices.Sorted(maps.Keys(files)))
			var tailwind []string
			for name, data := range files {
				if path.Ext(name) == ".css" && website.NeedsBuild(name, data, 0) {
					tailwind = append(tailwind, "/"+name)
				}
			}
			styles, _ := json.Marshal(tailwind)
			s.devFiles = maps.Clone(files)
			for name, data := range files {
				if (path.Ext(name) == ".html" || path.Ext(name) == ".htm") && name != "404.html" {
					page, framework := devHTML(data, s.config.CDN)
					if name == "index.html" {
						s.framework = framework
					}
					entry, _ := json.Marshal("/" + name)
					script := `<script type="module">import { watchFiles } from "/@hmr";watchFiles(` + string(entry) + "," + string(names) + "," + string(styles) + ")</script>"
					s.devFiles[name] = append(page, script...)
				}
			}
		}
	}
	framework := s.framework
	if s.config.Dev {
		files = s.devFiles
	}
	s.mu.Unlock()
	if err != nil {
		website.WriteStatus(w, 500, err.Error())
		return
	}

	website.ServeFiles(w, r, files, 0, false, s.config.Fallback, func(ctx context.Context, name string) ([]byte, error) {
		ext := path.Ext(name)
		refresh := framework != "" && website.IsModule(ext) && ext != ".svelte" && ext != ".vue"
		if !refresh && !website.NeedsBuild(name, files[name], 0) {
			return files[name], nil
		}
		s.mu.Lock()
		cached := s.builds[name]
		current := s.dir.Revision == revision
		s.mu.Unlock()
		if current && cached != nil {
			return cached, nil
		}
		key := fmt.Sprintf("%d/%s", revision, name)
		out, err, _ := s.group.Do(key, func() (any, error) {
			ctx := context.WithoutCancel(ctx)
			var data []byte
			var err error
			if refresh {
				var js string
				_, js, err = s.loadCompiler(ctx, framework, "", name, string(files[name]))
				data = []byte(js)
			} else {
				options := website.TransformOptions{Minify: os.Getenv("MINIFY") != "false"}
				if s.config.Dev {
					options.SourceMap = "inline"
					options.HotContext = ext == ".vue" || ext == ".svelte"
				}
				data, err = website.Build(ctx, name, files, 0, options, s.loadCompiler)
			}
			if err == nil {
				s.mu.Lock()
				if s.dir.Revision == revision {
					s.builds[name] = data
				}
				s.mu.Unlock()
			}
			return data, err
		})
		if err != nil {
			return nil, err
		}
		return out.([]byte), nil
	})
}

func (s *Handler) ServeInternalJS(w http.ResponseWriter, r *http.Request, name string) {
	data, err := efs.ReadFile("internal/" + name + ".js")
	if err != nil || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	if r.Method != http.MethodHead {
		w.Write(data)
	}
}
