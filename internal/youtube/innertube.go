package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
)

// innertubeClient identifies one of YouTube's own apps. YouTube's web clients currently answer
// server requests with no caption tracks, while the mobile clients return the track list, so
// the mobile clients are tried first.
type innertubeClient struct {
	name      string // clientName in the request context
	id        string // X-Youtube-Client-Name header
	version   string
	userAgent string
	extra     map[string]any
}

// These values change as YouTube ships new app versions. When caption fetching starts failing
// for every video, update them first.
var innertubeClients = []innertubeClient{
	{
		name: "IOS", id: "5", version: "20.11.6",
		userAgent: "com.google.ios.youtube/20.11.6 (iPhone10,4; U; CPU iOS 16_7_7 like Mac OS X)",
		extra:     map[string]any{"deviceMake": "Apple", "deviceModel": "iPhone10,4", "osName": "iOS", "osVersion": "16.7.7.20H330"},
	},
	{
		name: "ANDROID", id: "3", version: "21.03.36",
		userAgent: "com.google.android.youtube/21.03.36(Linux; U; Android 16; en_US; SM-S908E Build/TP1A.220624.014) gzip",
		extra:     map[string]any{"androidSdkVersion": 36, "osName": "Android", "osVersion": "16"},
	},
	{
		name: "WEB", id: "1", version: "2.20260623.01.00",
		userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36",
	},
}

// Innertube is the production Source: it asks YouTube's player endpoint for video details and
// caption tracks, the way YouTube's own apps do.
type Innertube struct {
	HTTP    *http.Client
	BaseURL string
}

// NewInnertube returns a Source backed by youtube.com.
func NewInnertube() *Innertube {
	return &Innertube{HTTP: &http.Client{Timeout: 15 * time.Second}, BaseURL: "https://www.youtube.com"}
}

type playerResponse struct {
	PlayabilityStatus struct {
		Status string `json:"status"`
	} `json:"playabilityStatus"`
	VideoDetails struct {
		Title            string `json:"title"`
		ShortDescription string `json:"shortDescription"`
		LengthSeconds    string `json:"lengthSeconds"`
		IsLive           bool   `json:"isLive"`
		IsUpcoming       bool   `json:"isUpcoming"`
	} `json:"videoDetails"`
	Captions struct {
		Renderer struct {
			CaptionTracks []struct {
				BaseURL      string `json:"baseUrl"`
				LanguageCode string `json:"languageCode"`
				Kind         string `json:"kind"`
			} `json:"captionTracks"`
		} `json:"playerCaptionsTracklistRenderer"`
	} `json:"captions"`
}

func (y *Innertube) player(ctx context.Context, videoID string, c innertubeClient) (Details, error) {
	client := map[string]any{"clientName": c.name, "clientVersion": c.version, "hl": "en", "gl": "US"}
	for k, v := range c.extra {
		client[k] = v
	}
	body, err := json.Marshal(map[string]any{
		"context":        map[string]any{"client": client},
		"videoId":        videoID,
		"contentCheckOk": true,
		"racyCheckOk":    true,
	})
	if err != nil {
		return Details{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, y.BaseURL+"/youtubei/v1/player?prettyPrint=false", bytes.NewReader(body))
	if err != nil {
		return Details{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("X-Youtube-Client-Name", c.id)
	req.Header.Set("X-Youtube-Client-Version", c.version)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	res, err := y.HTTP.Do(req)
	if err != nil {
		return Details{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return Details{}, fmt.Errorf("YouTube %s client answered HTTP %d", c.name, res.StatusCode)
	}
	var pr playerResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&pr); err != nil {
		return Details{}, fmt.Errorf("YouTube %s client response: %w", c.name, err)
	}
	duration, _ := strconv.ParseFloat(pr.VideoDetails.LengthSeconds, 64)
	d := Details{
		VideoID:     videoID,
		Title:       pr.VideoDetails.Title,
		Description: pr.VideoDetails.ShortDescription,
		DurationSec: duration,
		IsLive:      pr.VideoDetails.IsLive || pr.VideoDetails.IsUpcoming,
		Playable:    pr.PlayabilityStatus.Status == "OK",
	}
	for _, t := range pr.Captions.Renderer.CaptionTracks {
		d.Tracks = append(d.Tracks, CaptionTrack{URL: t.BaseURL, LanguageCode: t.LanguageCode, Kind: t.Kind})
	}
	return d, nil
}

// Details tries each client in turn and returns the first answer that is playable and has
// caption tracks; otherwise the last answer it got.
func (y *Innertube) Details(ctx context.Context, videoID string) (Details, error) {
	var last *Details
	var lastErr error
	for _, c := range innertubeClients {
		d, err := y.player(ctx, videoID, c)
		if err != nil {
			lastErr = err
			continue
		}
		if d.Playable && len(d.Tracks) > 0 {
			return d, nil
		}
		last = &d
	}
	if last != nil {
		return *last, nil
	}
	if lastErr == nil {
		lastErr = errors.New("No YouTube client could load the video")
	}
	return Details{}, lastErr
}

// Track downloads a caption track as json3.
func (y *Innertube) Track(ctx context.Context, trackURL string) ([]byte, error) {
	u, err := url.Parse(trackURL)
	if err != nil {
		return nil, fail(contract.ErrNoCaptions, "Caption track URL is invalid")
	}
	q := u.Query()
	q.Set("fmt", "json3")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	res, err := y.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, fail(contract.ErrNoCaptions, "Caption download failed with HTTP %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 32<<20))
}
