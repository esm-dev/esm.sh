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
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/ije/gox/log"
	bolt "go.etcd.io/bbolt"
)

var legacyWebsiteID = regexp.MustCompile(`^[a-z]+(-[a-z]+)*-[a-z0-9]{6,8}$`)

type websiteServer struct {
	storage  storage.Storage
	db       *websiteDB
	archives *lru.Cache[string, map[string][]byte]
	cached   atomic.Int64
	locks    keyedMutex
	uploads  chan struct{}
	loads    chan struct{}
}

func websiteRouter(store storage.Storage, db *websiteDB, logger *log.Logger, next http.Handler) http.Handler {
	sites := &websiteServer{storage: store, db: db, uploads: make(chan struct{}, 2), loads: make(chan struct{}, 2)}
	sites.archives, _ = lru.NewWithEvict(1024, func(_ string, files map[string][]byte) { sites.cached.Add(-archiveSize(files)) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.TrimSuffix(strings.ToLower((&url.URL{Host: r.Host}).Hostname()), ".")
		if id, ok := strings.CutSuffix(host, "."+config.WebsiteHost); ok && website.ValidID(id) {
			query := r.URL.Query()
			version := 0
			if query.Has("rev") {
				var err error
				version, err = strconv.Atoi(query.Get("rev"))
				if err != nil || version < 1 {
					version = -1
				}
			}
			record, err := db.get(id, version)
			// old-style website hosts must still return 404. Other unregistered hosts may serve the CDN.
			missing := errors.Is(err, storage.ErrNotFound)
			if !missing || legacyWebsiteID.MatchString(id) {
				w.Header().Set("Cache-Control", ccWebsite)
				switch {
				case r.Method != "GET" && r.Method != "HEAD":
					w.Header().Set("Allow", "GET, HEAD")
					writeStatus(w, 405, "method not allowed")
				case version < 0:
					writeStatus(w, 400, "invalid version")
				case missing:
					writeStatus(w, 404, "website not found")
				case errors.Is(err, errWebsiteVersion):
					writeStatus(w, 404, err.Error())
				case err != nil:
					writeStatus(w, 500, "could not read website record")
				default:
					sites.serve(w, r, id, record)
				}
				return
			}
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
	login := strings.ToLower(session.Login)
	query := r.URL.Query()
	name := query.Get("name")
	if r.ContentLength == 0 || query.Has("name") {
		if len(login) > 39 || !website.ValidName.MatchString(login) {
			writeJSONError(w, 400, "GitHub username cannot be used in a website hostname")
			return
		}
	}
	if query.Has("name") && (!website.ValidSiteName.MatchString(name) || len(login)+1+len(name) > 63) {
		writeJSONError(w, 400, "use only lowercase letters and digits in the website name and keep the full app ID within 63 characters")
		return
	}
	if r.ContentLength == 0 {
		id, err := s.db.reserve(session.ID, login, name)
		if errors.Is(err, errWebsiteQuota) || errors.Is(err, errWebsiteNameTaken) {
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
	unlockUpload, err := s.locks.LockContext(r.Context(), "upload/"+strconv.FormatInt(session.ID, 10))
	if err != nil {
		return
	}
	defer unlockUpload()
	// a slow client must not hold its upload forever.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(5 * time.Minute))
	// spool the body to disk: only `s.uploads` archives may sit in memory at once.
	tmp, err := os.CreateTemp("", "esm-deploy-*.tgz")
	if err != nil {
		writeJSONError(w, 500, "could not read website archive")
		return
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, http.MaxBytesReader(w, r.Body, website.MaxArchive))
	if closeErr := tmp.Close(); err == nil && closeErr != nil {
		logger.Errorf("close website archive: %v", closeErr)
		writeJSONError(w, 500, "could not save website archive")
		return
	}
	if err != nil {
		if _, ok := err.(*http.MaxBytesError); ok {
			writeJSONError(w, 413, "website archive is too large")
		} else {
			writeJSONError(w, 400, "could not read website archive")
		}
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	case <-r.Context().Done():
		return
	}
	data, err := os.ReadFile(tmp.Name())
	if err != nil {
		writeJSONError(w, 500, "could not read website archive")
		return
	}
	files, err := website.ReadArchive(bytes.NewReader(data))
	if err != nil {
		writeJSONError(w, 400, err.Error())
		return
	}
	page, err := website.ParseIndexHTML(files["index.html"])
	id := page.AppID
	if err != nil || id == "" {
		writeJSONError(w, 400, "set data-appid on <html> in index.html to the app ID issued by POST /deploy")
		return
	}
	if name != "" && id != login+"-"+name {
		writeJSONError(w, 409, "the requested website name does not match data-appid in index.html")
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
	if err = s.db.update(func(tx *bolt.Tx) error { return addWebsiteUsage(tx, record.owner, int64(len(data))) }); err != nil {
		if errors.Is(err, errWebsiteStorage) {
			writeJSONError(w, 413, err.Error())
		} else {
			writeJSONError(w, 500, "could not publish website")
		}
		return
	}
	prefix := fmt.Sprintf("websites/%d/%s/", record.owner, id)
	var archiveKey string
	var created bool
	// a restored backup may predate an archive. Never overwrite an immutable release.
	for {
		record.version++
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
		// a created archive stays in storage, so it still counts toward the quota
		if !created {
			if refundErr := s.db.update(func(tx *bolt.Tx) error { return addWebsiteUsage(tx, record.owner, -int64(len(data))) }); refundErr != nil {
				logger.Errorf("refund website usage for %s: %v", id, refundErr)
			}
		}
		logger.Errorf("deploy %s: %v", id, err)
		writeJSONError(w, 500, "could not publish website")
		return
	}

	s.cache(archiveKey, files)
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

func (s *websiteServer) serve(w http.ResponseWriter, r *http.Request, id string, record websiteRecord) {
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
				s.cache(key, files)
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
	website.ServeFiles(w, r, files, version, func(ctx context.Context, name string) ([]byte, error) {
		return s.builtFile(ctx, prefix+strconv.Itoa(version), name, files, version)
	})
}

func (s *websiteServer) cache(key string, files map[string][]byte) {
	if ok, _ := s.archives.ContainsOrAdd(key, files); ok {
		return
	}
	s.cached.Add(archiveSize(files))
	for s.cached.Load() > 256<<20 && s.archives.Len() > 1 {
		s.archives.RemoveOldest()
	}
}

func archiveSize(files map[string][]byte) (n int64) {
	for name, data := range files {
		n += int64(len(name) + len(data))
	}
	return
}
