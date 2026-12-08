package server

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	"github.com/ije/gox/log"
	bolt "go.etcd.io/bbolt"
)

const websiteDBName = "websites.db"

//go:embed website_words.txt
var websiteWordsText string

var (
	websiteWords        = strings.Fields(websiteWordsText)
	websiteRecords      = []byte("websites")
	websiteVersions     = []byte("versions")
	websiteMeta         = []byte("meta")
	pendingBackup       = []byte("pendingBackup")
	errWebsiteVersion   = errors.New("version not found")
	errWebsiteQuota     = errors.New("each account can create up to 100 websites")
	errWebsiteNameTaken = errors.New("website name is already taken")
	errWebsiteStorage   = errors.New("each account can store up to 10 GiB of website deployments")
)

type websiteRecord struct {
	owner   int64
	version int
}

type websiteDB struct {
	db         *bolt.DB
	storage    storage.Storage
	changed    chan time.Time
	done       chan struct{}
	closeErr   error
	lastChange time.Time
	mu         sync.Mutex
	closed     bool
}

func openWebsiteDB(dir string, store storage.Storage, logger *log.Logger) (*websiteDB, error) {
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	filename := filepath.Join(dir, websiteDBName)
	restoredBackup := false
	if _, err := os.Stat(filename); os.IsNotExist(err) {
		f, stat, err := store.Get(websiteDBName)
		if err == nil {
			defer f.Close()
			tmp, err := os.CreateTemp(dir, ".websites-*.db")
			if err != nil {
				return nil, err
			}
			defer os.Remove(tmp.Name())
			n, err := io.Copy(tmp, f)
			if err == nil && (n == 0 || n != stat.Size()) {
				err = errors.New("incomplete website database backup")
			}
			if err == nil {
				err = tmp.Sync()
			}
			if closeErr := tmp.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				return nil, err
			}
			restored, err := bolt.Open(tmp.Name(), 0600, &bolt.Options{ReadOnly: true})
			if err != nil {
				return nil, err
			}
			err = restored.View(func(tx *bolt.Tx) error {
				if tx.Bucket(websiteRecords) == nil || tx.Bucket(websiteMeta) == nil {
					return errors.New("invalid website database backup")
				}
				return nil
			})
			restored.Close()
			if err != nil {
				return nil, err
			}
			if err = os.Rename(tmp.Name(), filename); err != nil {
				return nil, err
			}
			restoredBackup = true
		} else if !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	db, err := bolt.Open(filename, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	dirty := false
	err = db.Update(func(tx *bolt.Tx) error {
		upgrade := tx.Bucket(websiteVersions) == nil
		history, err := tx.CreateBucketIfNotExists(websiteVersions)
		if err != nil {
			return err
		}
		if records := tx.Bucket(websiteRecords); records != nil {
			meta := tx.Bucket(websiteMeta)
			if meta == nil {
				return errors.New("invalid website database")
			}
			if upgrade {
				// [warning] older registries only recorded the latest publish. Archives above it may be uncommitted.
				err := records.ForEach(func(key, data []byte) error {
					record, err := decodeWebsiteRecord(data)
					if err != nil || record.version == 0 {
						return err
					}
					_, err = indexWebsiteArchives(store, history, string(key), record.owner, record.version)
					return err
				})
				if err != nil {
					return err
				}
				dirty = true
				return markWebsiteDBDirty(tx)
			}
			if restoredBackup {
				return meta.Delete(pendingBackup)
			}
			dirty = meta.Get(pendingBackup) != nil
			return nil
		}
		if _, err := tx.CreateBucket(websiteRecords); err != nil {
			return err
		}
		if _, err := tx.CreateBucket(websiteMeta); err != nil {
			return err
		}
		// [warning] import earlier deployments once, before the local registry becomes authoritative.
		keys, err := store.List("websites/apps/")
		if err != nil {
			return err
		}
		for _, key := range keys {
			id := strings.TrimPrefix(key, "websites/apps/")
			if !website.ValidID(id) {
				logger.Warnf("skip stored website %q: invalid ID", id)
				continue
			}
			f, _, err := store.Get(key)
			if err != nil {
				return err
			}
			data, err := io.ReadAll(io.LimitReader(f, 32))
			f.Close()
			if err != nil {
				return err
			}
			uid, err := strconv.ParseInt(string(data), 10, 64)
			if err != nil || uid <= 0 {
				logger.Warnf("skip stored website %q: invalid owner", id)
				continue
			}
			latest, err := indexWebsiteArchives(store, history, id, uid, math.MaxInt)
			if err != nil {
				return err
			}
			if err = (websiteRecord{owner: uid, version: latest}).save(tx, id, false); err != nil {
				return err
			}
		}
		dirty = len(keys) > 0
		if dirty {
			return markWebsiteDBDirty(tx)
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	registry := &websiteDB{db: db, storage: store, changed: make(chan time.Time, 1), done: make(chan struct{})}
	// [warning] replacing a live bbolt file breaks its file lock when storage is the work directory.
	if config.Storage.Type == "fs" {
		local, e1 := os.Stat(filename)
		backup, e2 := os.Stat(filepath.Join(config.Storage.Endpoint, websiteDBName))
		if e1 == nil && e2 == nil && os.SameFile(local, backup) {
			registry.storage = nil
		}
	}
	if dirty {
		registry.changed <- time.Now()
	}
	go func() {
		timer := time.NewTimer(time.Second)
		timer.Stop()
		defer timer.Stop()
		for {
			select {
			case changed, ok := <-registry.changed:
				if !ok {
					registry.closeErr = errors.Join(registry.backup(true), registry.db.Close())
					close(registry.done)
					return
				}
				timer.Reset(time.Until(changed.Add(time.Second)))
			case <-timer.C:
				if err := registry.backup(false); err != nil {
					logger.Errorf("back up websites.db: %v", err)
					timer.Reset(time.Second)
				}
			}
		}
	}()
	return registry, nil
}

func (db *websiteDB) backup(flush bool) error {
	db.mu.Lock()
	if !flush && time.Since(db.lastChange) < time.Second {
		db.mu.Unlock()
		return nil
	}
	tx, err := db.db.Begin(false)
	db.mu.Unlock()
	if err != nil {
		return err
	}
	revision := bytes.Clone(tx.Bucket(websiteMeta).Get(pendingBackup))
	if revision == nil {
		return tx.Rollback()
	}
	if db.storage != nil {
		snapshot, err := os.CreateTemp(filepath.Dir(db.db.Path()), ".websites-backup-*.db")
		if err != nil {
			tx.Rollback()
			return err
		}
		defer os.Remove(snapshot.Name())
		defer snapshot.Close()
		_, err = tx.WriteTo(snapshot)
		tx.Rollback()
		if err != nil {
			return err
		}
		if _, err = snapshot.Seek(0, io.SeekStart); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err = db.storage.PutContext(ctx, websiteDBName, snapshot); err != nil {
			return err
		}
	} else {
		tx.Rollback()
	}
	return db.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(websiteMeta)
		// [warning] a deployment can commit while the previous snapshot is uploading.
		if bytes.Equal(meta.Get(pendingBackup), revision) {
			return meta.Delete(pendingBackup)
		}
		return nil
	})
}

func (db *websiteDB) close() error {
	db.mu.Lock()
	if !db.closed {
		db.closed = true
		close(db.changed)
	}
	db.mu.Unlock()
	<-db.done
	return db.closeErr
}

func (db *websiteDB) update(fn func(*bolt.Tx) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return bolt.ErrDatabaseNotOpen
	}
	err := db.db.Update(func(tx *bolt.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return markWebsiteDBDirty(tx)
	})
	if err == nil {
		select {
		case <-db.changed:
		default:
		}
		db.lastChange = time.Now()
		db.changed <- db.lastChange
	}
	return err
}

func markWebsiteDBDirty(tx *bolt.Tx) error {
	return tx.Bucket(websiteMeta).Put(pendingBackup, binary.BigEndian.AppendUint64(nil, uint64(tx.ID())))
}

func websiteVersionKey(id string, version int) []byte {
	return binary.BigEndian.AppendUint64([]byte(id), uint64(version))
}

func indexWebsiteArchives(store storage.Storage, history *bolt.Bucket, id string, owner int64, limit int) (int, error) {
	prefix := fmt.Sprintf("websites/%d/%s/", owner, id)
	keys, err := store.List(prefix)
	if err != nil {
		return 0, err
	}
	latest := 0
	for _, key := range keys {
		filename, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		name, ok := strings.CutSuffix(filename, ".tgz")
		version, err := strconv.Atoi(name)
		if !ok || err != nil || version < 1 || version > limit || name != strconv.Itoa(version) {
			continue
		}
		if err := history.Put(websiteVersionKey(id, version), []byte{1}); err != nil {
			return 0, err
		}
		latest = max(latest, version)
	}
	return latest, nil
}

func decodeWebsiteRecord(data []byte) (websiteRecord, error) {
	if len(data) != 16 {
		return websiteRecord{}, errors.New("invalid website record")
	}
	return websiteRecord{int64(binary.BigEndian.Uint64(data)), int(binary.BigEndian.Uint64(data[8:]))}, nil
}

func (record websiteRecord) save(tx *bolt.Tx, id string, quota bool) error {
	sites := tx.Bucket(websiteRecords)
	key := []byte(id)
	if sites.Get(key) == nil {
		accounts := tx.Bucket(websiteMeta)
		uid := []byte(strconv.FormatInt(record.owner, 10))
		var count byte
		if b := accounts.Get(uid); len(b) > 0 {
			count = b[0]
		}
		if quota && count >= 100 {
			return errWebsiteQuota
		}
		if count < math.MaxUint8 {
			if err := accounts.Put(uid, []byte{count + 1}); err != nil {
				return err
			}
		}
	}
	if record.version > 0 {
		if err := tx.Bucket(websiteVersions).Put(websiteVersionKey(id, record.version), []byte{1}); err != nil {
			return err
		}
	}
	value := binary.BigEndian.AppendUint64(nil, uint64(record.owner))
	return sites.Put(key, binary.BigEndian.AppendUint64(value, uint64(record.version)))
}

// [warning] usage only grows: archives are immutable releases and are never deleted.
func addWebsiteUsage(tx *bolt.Tx, uid int64, size int64) error {
	meta := tx.Bucket(websiteMeta)
	key := []byte("usage:" + strconv.FormatInt(uid, 10))
	var used int64
	if b := meta.Get(key); len(b) == 8 {
		used = int64(binary.BigEndian.Uint64(b))
	}
	if used+size > 10*GB {
		return errWebsiteStorage
	}
	return meta.Put(key, binary.BigEndian.AppendUint64(nil, uint64(used+size)))
}

func (db *websiteDB) get(id string, version int) (record websiteRecord, err error) {
	err = db.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(websiteRecords).Get([]byte(id))
		if data == nil {
			return storage.ErrNotFound
		}
		record, err = decodeWebsiteRecord(data)
		if err != nil {
			return err
		}
		if version > 0 {
			if tx.Bucket(websiteVersions).Get(websiteVersionKey(id, version)) == nil {
				return errWebsiteVersion
			}
			record.version = version
		}
		return nil
	})
	return
}

func (db *websiteDB) reserve(uid int64, login, name string) (string, error) {
	var id string
	err := db.update(func(tx *bolt.Tx) error {
		sites := tx.Bucket(websiteRecords)
		if name != "" {
			id = login + "-" + name
			if data := sites.Get([]byte(id)); data != nil {
				if record, err := decodeWebsiteRecord(data); err == nil && record.owner == uid {
					return nil
				}
				return errWebsiteNameTaken
			}
			return (websiteRecord{owner: uid}).save(tx, id, true)
		}
		for {
			first, second := websiteWords[rand.IntN(len(websiteWords))], websiteWords[rand.IntN(len(websiteWords))]
			base := login + "-" + first + second
			if first == second || len(base)+len("100") > 63 {
				continue
			}
			id = base
			for index := 2; len(id) <= 63; index++ {
				if sites.Get([]byte(id)) == nil {
					return (websiteRecord{owner: uid}).save(tx, id, true)
				}
				id = base + strconv.Itoa(index)
			}
		}
	})
	return id, err
}
