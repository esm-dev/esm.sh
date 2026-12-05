package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/ije/gox/log"
)

type websiteServer struct {
	storage  storage.Storage
	owners   *lru.Cache[string, string]
	versions *lru.Cache[string, int]
	archives *lru.Cache[string, map[string][]byte]
	locks    keyedMutex
	uploads  chan struct{}
	loads    chan struct{}
}

func websiteRouter(store storage.Storage, logger *log.Logger, next http.Handler) http.Handler {
	owners, _ := lru.New[string, string](1024)
	versions, _ := lru.New[string, int](1024)
	archives, _ := lru.New[string, map[string][]byte](2)
	sites := &websiteServer{storage: store, owners: owners, versions: versions, archives: archives, uploads: make(chan struct{}, 2), loads: make(chan struct{}, 2)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.TrimSuffix(strings.ToLower((&url.URL{Host: r.Host}).Hostname()), ".")
		if id, ok := strings.CutSuffix(host, "."+config.WebsiteHost); ok {
			w.Header().Set("Cache-Control", ccTenMinutes)
			if !website.ValidID.MatchString(id) || len(id) > 63 {
				writeStatus(w, 404, "website not found")
				return
			}
			if r.Method != "GET" && r.Method != "HEAD" {
				w.Header().Set("Allow", "GET, HEAD")
				writeStatus(w, 405, "method not allowed")
				return
			}
			sites.serve(w, r, id)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/deploy" {
			sites.deploy(w, r, logger)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *websiteServer) owner(id string) (string, error) {
	if uid, ok := s.owners.Get(id); ok {
		return uid, nil
	}
	f, _, err := s.storage.Get("websites/apps/" + id)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 32))
	if err != nil {
		return "", err
	}
	n, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil || n <= 0 {
		return "", errors.New("invalid website owner")
	}
	uid := strconv.FormatInt(n, 10)
	s.owners.Add(id, uid)
	return uid, nil
}

var errWebsiteQuota = errors.New("each account can create up to 100 websites")

func (s *websiteServer) reserve(ctx context.Context, uid string) (string, error) {
	key := "websites/accounts/" + uid
	f, _, err := s.storage.Get(key)
	if errors.Is(err, storage.ErrNotFound) {
		if _, err = s.storage.Create(ctx, key, []byte(rand.Text())); err != nil {
			return "", err
		}
		f, _, err = s.storage.Get(key)
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	seed, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	words := [...]string{"birch", "cedar", "clover", "coral", "fern", "grove", "lake", "maple", "meadow", "moon", "ocean", "olive", "pebble", "pine", "river", "willow"}
	start := randv2.IntN(100)
	// [warning] every server must derive the same 100 slots from this account's permanent seed.
	for i := range 100 {
		slot := (start + i) % 100
		for collision := 0; ; collision++ {
			hash := sha256.Sum256(fmt.Appendf(nil, "%s/%d/%d", seed, slot, collision))
			suffix := strings.ToLower(base32.StdEncoding.EncodeToString(hash[1:6]))
			id := words[int(hash[0])%len(words)] + "-" + suffix
			if owner, ok := s.owners.Get(id); ok {
				if owner == uid {
					break
				}
				continue
			}
			created, err := s.storage.Create(ctx, "websites/apps/"+id, []byte(uid))
			if err != nil {
				return "", err
			}
			if created {
				s.owners.Add(id, uid)
				return id, nil
			}
			owner, err := s.owner(id)
			if err != nil {
				return "", err
			}
			if owner == uid {
				break
			}
		}
	}
	return "", errWebsiteQuota
}

func (s *websiteServer) latest(ctx context.Context, prefix string) (int, error) {
	if version, ok := s.versions.Get(prefix); ok {
		_, err := s.storage.StatContext(ctx, fmt.Sprintf("%s%d.tgz", prefix, version+1))
		if errors.Is(err, storage.ErrNotFound) {
			return version, nil
		}
		if err != nil {
			return 0, err
		}
	}
	keys, err := s.storage.List(prefix)
	if err != nil {
		return 0, err
	}
	latest := 0
	for _, key := range keys {
		if name, ok := strings.CutSuffix(path.Base(key), ".tgz"); ok {
			v, _ := strconv.Atoi(name)
			latest = max(latest, v)
		}
	}
	s.versions.Add(prefix, latest)
	return latest, nil
}

func (s *websiteServer) deploy(w http.ResponseWriter, r *http.Request, logger *log.Logger) {
	w.Header().Set("Cache-Control", "no-store")
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	session := parseGithubSession(token)
	if session == nil || session.ID <= 0 || !bearer {
		writeJSONError(w, 401, "run esm.sh login first")
		return
	}
	uid := strconv.FormatInt(session.ID, 10)
	if r.ContentLength == 0 {
		id, err := s.reserve(r.Context(), uid)
		if errors.Is(err, errWebsiteQuota) {
			writeJSONError(w, 409, err.Error())
			return
		}
		if err != nil {
			logger.Errorf("reserve website: %v", err)
			writeJSONError(w, 500, "could not reserve website")
			return
		}
		writeJSON(w, 201, map[string]string{"appId": id})
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	case <-r.Context().Done():
		return
	}
	body := http.MaxBytesReader(w, r.Body, website.MaxArchive)
	data, err := io.ReadAll(body)
	if err != nil {
		writeJSONError(w, 413, "could not read website archive")
		return
	}
	files, err := website.ReadArchive(bytes.NewReader(data))
	if err != nil {
		writeJSONError(w, 400, err.Error())
		return
	}
	id, _, err := website.AppID(files["index.html"])
	if err != nil || id == "" {
		writeJSONError(w, 400, "index.html must contain an appid issued by POST /deploy")
		return
	}
	owner, err := s.owner(id)
	if errors.Is(err, storage.ErrNotFound) || err == nil && owner != uid {
		writeJSONError(w, 403, "website does not belong to this account")
		return
	}
	if err != nil {
		writeJSONError(w, 500, "could not read website owner")
		return
	}
	prefix := "websites/" + uid + "/" + id + "/"
	version, err := s.latest(r.Context(), prefix)
	for err == nil {
		version++
		var created bool
		created, err = s.storage.Create(r.Context(), fmt.Sprintf("%s%d.tgz", prefix, version), data)
		if created {
			break
		}
	}
	if err != nil {
		logger.Errorf("deploy %s: %v", id, err)
		writeJSONError(w, 500, "could not publish website")
		return
	}
	s.versions.Add(prefix, version)
	host := id + "." + config.WebsiteHost
	origin, _ := url.Parse(getOrigin(r))
	result := map[string]any{"appId": id, "version": version}
	if !purgeCloudflare(logger, "hosts", []string{host}) {
		result["warning"] = "Cloudflare cache purge failed. Cached pages may take ten minutes to update."
	}
	if port := origin.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	result["url"] = origin.Scheme + "://" + host + "/"
	writeJSON(w, 201, result)
}

func (s *websiteServer) serve(w http.ResponseWriter, r *http.Request, id string) {
	uid, err := s.owner(id)
	if errors.Is(err, storage.ErrNotFound) {
		writeStatus(w, 404, "website not found")
		return
	}
	if err != nil {
		writeStatus(w, 500, "could not read website owner")
		return
	}
	prefix := "websites/" + uid + "/" + id + "/"
	query := r.URL.Query()
	pinned := query.Has("version")
	var version int
	if pinned {
		version, err = strconv.Atoi(query.Get("version"))
		if err != nil || version < 1 {
			writeStatus(w, 400, "invalid version")
			return
		}
	} else {
		version, err = s.latest(r.Context(), prefix)
		if err != nil {
			writeStatus(w, 500, "could not read website version")
			return
		}
	}
	if version == 0 {
		writeStatus(w, 404, "website has no deployments")
		return
	}
	key := fmt.Sprintf("%s%d.tgz", prefix, version)
	files, ok := s.archives.Get(key)
	if !ok {
		unlock, err := s.locks.LockContext(r.Context(), key)
		if err != nil {
			return
		}
		files, ok = s.archives.Get(key)
		if !ok {
			select {
			case s.loads <- struct{}{}:
			case <-r.Context().Done():
				unlock()
				return
			}
			var f io.ReadCloser
			f, _, err = s.storage.Get(key)
			if err == nil {
				files, err = website.ReadArchive(f)
				f.Close()
			}
			<-s.loads
			if err == nil {
				s.archives.Add(key, files)
			}
		}
		unlock()
		if errors.Is(err, storage.ErrNotFound) {
			writeStatus(w, 404, "version not found")
			return
		}
		if err != nil {
			writeStatus(w, 500, "could not read website archive")
			return
		}
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	data, ok := files[name]
	if !ok && path.Ext(name) == "" {
		name += ".html"
		data, ok = files[name]
	}
	status := 200
	if !ok {
		status = 404
		name = "404.html"
		data = files[name]
		if data == nil {
			writeStatus(w, 404, "not found")
			return
		}
		if string(bytes.TrimSpace(data)) == "@index.html" {
			name = "index.html"
			data = files[name]
			status = 200
		}
	}
	ext := path.Ext(name)
	ct := getContentType(name)
	switch {
	case ext == ".html" || ext == ".htm":
		data = websiteHTML(data, version, !ok)
	case website.IsModule(ext) || ext == ".css":
		if website.IsModule(ext) {
			ct = ctJavaScript
		}
		data, err = s.builtFile(r.Context(), prefix+strconv.Itoa(version), name, files, version)
		if err != nil {
			writeStatus(w, 500, err.Error())
			return
		}
	}
	if pinned && status == 200 {
		w.Header().Set("Cache-Control", ccImmutable)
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
