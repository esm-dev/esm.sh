package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/ije/gox/log"
	bolt "go.etcd.io/bbolt"
)

type websiteServer struct {
	storage  storage.Storage
	db       *websiteDB
	archives *lru.Cache[string, map[string][]byte]
	locks    keyedMutex
	uploads  chan struct{}
	loads    chan struct{}
}

func websiteRouter(store storage.Storage, db *websiteDB, logger *log.Logger, next http.Handler) http.Handler {
	archives, _ := lru.New[string, map[string][]byte](2)
	sites := &websiteServer{storage: store, db: db, archives: archives, uploads: make(chan struct{}, 2), loads: make(chan struct{}, 2)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.TrimSuffix(strings.ToLower((&url.URL{Host: r.Host}).Hostname()), ".")
		// [warning] only app IDs claim the host, so the CDN still works on names like `esm.localhost`.
		if id, ok := strings.CutSuffix(host, "."+config.WebsiteHost); ok && len(id) <= 63 && website.ValidID.MatchString(id) {
			w.Header().Set("Cache-Control", ccWebsite)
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

func (s *websiteServer) deploy(w http.ResponseWriter, r *http.Request, logger *log.Logger) {
	session := requireGitHubLogin(w, r)
	if session == nil {
		return
	}
	if r.ContentLength == 0 {
		id, err := s.db.reserve(session.ID)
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
		if _, ok := err.(*http.MaxBytesError); ok {
			writeJSONError(w, 413, "website archive is too large")
		} else {
			writeJSONError(w, 400, "could not read website archive")
		}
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
	unlock, err := s.locks.LockContext(r.Context(), "publish/"+id)
	if err != nil {
		return
	}
	defer unlock()
	record, err := s.db.get(id, 0)
	if errors.Is(err, storage.ErrNotFound) || err == nil && record.owner != session.ID {
		writeJSONError(w, 403, "website does not belong to this account")
		return
	}
	if err != nil {
		writeJSONError(w, 500, "could not read website owner")
		return
	}
	prefix := fmt.Sprintf("websites/%d/%s/", record.owner, id)
	var archiveKey string
	// [warning] a restored backup may predate an archive. Never overwrite an immutable release.
	for {
		record.version++
		var created bool
		archiveKey = fmt.Sprintf("%s%d.tgz", prefix, record.version)
		created, err = s.storage.Create(r.Context(), archiveKey, data)
		if err != nil || created {
			break
		}
	}
	if err == nil {
		err = s.db.update(func(tx *bolt.Tx) error { return record.save(tx, id, true) })
	}
	if err != nil {
		logger.Errorf("deploy %s: %v", id, err)
		writeJSONError(w, 500, "could not publish website")
		return
	}

	s.archives.Add(archiveKey, files)
	host := id + "." + config.WebsiteHost
	origin, _ := url.Parse(getOrigin(r))
	result := map[string]any{"appId": id, "version": record.version}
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
	query := r.URL.Query()
	requested := 0
	if query.Has("version") {
		var err error
		requested, err = strconv.Atoi(query.Get("version"))
		if err != nil || requested < 1 {
			writeStatus(w, 400, "invalid version")
			return
		}
	}
	record, err := s.db.get(id, requested)
	if errors.Is(err, storage.ErrNotFound) {
		writeStatus(w, 404, "website not found")
		return
	}
	if errors.Is(err, errWebsiteVersion) {
		writeStatus(w, 404, err.Error())
		return
	}
	if err != nil {
		writeStatus(w, 500, "could not read website record")
		return
	}
	prefix := fmt.Sprintf("websites/%d/%s/", record.owner, id)
	version := record.version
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
	website.ServeFiles(w, r, files, version, requested > 0, "", func(ctx context.Context, name string) ([]byte, error) {
		return s.builtFile(ctx, prefix+strconv.Itoa(version), name, files, version)
	})
}
