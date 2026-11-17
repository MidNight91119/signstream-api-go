// Package jobs runs sign-track builds in the background.
//
// A cache miss starts one goroutine per video and language; requests that arrive while it runs
// share it and see its progress. Ready tracks are cached forever, error tracks for a short
// time, so a broken video is not retried on every poll.
package jobs

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/cache"
	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/jsutil"
	"github.com/MidNight91119/signstream-api-go/internal/pipeline"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

// Revision records what a ready track was built from, so stale tracks can be found later.
type Revision struct {
	Gloss      string `json:"gloss"`
	Dictionary string `json:"dictionary"`
	Model      string `json:"model"`
}

// Options configures a Manager.
type Options struct {
	Cache *cache.Cache
	Deps  pipeline.Deps
	Log   func(line string)
	// ErrorTTL is how long error tracks are remembered (default 10 minutes).
	ErrorTTL time.Duration
	// Revision, when set, is stored next to each ready track.
	Revision func(lang contract.SignLang) Revision
}

type job struct {
	track contract.SignTrack
	done  chan struct{}
}

// Manager owns the running jobs.
type Manager struct {
	opts    Options
	mu      sync.Mutex
	running map[string]*job
}

// New returns a Manager.
func New(opts Options) *Manager {
	if opts.Log == nil {
		opts.Log = func(line string) { slog.Info(line) }
	}
	if opts.ErrorTTL == 0 {
		opts.ErrorTTL = 10 * time.Minute
	}
	return &Manager{opts: opts, running: map[string]*job{}}
}

// Lookup is the result of asking for a track.
type Lookup struct {
	Track contract.SignTrack
	// Started is true when this call started a new job.
	Started bool
	Cached  bool
}

// LookupOptions tunes Lookup.
type LookupOptions struct {
	// Refresh drops the cached track and rebuilds it.
	Refresh bool
	// NoStart returns ok=false on a cache miss instead of starting a job.
	NoStart bool
}

// start launches a job. The caller holds m.mu.
func (m *Manager) start(videoID string, lang contract.SignLang, manual *youtube.Transcript) *job {
	key := cache.TrackKey(videoID, string(lang))
	source := contract.SourceYouTube
	deps := m.opts.Deps
	if manual != nil {
		source = contract.SourceManual
		transcript := *manual
		deps.GetTranscript = func(context.Context, string) (youtube.Transcript, error) { return transcript, nil }
	}
	j := &job{
		track: contract.SignTrack{VideoID: videoID, Lang: lang, Source: source, Status: contract.StatusProcessing, Progress: contract.Float(0), Segments: []contract.Segment{}},
		done:  make(chan struct{}),
	}
	var revision *Revision
	if m.opts.Revision != nil {
		r := m.opts.Revision(lang)
		revision = &r
	}
	m.running[key] = j

	go func() {
		// The job outlives the request that started it, so it does not use the request's context.
		track, metrics := pipeline.Build(context.Background(), videoID, lang, deps, func(p float64, segments []contract.Segment) {
			m.mu.Lock()
			defer m.mu.Unlock()
			j.track.Progress = contract.Float(jsutil.Round(p*100) / 100)
			if segments != nil {
				j.track.Segments = segments
			}
		}, source)

		ttl := time.Duration(0)
		if track.Status != contract.StatusReady {
			ttl = m.opts.ErrorTTL
		}
		m.mu.Lock()
		if err := m.opts.Cache.Set(key, track, ttl); err != nil {
			m.opts.Log("cache write failed for " + key + ": " + err.Error())
		}
		if track.Status == contract.StatusReady && revision != nil {
			_ = m.opts.Cache.Set(cache.RevisionKey(videoID, string(lang)), revision, 0)
		}
		j.track = track
		delete(m.running, key)
		m.mu.Unlock()

		m.opts.Log(pipeline.FormatMetrics(metrics))
		close(j.done)
	}()
	return j
}

// Lookup returns the running job's state, the cached track, or starts a new job.
// ok is false only with NoStart on a cache miss.
func (m *Manager) Lookup(videoID string, lang contract.SignLang, opts LookupOptions) (result Lookup, ok bool) {
	key := cache.TrackKey(videoID, string(lang))
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.running[key]; j != nil {
		return Lookup{Track: j.track}, true
	}
	if opts.Refresh {
		_ = m.opts.Cache.Delete(key)
	}
	var cached contract.SignTrack
	if found, _ := m.opts.Cache.Get(key, &cached); found {
		return Lookup{Track: withArrays(cached), Cached: true}, true
	}
	if opts.NoStart {
		return Lookup{}, false
	}
	return Lookup{Track: m.start(videoID, lang, nil).track, Started: true}, true
}

// StartManual glosses uploaded captions (the manual .vtt fallback), replacing any cached
// track. ok is false when a job for the video is already running.
func (m *Manager) StartManual(videoID string, lang contract.SignLang, manual youtube.Transcript) (track contract.SignTrack, ok bool) {
	key := cache.TrackKey(videoID, string(lang))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running[key] != nil {
		return contract.SignTrack{}, false
	}
	_ = m.opts.Cache.Delete(key)
	return m.start(videoID, lang, &manual).track, true
}

// Wait blocks until the running job for the video finishes, then returns the cached track.
// ok is false when there is neither a job nor a cached track. Used by tests and cache warming.
func (m *Manager) Wait(videoID string, lang contract.SignLang) (track contract.SignTrack, ok bool) {
	key := cache.TrackKey(videoID, string(lang))
	m.mu.Lock()
	j := m.running[key]
	m.mu.Unlock()
	if j != nil {
		<-j.done
		return j.track, true
	}
	found, _ := m.opts.Cache.Get(key, &track)
	return withArrays(track), found
}

// RunningCount is the number of jobs in flight.
func (m *Manager) RunningCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.running)
}

// withArrays makes sure a track read back from the cache encodes its lists as [] and not null.
func withArrays(t contract.SignTrack) contract.SignTrack {
	if t.Segments == nil {
		t.Segments = []contract.Segment{}
	}
	for i := range t.Segments {
		if t.Segments[i].Signs == nil {
			t.Segments[i].Signs = []contract.Sign{}
		}
	}
	return t
}
