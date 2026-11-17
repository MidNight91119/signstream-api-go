package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/cache"
	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/pipeline"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

const video = "abcdefghijk"

type fixture struct {
	m           *Manager
	store       *cache.Cache
	now         *time.Time
	transcripts atomic.Int32
	glossCalls  atomic.Int32
	fail        error
	gate        chan struct{}
	glossGate   chan struct{}
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{now: new(time.Time)}
	*f.now = time.Unix(0, 0)
	store, err := cache.Open(":memory:", func() time.Time { return *f.now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	f.store = store
	f.m = New(Options{Cache: store, Log: func(string) {}, Revision: func(contract.SignLang) Revision { return Revision{Gloss: "g", Dictionary: "d", Model: "m"} }, Deps: pipeline.Deps{
		MaxVideoSeconds: 900,
		BatchSize:       2,
		Dictionary:      func(contract.SignLang) []string { return nil },
		GetTranscript: func(context.Context, string) (youtube.Transcript, error) {
			f.transcripts.Add(1)
			if f.gate != nil {
				<-f.gate
			}
			if f.fail != nil {
				return youtube.Transcript{}, f.fail
			}
			return youtube.Transcript{DurationSec: 60, Captions: []contract.Caption{{Start: 0, End: 2, Text: "a"}, {Start: 2, End: 4, Text: "b"}, {Start: 4, End: 6, Text: "c"}}}, nil
		},
		GetContext: func(context.Context, string, string, string) *contract.VideoContext { return nil },
		TextToSigns: func(_ context.Context, caps []contract.Caption, _ gloss.Options) ([]contract.Segment, error) {
			n := f.glossCalls.Add(1)
			if f.glossGate != nil && n == 2 {
				<-f.glossGate
			}
			out := []contract.Segment{}
			for _, c := range caps {
				out = append(out, contract.Segment{Start: c.Start, End: c.End, Text: c.Text, Signs: []contract.Sign{{Gloss: "HELLO", Start: c.Start, Duration: 0.5}}})
			}
			return out, nil
		},
	}})
	return f
}

func TestOneJobForConcurrentRequestsThenCached(t *testing.T) {
	f := newFixture(t)
	f.gate = make(chan struct{})
	first, _ := f.m.Lookup(video, contract.ASL, LookupOptions{})
	second, _ := f.m.Lookup(video, contract.ASL, LookupOptions{})
	if !first.Started || second.Started || first.Track.Status != "processing" || f.m.RunningCount() != 1 {
		t.Fatalf("first %+v second %+v", first, second)
	}
	close(f.gate)
	done, _ := f.m.Wait(video, contract.ASL)
	if done.Status != "ready" || len(done.Segments) != 3 {
		t.Fatalf("done %+v", done)
	}
	cached, _ := f.m.Lookup(video, contract.ASL, LookupOptions{})
	if !cached.Cached || f.transcripts.Load() != 1 {
		t.Fatal("ready track not served from cache")
	}
	var rev Revision
	if ok, _ := f.store.Get(cache.RevisionKey(video, "ASL"), &rev); !ok || rev.Gloss != "g" {
		t.Fatal("revision not stored")
	}
}

func TestLanguagesSeparateAndRefreshRebuilds(t *testing.T) {
	f := newFixture(t)
	f.m.Lookup(video, contract.ASL, LookupOptions{})
	f.m.Wait(video, contract.ASL)
	f.m.Lookup(video, contract.ISL, LookupOptions{})
	f.m.Wait(video, contract.ISL)
	f.m.Lookup(video, contract.ASL, LookupOptions{Refresh: true})
	f.m.Wait(video, contract.ASL)
	if f.transcripts.Load() != 3 {
		t.Fatalf("builds %d", f.transcripts.Load())
	}
}

func TestErrorTracksExpire(t *testing.T) {
	f := newFixture(t)
	f.fail = &youtube.Error{Code: contract.ErrNoCaptions, Message: "none"}
	f.m.Lookup(video, contract.ASL, LookupOptions{})
	if track, _ := f.m.Wait(video, contract.ASL); track.Error != contract.ErrNoCaptions || track.Segments == nil {
		t.Fatalf("track %+v", track)
	}
	if r, _ := f.m.Lookup(video, contract.ASL, LookupOptions{}); !r.Cached {
		t.Fatal("error not cached")
	}
	*f.now = f.now.Add(11 * time.Minute)
	if r, _ := f.m.Lookup(video, contract.ASL, LookupOptions{}); !r.Started {
		t.Fatal("error cached too long")
	}
	f.m.Wait(video, contract.ASL)
}

func TestNoStart(t *testing.T) {
	f := newFixture(t)
	if _, ok := f.m.Lookup(video, contract.ASL, LookupOptions{NoStart: true}); ok || f.transcripts.Load() != 0 {
		t.Fatal("NoStart started a job")
	}
	if _, ok := f.m.Wait(video, contract.ASL); ok {
		t.Fatal("Wait found a track that does not exist")
	}
}

func TestPartialSegmentsWhileProcessing(t *testing.T) {
	f := newFixture(t)
	f.glossGate = make(chan struct{})
	f.m.Lookup(video, contract.ASL, LookupOptions{})
	deadline := time.Now().Add(2 * time.Second)
	for {
		r, _ := f.m.Lookup(video, contract.ASL, LookupOptions{})
		if len(r.Track.Segments) == 2 {
			if r.Track.Status != "processing" || *r.Track.Progress <= 0.25 {
				t.Fatalf("partial track %+v", r.Track)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no partial segments")
		}
		time.Sleep(time.Millisecond)
	}
	close(f.glossGate)
	if done, _ := f.m.Wait(video, contract.ASL); len(done.Segments) != 3 {
		t.Fatalf("final %+v", done)
	}
}

func TestManualUpload(t *testing.T) {
	f := newFixture(t)
	f.gate = make(chan struct{})
	f.m.Lookup(video, contract.ASL, LookupOptions{})
	if _, ok := f.m.StartManual(video, contract.ASL, youtube.Transcript{}); ok {
		t.Fatal("manual upload accepted while busy")
	}
	close(f.gate)
	f.m.Wait(video, contract.ASL)
	track, ok := f.m.StartManual(video, contract.ASL, youtube.Transcript{DurationSec: 2, Captions: []contract.Caption{{Start: 0, End: 2, Text: "x"}}})
	if !ok || track.Source != "manual" {
		t.Fatalf("%v %+v", ok, track)
	}
	done, _ := f.m.Wait(video, contract.ASL)
	if done.Source != "manual" || len(done.Segments) != 1 || f.transcripts.Load() != 1 {
		t.Fatalf("done %+v transcripts %d", done, f.transcripts.Load())
	}
}
