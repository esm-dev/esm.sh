package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	bolt "go.etcd.io/bbolt"
)

func TestWebsiteWords(t *testing.T) {
	if len(websiteWords) < 2 {
		t.Fatal("website names need at least two distinct words")
	}
	seen := make(map[string]bool, len(websiteWords))
	for _, word := range websiteWords {
		if !website.ValidName.MatchString(word) || strings.Contains(word, "-") {
			t.Errorf("invalid website word %q", word)
		}
		if seen[word] {
			t.Errorf("duplicate website word %q", word)
		}
		seen[word] = true
	}
}

func TestWebsiteIDCollisions(t *testing.T) {
	store, _, logger := newPurgeTestEnv(t)
	db, err := openWebsiteDB(t.TempDir(), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	words := websiteWords
	websiteWords = []string{"oak", "ash"}
	defer func() { websiteWords = words }()
	login := strings.Repeat("a", 39)
	for _, name := range []string{"oakash", "ashoak"} {
		if _, err := db.reserve(42, login, name); err != nil {
			t.Fatal(err)
		}
	}
	counts := make(map[string]int)
	for range 10 {
		id, err := db.reserve(42, login, "")
		if err != nil {
			t.Fatal(err)
		}
		rest := strings.TrimPrefix(id, login+"-")
		pair := strings.TrimRight(rest, "0123456789")
		if pair != "oakash" && pair != "ashoak" {
			t.Fatalf("unexpected generated ID %q", id)
		}
		counts[pair]++
		if want := fmt.Sprintf("%s-%s%d", login, pair, counts[pair]+1); id != want {
			t.Fatalf("got %q, want %q", id, want)
		}
	}
}

func TestWebsiteNamedReserveOwner(t *testing.T) {
	store, _, logger := newPurgeTestEnv(t)
	db, err := openWebsiteDB(t.TempDir(), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	for range 2 {
		if id, err := db.reserve(42, "user", "blog"); err != nil || id != "user-blog" {
			t.Fatal(id, err)
		}
	}
	if _, err := db.reserve(43, "user", "blog"); !errors.Is(err, errWebsiteNameTaken) {
		t.Fatal(err)
	}
	db.db.View(func(tx *bolt.Tx) error {
		if count := tx.Bucket(websiteMeta).Get([]byte("42")); len(count) != 1 || count[0] != 1 {
			t.Fatalf("quota counted %v", count)
		}
		return nil
	})
}

type websiteBackupStore struct {
	storage.Storage
	put func(context.Context, string, io.Reader) error
}

func (s websiteBackupStore) PutContext(ctx context.Context, key string, r io.Reader) error {
	return s.put(ctx, key, r)
}

func TestWebsiteDBBackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, _, logger := newPurgeTestEnv(t)
		var backups atomic.Int32
		var fail atomic.Bool
		fail.Store(true)
		slow := make(chan struct{})
		releaseUpload := sync.OnceFunc(func() { close(slow) })
		observe := websiteBackupStore{store, func(ctx context.Context, key string, r io.Reader) error {
			if key != websiteDBName {
				return fmt.Errorf("unexpected backup key %q", key)
			}
			n := backups.Add(1)
			if fail.Load() {
				return errors.New("offline")
			}
			if n == 2 {
				<-slow
			}
			return store.PutContext(ctx, key, r)
		}}
		dir := t.TempDir()
		db, err := openWebsiteDB(dir, observe, logger)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.close(); err != nil {
				t.Error(err)
			}
		}()
		defer releaseUpload()
		id, err := db.reserve(42, "user", "")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(750 * time.Millisecond)
		if err := db.update(func(tx *bolt.Tx) error { return (websiteRecord{42, 1}).save(tx, id, true) }); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(999 * time.Millisecond)
		synctest.Wait()
		if backups.Load() != 0 {
			t.Fatal("backed up before a full second of quiet")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if backups.Load() != 1 {
			t.Fatalf("got %d backups at the deadline", backups.Load())
		}
		fail.Store(false)
		time.Sleep(time.Second)
		synctest.Wait()
		if backups.Load() != 2 {
			t.Fatal("failed backup was not retried")
		}
		if err := db.update(func(tx *bolt.Tx) error { return (websiteRecord{42, 2}).save(tx, id, true) }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		releaseUpload()
		synctest.Wait()
		if backups.Load() != 3 {
			t.Fatalf("newer change during upload lost: %d attempts", backups.Load())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if backups.Load() != 3 {
			t.Fatal("backed up unchanged data")
		}
		if err := db.close(); err != nil {
			t.Fatal(err)
		}
		restored, err := openWebsiteDB(t.TempDir(), store, logger)
		if err != nil {
			t.Fatal(err)
		}
		defer restored.close()
		if record, err := restored.get(id, 0); err != nil || record != (websiteRecord{42, 2}) {
			t.Fatal(record, err)
		}
		if record, err := restored.get(id, 1); err != nil || record != (websiteRecord{42, 1}) {
			t.Fatal(record, err)
		}
	})
}

type websiteArchiveStore struct {
	storage.Storage
	key   string
	reads int
}

func (s *websiteArchiveStore) Get(key string) (io.ReadCloser, storage.Stat, error) {
	if key != s.key {
		return nil, nil, fmt.Errorf("unexpected website GET %s", key)
	}
	s.reads++
	return s.Storage.Get(key)
}
func (*websiteArchiveStore) StatContext(context.Context, string) (storage.Stat, error) {
	return nil, errors.New("unexpected website HEAD")
}
func (*websiteArchiveStore) List(string) ([]string, error) {
	return nil, errors.New("unexpected website LIST")
}

func TestWebsiteDBMigrationAndRouting(t *testing.T) {
	store, _, logger := newPurgeTestEnv(t)
	const id = "oak-abc234xy"
	const key = "websites/42/" + id + "/2.tgz"
	for name, owner := range map[string]string{id: "42", "Bad_ID": "42", "elm-abc123": "nobody"} {
		if err := store.Put("websites/apps/"+name, strings.NewReader(owner)); err != nil {
			t.Fatal(err)
		}
	}
	archive, err := website.Archive(map[string][]byte{"index.html": []byte("hello")})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Put(key, archive); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db, err := openWebsiteDB(dir, store, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.close(); err != nil {
		t.Fatal(err)
	}
	if err = store.Delete(websiteDBName); err != nil {
		t.Fatal(err)
	}
	if err = store.Delete("websites/apps/" + id); err != nil {
		t.Fatal(err)
	}
	objects := &websiteArchiveStore{Storage: store, key: key}
	db, err = openWebsiteDB(dir, objects, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	if record, err := db.get(id, 0); err != nil || record != (websiteRecord{42, 2}) {
		t.Fatal(record, err)
	}
	if _, err := db.get("elm-abc123", 0); err != storage.ErrNotFound {
		t.Fatal(err)
	}
	router := websiteRouter(objects, db, logger, http.NotFoundHandler())
	for _, tc := range []struct {
		id, path      string
		status, reads int
	}{
		{"unknown-abc123", "/", 404, 0}, {id, "/?rev=1", 404, 0}, {id, "/?rev=3", 404, 0},
		{id, "/", 200, 1}, {id, "/", 200, 1}, {id, "/?rev=2", 200, 1},
	} {
		req := httptest.NewRequest("GET", "http://"+tc.id+"."+config.WebsiteHost+tc.path, nil)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != tc.status || objects.reads != tc.reads {
			t.Fatalf("%s: %d, %d reads, %s", req.URL, res.Code, objects.reads, res.Body)
		}
	}
}

func TestWebsiteDBUpgradeVersionHistory(t *testing.T) {
	store, _, logger := newPurgeTestEnv(t)
	dir := t.TempDir()
	const id = "oak-abc123"
	db, err := openWebsiteDB(dir, store, logger)
	if err != nil {
		t.Fatal(err)
	}
	err = db.update(func(tx *bolt.Tx) error {
		if err := (websiteRecord{42, 3}).save(tx, id, true); err != nil {
			return err
		}
		return tx.DeleteBucket(websiteVersions)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.close(); err != nil {
		t.Fatal(err)
	}
	for _, v := range []int{1, 3, 4} {
		if err := store.Put(fmt.Sprintf("websites/42/%s/%d.tgz", id, v), strings.NewReader("archive")); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := range 2 {
		restored, err := openWebsiteDB(t.TempDir(), store, logger)
		if err != nil {
			t.Fatal(err)
		}
		for _, version := range []int{1, 3} {
			if record, err := restored.get(id, version); err != nil || record != (websiteRecord{42, version}) {
				t.Errorf("version %d: %v, %v", version, record, err)
			}
		}
		for _, version := range []int{2, 4} {
			if _, err := restored.get(id, version); !errors.Is(err, errWebsiteVersion) {
				t.Errorf("version %d: %v", version, err)
			}
		}
		if err := restored.close(); err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			if err := store.Delete("websites/42/" + id + "/1.tgz"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestWebsiteDBRecoverPendingBackup(t *testing.T) {
	store, _, logger := newPurgeTestEnv(t)
	dir := t.TempDir()
	offline := websiteBackupStore{store, func(context.Context, string, io.Reader) error { return errors.New("offline") }}
	db, err := openWebsiteDB(dir, offline, logger)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.reserve(27, "user", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.close(); err == nil {
		t.Fatal("lost backup failure")
	}
	db, err = openWebsiteDB(dir, store, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.close(); err != nil {
		t.Fatal(err)
	}
	copy, err := openWebsiteDB(filepath.Join(t.TempDir(), "restore"), store, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.close()
	if record, err := copy.get(id, 0); err != nil || record != (websiteRecord{owner: 27}) {
		t.Fatal(record, err)
	}
}
