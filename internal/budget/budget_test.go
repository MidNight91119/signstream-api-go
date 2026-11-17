package budget

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/upstream"
)

// fakeClock drives the budget's timers by hand.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []timer
}

type timer struct {
	at time.Time
	fn func()
}

func newClock() *fakeClock { return &fakeClock{now: time.Unix(1_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timers = append(c.timers, timer{c.now.Add(d), fn})
}

// Advance moves time forward and fires due timers.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	kept := c.timers[:0]
	for _, t := range c.timers {
		if !t.at.After(c.now) {
			due = append(due, t.fn)
		} else {
			kept = append(kept, t)
		}
	}
	c.timers = kept
	c.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

func (o Options) with(c *fakeClock) Options {
	o.Now, o.AfterFunc = c.Now, c.AfterFunc
	return o
}

// launch starts n calls in the background and returns a channel that receives one value per
// started call. Calls finish immediately.
func launch(b *Budget, n, tokens int, actual int) chan struct{} {
	started := make(chan struct{}, n)
	for range n {
		go b.Run(context.Background(), tokens, func() (int, error) { started <- struct{}{}; return actual, nil })
	}
	return started
}

func settle() { time.Sleep(40 * time.Millisecond) }

func TestPerMinuteLimitAcrossCallers(t *testing.T) {
	c := newClock()
	b := New(Options{PerMinute: 5, Concurrency: 10}.with(c))
	started := launch(b, 12, 0, -1)
	settle()
	if len(started) != 5 {
		t.Fatalf("first minute started %d", len(started))
	}
	c.Advance(time.Minute)
	settle()
	if len(started) != 10 {
		t.Fatalf("second minute: %d", len(started))
	}
	c.Advance(time.Minute)
	settle()
	if s := b.Stats(); len(started) != 12 || s.PeakPerMinute != 5 {
		t.Fatalf("started %d, stats %+v", len(started), s)
	}
}

func TestHourlyCap(t *testing.T) {
	c := newClock()
	b := New(Options{PerMinute: 100, PerHour: 3, Concurrency: 10}.with(c))
	started := launch(b, 4, 0, -1)
	settle()
	c.Advance(10 * time.Minute)
	settle()
	if len(started) != 3 {
		t.Fatalf("hour cap broken: %d", len(started))
	}
	c.Advance(time.Hour)
	settle()
	if len(started) != 4 {
		t.Fatalf("after an hour: %d", len(started))
	}
}

func TestTokenWindowUsesRealUsage(t *testing.T) {
	c := newClock()
	b := New(Options{PerMinute: 100, TokensPerMinute: 10_000, Concurrency: 10}.with(c))
	// Estimated 6k each, but each really uses 1k: after the first returns, the second fits.
	started := launch(b, 1, 6_000, 1_000)
	settle()
	more := launch(b, 1, 6_000, 1_000)
	settle()
	if len(started)+len(more) != 2 {
		t.Fatal("real usage did not replace the estimate")
	}
	big := launch(b, 1, 9_500, -1)
	settle()
	if len(big) != 0 {
		t.Fatal("token cap not enforced")
	}
	c.Advance(time.Minute)
	settle()
	if len(big) != 1 {
		t.Fatal("call never started after the window moved")
	}
}

func TestOversizedCallRunsAlone(t *testing.T) {
	c := newClock()
	b := New(Options{PerMinute: 100, TokensPerMinute: 1_000, Concurrency: 1}.with(c))
	launch(b, 1, 50_000, -1)
	settle()
	if b.Stats().Started != 1 {
		t.Fatal("oversized call waited forever")
	}
}

func TestConcurrencyCap(t *testing.T) {
	b := New(Options{PerMinute: 100, Concurrency: 2})
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.Run(context.Background(), 0, func() (int, error) { <-release; return -1, nil })
		}()
	}
	settle()
	if s := b.Stats(); s.InFlight != 2 || s.Queued != 3 {
		t.Fatalf("stats %+v", s)
	}
	close(release)
	wg.Wait()
	if s := b.Stats(); s.PeakConcurrency != 2 || s.Started != 5 {
		t.Fatalf("stats %+v", s)
	}
}

func TestRateLimitPausesEveryone(t *testing.T) {
	c := newClock()
	b := New(Options{PerMinute: 100, Concurrency: 4}.with(c))
	err := b.Run(context.Background(), 0, func() (int, error) {
		return -1, &upstream.StatusError{Service: "cerebras", Status: 429, RetryAfter: "7"}
	})
	if limited, _, _ := upstream.RateLimit(err); !limited {
		t.Fatal("429 not passed through")
	}
	started := launch(b, 1, 0, -1)
	settle()
	c.Advance(6 * time.Second)
	settle()
	if len(started) != 0 {
		t.Fatal("started during the Retry-After pause")
	}
	c.Advance(time.Second)
	settle()
	if len(started) != 1 || b.Stats().RateLimited != 1 {
		t.Fatal("did not resume after the pause")
	}
}

func TestErrorsPassThroughAndCancelLeavesQueue(t *testing.T) {
	b := New(Options{PerMinute: 100, Concurrency: 1})
	boom := errors.New("boom")
	if err := b.Run(context.Background(), 0, func() (int, error) { return -1, boom }); err != boom {
		t.Fatalf("got %v", err)
	}
	release := make(chan struct{})
	go b.Run(context.Background(), 0, func() (int, error) { <-release; return -1, nil })
	settle()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- b.Run(ctx, 0, func() (int, error) { t.Error("cancelled call ran"); return -1, nil }) }()
	settle()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	close(release)
}

func TestCerebrasDefaults(t *testing.T) {
	if d := CerebrasDefaults("free"); d.PerMinute != 5 || d.PerHour != 150 || d.TokensPerMinute != 30_000 || d.Concurrency != 1 {
		t.Fatalf("free: %+v", d)
	}
	if d := CerebrasDefaults(""); d.PerMinute != 60 || d.Concurrency != 4 {
		t.Fatalf("paid: %+v", d)
	}
}
