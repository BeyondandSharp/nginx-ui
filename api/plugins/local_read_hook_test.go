package plugins

import (
	"testing"
	"time"
)

func TestLocalReadCacheInvalidation(t *testing.T) {
	invalidateReadCache()
	cachePut("read:/tmp/a", []byte("a"))
	if value, ok := cacheGet("read:/tmp/a"); !ok || string(value.([]byte)) != "a" {
		t.Fatal("cache miss for fresh value")
	}
	invalidateReadCache()
	if _, ok := cacheGet("read:/tmp/a"); ok {
		t.Fatal("cache survived invalidation")
	}
	cachePut("read:/tmp/b", []byte("b"))
	readCache.Store("read:/tmp/b", readCacheEntry{at: time.Now().Add(-3 * time.Second), data: []byte("b")})
	if _, ok := cacheGet("read:/tmp/b"); ok {
		t.Fatal("expired cache entry returned")
	}
}
