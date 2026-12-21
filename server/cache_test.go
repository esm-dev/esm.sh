package server

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
)

func TestCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := t.Name()
		defer deleteCacheItem(key)
		calls := 0
		fetch := func() (int, error) {
			calls++
			return calls, nil
		}
		for _, want := range []int{1, 1, 2} {
			got, err := withCache(key, time.Second, fetch)
			if err != nil || got != want {
				t.Fatalf("got %d, %v, want %d", got, err, want)
			}
			time.Sleep(600 * time.Millisecond)
		}
		if got, _ := withCache(key, 0, fetch); got != 3 {
			t.Fatal("zero TTL did not bypass the cache")
		}
		gc(time.Now().Add(time.Second))
		if _, ok := cacheStore.Load(key); ok {
			t.Fatal("expired item retained")
		}
	})
}

func TestLRUCache(t *testing.T) {
	previous := cacheLRU
	t.Cleanup(func() { cacheLRU = previous })
	cacheLRU, _ = lru.New[string, any](1000)

	for i := range 2000 {
		withLRUCache(fmt.Sprintf("item-%d", i), func() ([]byte, error) {
			return []byte{byte(i % 256)}, nil
		})
	}
	if l := cacheLRU.Len(); l != 1000 {
		t.Fatalf("expected 1000 items in cache, got %d", l)
	}

	// the `gc` function does not remove items from the LRU cache
	gc(time.Now())
	if l := cacheLRU.Len(); l != 1000 {
		t.Fatalf("expected 1000 items in cache, got %d", l)
	}
}

func TestKeyedMutexExclusive(t *testing.T) {
	var m keyedMutex
	var holders, violations atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20000 {
				unlock := m.Lock("key")
				if holders.Add(1) != 1 {
					violations.Add(1)
				}
				holders.Add(-1)
				unlock()
			}
		})
	}
	wg.Wait()
	if n := violations.Load(); n > 0 {
		t.Fatalf("%d concurrent holders of one key", n)
	}
	if len(m.locks) != 0 {
		t.Fatalf("idle locks were retained: %d", len(m.locks))
	}
}
