// Package ratelimit is an in-memory fixed-window rate limiter per key (client IP).
// It is enough for one API instance.
package ratelimit

import (
	"sync"
	"time"
)

type window struct {
	start time.Time
	count int
}

// Limiter allows `limit` hits per key in each window.
type Limiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	now     func() time.Time
	windows map[string]*window
}

// New returns a limiter. now may be nil.
func New(limit int, per time.Duration, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{limit: limit, window: per, now: now, windows: map[string]*window{}}
}

func (l *Limiter) current(key string) *window {
	t := l.now()
	w := l.windows[key]
	if w == nil || t.Sub(w.start) >= l.window {
		w = &window{start: t}
		l.windows[key] = w
	}
	if len(l.windows) > 10_000 {
		for k, v := range l.windows {
			if t.Sub(v.start) >= l.window {
				delete(l.windows, k)
			}
		}
	}
	return w
}

// Hit records a hit and reports false when the key is over the limit.
func (l *Limiter) Hit(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.current(key)
	if w.count >= l.limit {
		return false
	}
	w.count++
	return true
}

// Remaining is how many hits the key has left in the current window.
func (l *Limiter) Remaining(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(0, l.limit-l.current(key).count)
}
