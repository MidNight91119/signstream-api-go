// Package budget is one request budget per provider account.
//
// Every Cerebras call from every job and every retry goes through the same Budget, so several
// videos glossed at once cannot add up past the account's rate limit:
//
//   - at most Concurrency requests in flight
//   - at most PerMinute request starts in any 60-second window, and PerHour in any hour
//   - at most TokensPerMinute tokens in any 60-second window: each call is charged an estimate
//     up front, then its real usage when it returns
//   - a 429 pauses new starts for everyone (Retry-After, or Backoff)
//
// Waiting calls start in arrival order.
package budget

import (
	"context"
	"sync"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

// Options configures a Budget. Zero PerHour and TokensPerMinute mean "no cap".
type Options struct {
	PerMinute       int
	PerHour         int
	TokensPerMinute int
	Concurrency     int
	// Backoff is the pause after a 429 without a Retry-After header (default 2s).
	Backoff time.Duration
	// Now and AfterFunc are replaced by tests.
	Now       func() time.Time
	AfterFunc func(d time.Duration, fn func())
}

// Stats is a snapshot for logs and tests.
type Stats struct {
	Started             int
	InFlight            int
	Queued              int
	RateLimited         int
	PeakPerMinute       int
	PeakConcurrency     int
	PeakTokensPerMinute int
	TokensLastMinute    int
}

type entry struct {
	at     time.Time
	tokens int
}

type waiter struct {
	tokens int
	start  chan *entry
}

// Budget paces calls. Create it with New.
type Budget struct {
	opts Options

	mu          sync.Mutex
	starts      []*entry
	queue       []*waiter
	inFlight    int
	pausedUntil time.Time
	timerAt     time.Time
	stats       Stats
}

// New returns a Budget.
func New(opts Options) *Budget {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AfterFunc == nil {
		opts.AfterFunc = func(d time.Duration, fn func()) { time.AfterFunc(d, fn) }
	}
	if opts.Backoff == 0 {
		opts.Backoff = 2 * time.Second
	}
	if opts.Concurrency < 1 {
		opts.Concurrency = 1
	}
	if opts.PerMinute < 1 {
		opts.PerMinute = 1
	}
	return &Budget{opts: opts}
}

// tokensOpenAt is when the token window has room for `tokens` more. An empty window always
// has room, so one oversized call can still run alone.
func (b *Budget) tokensOpenAt(minute []*entry, tokens int) time.Time {
	if b.opts.TokensPerMinute <= 0 {
		return time.Time{}
	}
	used := 0
	for _, e := range minute {
		used += e.tokens
	}
	if used+tokens <= b.opts.TokensPerMinute {
		return time.Time{}
	}
	for _, e := range minute {
		used -= e.tokens
		if used+tokens <= b.opts.TokensPerMinute || used <= 0 {
			return e.at.Add(time.Minute)
		}
	}
	return time.Time{}
}

// pump starts as many queued calls as the budget allows. The caller holds b.mu.
func (b *Budget) pump() {
	for {
		if len(b.queue) == 0 || b.inFlight >= b.opts.Concurrency {
			return
		}
		t := b.opts.Now()
		keep := time.Minute
		if b.opts.PerHour > 0 {
			keep = time.Hour
		}
		for len(b.starts) > 0 && !b.starts[0].at.After(t.Add(-keep)) {
			b.starts = b.starts[1:]
		}
		var lastMinute []*entry
		for _, s := range b.starts {
			if s.at.After(t.Add(-time.Minute)) {
				lastMinute = append(lastMinute, s)
			}
		}
		head := b.queue[0]
		openAt := b.pausedUntil
		later := func(x time.Time) {
			if x.After(openAt) {
				openAt = x
			}
		}
		if len(lastMinute) >= b.opts.PerMinute {
			later(lastMinute[len(lastMinute)-b.opts.PerMinute].at.Add(time.Minute))
		}
		if b.opts.PerHour > 0 && len(b.starts) >= b.opts.PerHour {
			later(b.starts[len(b.starts)-b.opts.PerHour].at.Add(time.Hour))
		}
		later(b.tokensOpenAt(lastMinute, head.tokens))

		if openAt.After(t) {
			if b.timerAt.IsZero() || openAt.Before(b.timerAt) {
				b.timerAt = openAt
				b.opts.AfterFunc(openAt.Sub(t), func() {
					b.mu.Lock()
					defer b.mu.Unlock()
					b.timerAt = time.Time{}
					b.pump()
				})
			}
			return
		}

		e := &entry{at: t, tokens: head.tokens}
		b.starts = append(b.starts, e)
		b.inFlight++
		b.stats.Started++
		b.stats.PeakPerMinute = max(b.stats.PeakPerMinute, len(lastMinute)+1)
		b.stats.PeakConcurrency = max(b.stats.PeakConcurrency, b.inFlight)
		minuteTokens := e.tokens
		for _, s := range lastMinute {
			minuteTokens += s.tokens
		}
		b.stats.PeakTokensPerMinute = max(b.stats.PeakTokensPerMinute, minuteTokens)
		b.queue = b.queue[1:]
		head.start <- e
	}
}

// Run waits for a slot, then calls fn. tokens is the up-front estimate; fn returns the real
// usage (or a negative number to keep the estimate). A cancelled context gives up the place
// in the queue.
func (b *Budget) Run(ctx context.Context, tokens int, fn func() (actualTokens int, err error)) error {
	w := &waiter{tokens: tokens, start: make(chan *entry, 1)}
	b.mu.Lock()
	b.queue = append(b.queue, w)
	b.pump()
	b.mu.Unlock()

	var e *entry
	select {
	case e = <-w.start:
	case <-ctx.Done():
		b.mu.Lock()
		for i, q := range b.queue {
			if q == w {
				b.queue = append(b.queue[:i], b.queue[i+1:]...)
				b.mu.Unlock()
				return ctx.Err()
			}
		}
		b.mu.Unlock()
		e = <-w.start // it was started just before the cancel; run it so the slot is released
	}

	actual, err := fn()

	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil && actual >= 0 {
		e.tokens = actual
	}
	if limited, retryAfter, ok := upstream.RateLimit(err); limited {
		b.stats.RateLimited++
		pause := b.opts.Backoff
		if ok {
			pause = retryAfter
		}
		if until := b.opts.Now().Add(pause); until.After(b.pausedUntil) {
			b.pausedUntil = until
		}
	}
	b.inFlight--
	b.pump()
	return err
}

// Stats returns a snapshot.
func (b *Budget) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.stats
	s.InFlight = b.inFlight
	s.Queued = len(b.queue)
	t := b.opts.Now()
	for _, e := range b.starts {
		if e.at.After(t.Add(-time.Minute)) {
			s.TokensLastMinute += e.tokens
		}
	}
	return s
}

// CerebrasDefaults are the pacing defaults per Cerebras tier. The free limits were read from
// the provider's rate-limit headers during the hackathon; check paid quotas in the dashboard.
func CerebrasDefaults(tier string) Options {
	if tier == "free" {
		return Options{PerMinute: 5, PerHour: 150, TokensPerMinute: 30_000, Concurrency: 1}
	}
	return Options{PerMinute: 60, Concurrency: 4}
}
