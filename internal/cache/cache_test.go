package cache

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSetGetTTLAndKeys(t *testing.T) {
	now := time.Unix(100, 0)
	c, err := Open(":memory:", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Set("track:a:ASL", map[string]int{"n": 1}, 0)
	c.Set("track:b:ASL", "x", time.Minute)
	c.Set("discover:100%_off", "y", 0)
	var got map[string]int
	if ok, _ := c.Get("track:a:ASL", &got); !ok || got["n"] != 1 {
		t.Fatalf("got %v %v", ok, got)
	}
	if keys, _ := c.Keys("track:"); len(keys) != 2 {
		t.Fatalf("keys %v", keys)
	}
	if keys, _ := c.Keys("discover:100%"); len(keys) != 1 {
		t.Fatalf("LIKE wildcards must be escaped: %v", keys)
	}
	if keys, _ := c.Keys("discover:1_"); len(keys) != 0 {
		t.Fatalf("_ must be literal: %v", keys)
	}
	now = now.Add(time.Minute)
	var s string
	if ok, _ := c.Get("track:b:ASL", &s); ok {
		t.Fatal("expired value returned")
	}
	if keys, _ := c.Keys("track:"); len(keys) != 1 {
		t.Fatalf("expired key listed: %v", keys)
	}
	c.Delete("track:a:ASL")
	if ok, _ := c.Get("track:a:ASL", &got); ok {
		t.Fatal("deleted value returned")
	}
}

func TestFilePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "cache.sqlite")
	c, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Set("k", 42, 0)
	c.Close()
	c, _ = Open(path, nil)
	defer c.Close()
	var n int
	if ok, _ := c.Get("k", &n); !ok || n != 42 {
		t.Fatal("value not persisted")
	}
}

func TestKeyFormats(t *testing.T) {
	if TrackKey("v", "ASL") != "track:v:ASL" || DiscoverKey("  Lava ") != "discover:lava" || SignReferenceKey("Hi ") != "signref:hi" || ContextKey("v") != "context:v" || RevisionKey("v", "ASL") != "rev:v:ASL" {
		t.Fatal("key formats changed; they must match the original cache files")
	}
}
