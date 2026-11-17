package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
)

type fakeSource struct {
	details Details
	err     error
	body    string
}

func (f fakeSource) Details(context.Context, string) (Details, error) { return f.details, f.err }
func (f fakeSource) Track(context.Context, string) ([]byte, error)    { return []byte(f.body), nil }

const json3 = `{"events":[{"tStartMs":2000,"dDurationMs":2000,"segs":[{"utf8":"second"}]},{"tStartMs":0,"dDurationMs":2000,"segs":[{"utf8":"first &amp; best"}]}]}`

func TestPickTrack(t *testing.T) {
	tracks := []CaptionTrack{{LanguageCode: "en", Kind: "asr", URL: "auto"}, {LanguageCode: "fr", URL: "fr"}, {LanguageCode: "en-GB", URL: "manual"}}
	if tr, _ := PickTrack(tracks); tr.URL != "manual" {
		t.Fatalf("got %+v", tr)
	}
	if tr, _ := PickTrack(tracks[:2]); tr.URL != "auto" {
		t.Fatalf("got %+v", tr)
	}
	if _, ok := PickTrack(tracks[1:2]); ok {
		t.Fatal("French track picked")
	}
}

func TestGetTranscript(t *testing.T) {
	ok := Details{Title: "T", DurationSec: 10, Playable: true, Tracks: []CaptionTrack{{LanguageCode: "en", URL: "u"}}}
	tr, err := GetTranscript(context.Background(), "abcdefghijk", fakeSource{details: ok, body: json3})
	if err != nil || len(tr.Captions) != 2 || tr.Captions[0].Text != "first & best" || tr.Auto {
		t.Fatalf("%v %+v", err, tr)
	}
	code := func(err error) contract.TrackError {
		var e *Error
		if errors.As(err, &e) {
			return e.Code
		}
		return "?"
	}
	cases := map[contract.TrackError]Source{
		contract.ErrNoCaptions:       fakeSource{details: Details{Playable: true, Tracks: []CaptionTrack{{LanguageCode: "de"}}}},
		contract.ErrLiveNotSupported: fakeSource{details: Details{IsLive: true}},
		contract.ErrVideoUnavailable: fakeSource{err: errors.New("down")},
	}
	for want, src := range cases {
		if _, err := GetTranscript(context.Background(), "abcdefghijk", src); code(err) != want {
			t.Errorf("want %s, got %v", want, err)
		}
	}
	if _, err := GetTranscript(context.Background(), "abcdefghijk", fakeSource{details: ok, body: `{"events":[]}`}); code(err) != contract.ErrNoCaptions {
		t.Errorf("empty track: %v", err)
	}
	if _, err := GetTranscript(context.Background(), "abcdefghijk", fakeSource{details: Details{}}); code(err) != contract.ErrVideoUnavailable {
		t.Errorf("unplayable: %v", err)
	}
	if _, err := GetTranscript(context.Background(), "bad", fakeSource{}); code(err) != contract.ErrVideoUnavailable {
		t.Errorf("bad id: %v", err)
	}
}

// The Innertube client must fall through clients until one returns caption tracks.
func TestInnertubeTriesClientsInOrder(t *testing.T) {
	var clients []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/timedtext" {
			if r.URL.Query().Get("fmt") != "json3" {
				t.Error("fmt=json3 not requested")
			}
			io.WriteString(w, json3)
			return
		}
		var body struct {
			Context struct{ Client struct{ ClientName string } }
			VideoID string
		}
		json.NewDecoder(r.Body).Decode(&body)
		clients = append(clients, body.Context.Client.ClientName)
		if body.Context.Client.ClientName == "IOS" {
			io.WriteString(w, `{"playabilityStatus":{"status":"LOGIN_REQUIRED"}}`)
			return
		}
		io.WriteString(w, `{"playabilityStatus":{"status":"OK"},"videoDetails":{"title":"Lava","lengthSeconds":"170","shortDescription":"d"},
			"captions":{"playerCaptionsTracklistRenderer":{"captionTracks":[{"baseUrl":"`+"http://"+r.Host+`/timedtext?v=x","languageCode":"en","kind":"asr"}]}}}`)
	}))
	defer srv.Close()
	y := &Innertube{HTTP: srv.Client(), BaseURL: srv.URL}
	tr, err := GetTranscript(context.Background(), "abcdefghijk", y)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 2 || clients[0] != "IOS" || clients[1] != "ANDROID" {
		t.Fatalf("clients %v", clients)
	}
	if tr.Title != "Lava" || tr.DurationSec != 170 || !tr.Auto || len(tr.Captions) != 2 {
		t.Fatalf("%+v", tr)
	}
}
