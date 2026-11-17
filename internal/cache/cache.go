// Package cache is a small key-value cache on SQLite. Values are JSON.
//
// The table layout and key formats are the same as the original Bun implementation, so an
// existing signstream.sqlite file can be opened by either server.
package cache

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Cache stores JSON values, optionally with a time to live.
type Cache struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens (and creates if needed) the cache at path. ":memory:" keeps it in memory.
// now may be nil; tests pass a fake clock.
func Open(path string, now func() time.Time) (*Cache, error) {
	if now == nil {
		now = time.Now
	}
	dsn := path
	if path == ":memory:" {
		dsn = "file::memory:"
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		dsn = "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: an in-memory database lives in its connection, and writes are serialised anyway.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, expires_at INTEGER)"); err != nil {
		db.Close()
		return nil, fmt.Errorf("create cache table: %w", err)
	}
	return &Cache{db: db, now: now}, nil
}

// Get reads key into dest and reports whether a live value was found.
func (c *Cache) Get(key string, dest any) (bool, error) {
	var value string
	var expires sql.NullInt64
	err := c.db.QueryRow("SELECT value, expires_at FROM kv WHERE key = ?", key).Scan(&value, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if expires.Valid && expires.Int64 <= c.now().UnixMilli() {
		return false, c.Delete(key)
	}
	if err := json.Unmarshal([]byte(value), dest); err != nil {
		return false, fmt.Errorf("cache value for %q: %w", key, err)
	}
	return true, nil
}

// Set stores value under key. A ttl of zero keeps it forever.
func (c *Cache) Set(key string, value any, ttl time.Duration) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var expires any
	if ttl > 0 {
		expires = c.now().UnixMilli() + ttl.Milliseconds()
	}
	_, err = c.db.Exec(
		"INSERT INTO kv (key, value, expires_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at",
		key, string(raw), expires,
	)
	return err
}

// Delete removes key.
func (c *Cache) Delete(key string) error {
	_, err := c.db.Exec("DELETE FROM kv WHERE key = ?", key)
	return err
}

// Keys lists the live keys that start with prefix, sorted.
func (c *Cache) Keys(prefix string) ([]string, error) {
	like := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix) + "%"
	rows, err := c.db.Query(
		`SELECT key FROM kv WHERE key LIKE ? ESCAPE '\' AND (expires_at IS NULL OR expires_at > ?) ORDER BY key`,
		like, c.now().UnixMilli(),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// Close closes the database.
func (c *Cache) Close() error { return c.db.Close() }

// Key builders, shared by every caller so the formats stay in one place.

func TrackKey(videoID, lang string) string { return "track:" + videoID + ":" + lang }
func ContextKey(videoID string) string     { return "context:" + videoID }
func DiscoverKey(q string) string          { return "discover:" + strings.ToLower(strings.TrimSpace(q)) }
func SignReferenceKey(word string) string {
	return "signref:" + strings.ToLower(strings.TrimSpace(word))
}
func RevisionKey(videoID, lang string) string { return "rev:" + videoID + ":" + lang }
