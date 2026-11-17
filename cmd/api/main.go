// Command api is the SignStream API server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/budget"
	"github.com/MidNight91119/signstream-api-go/internal/cache"
	"github.com/MidNight91119/signstream-api-go/internal/cerebras"
	"github.com/MidNight91119/signstream-api-go/internal/config"
	"github.com/MidNight91119/signstream-api-go/internal/contract"
	"github.com/MidNight91119/signstream-api-go/internal/dictionary"
	"github.com/MidNight91119/signstream-api-go/internal/exa"
	"github.com/MidNight91119/signstream-api-go/internal/gloss"
	"github.com/MidNight91119/signstream-api-go/internal/httpapi"
	"github.com/MidNight91119/signstream-api-go/internal/jobs"
	"github.com/MidNight91119/signstream-api-go/internal/pipeline"
	"github.com/MidNight91119/signstream-api-go/internal/ratelimit"
	"github.com/MidNight91119/signstream-api-go/internal/revision"
	"github.com/MidNight91119/signstream-api-go/internal/youtube"
)

func main() {
	if err := run(); err != nil {
		slog.Error("signstream api stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	if err := config.LoadDotEnv(".env"); err != nil {
		return err
	}
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return err
	}
	store, err := cache.Open(cfg.DatabaseURL, nil)
	if err != nil {
		return fmt.Errorf("open cache: %w", err)
	}
	defer store.Close()

	handler := httpapi.New(services(cfg, store, func(line string) { slog.Info(line) }))
	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	slog.Info("SignStream API config", "config", cfg.Describe())
	slog.Info(fmt.Sprintf("SignStream API on http://localhost:%d", cfg.Port))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// services wires the real YouTube, Exa and Cerebras clients into the API.
func services(cfg config.Config, store *cache.Cache, log func(string)) httpapi.Services {
	dict := dictionary.New(cfg.DictionaryPath)
	search := exa.NewSearch(cfg.ExaAPIKey)
	source := youtube.NewInnertube()

	translator := &gloss.Translator{
		Model:       cfg.CerebrasModel,
		Free:        cfg.CerebrasTier == "free",
		BatchSize:   cfg.CerebrasBatchSize,
		Concurrency: cfg.CerebrasConcurrency,
	}
	if cfg.CerebrasAPIKey != "" {
		limits := budget.CerebrasDefaults(cfg.CerebrasTier)
		if cfg.CerebrasRequestsPerMinute > 0 {
			limits.PerMinute = cfg.CerebrasRequestsPerMinute
		}
		if cfg.CerebrasTokensPerMinute > 0 {
			limits.TokensPerMinute = cfg.CerebrasTokensPerMinute
		}
		if cfg.CerebrasMaxConcurrent > 0 {
			limits.Concurrency = cfg.CerebrasMaxConcurrent
		}
		translator.Complete = cerebras.Budgeted(budget.New(limits), cerebras.New(cfg.CerebrasAPIKey).Complete)
	}

	glossRevision := revision.Gloss()
	manager := jobs.New(jobs.Options{
		Cache: store,
		Log:   log,
		Revision: func(lang contract.SignLang) jobs.Revision {
			return jobs.Revision{Gloss: glossRevision, Dictionary: revision.Dictionary(dict.Signs(lang)), Model: cfg.CerebrasModel}
		},
		Deps: pipeline.Deps{
			GetTranscript: func(ctx context.Context, videoID string) (youtube.Transcript, error) {
				return youtube.GetTranscript(ctx, videoID, source)
			},
			GetContext: func(ctx context.Context, videoID, title, description string) *contract.VideoContext {
				key := cache.ContextKey(videoID)
				var cached contract.VideoContext
				if found, _ := store.Get(key, &cached); found {
					return &cached
				}
				found := exa.VideoContext(ctx, search, title, description, 0, func(err error) {
					log("exa context failed for " + videoID + ": " + err.Error())
				})
				if found != nil {
					_ = store.Set(key, found, 0)
				}
				return found
			},
			TextToSigns:     translator.Translate,
			Dictionary:      dict.Signs,
			MaxVideoSeconds: float64(cfg.MaxVideoSeconds),
		},
	})

	s := httpapi.Services{
		HasCerebras:    cfg.CerebrasAPIKey != "",
		HasExa:         cfg.ExaAPIKey != "",
		AdminSecret:    cfg.AdminSecret,
		AllowedOrigins: cfg.AllowedOrigins,
		Cache:          store,
		Jobs:           manager,
		Dictionary:     dict.Signs,
		NewVideos:      ratelimit.New(cfg.RateLimitNewVideosPerHour, time.Hour, nil),
		DiscoverLimit:  ratelimit.New(cfg.RateLimitDiscoverPerHour, time.Hour, nil),
		Log:            log,
	}
	if search != nil {
		s.Discover = func(ctx context.Context, q string) ([]contract.DiscoverResult, error) {
			return exa.Discover(ctx, search, q)
		}
		s.SignReference = func(ctx context.Context, word string) ([]contract.SignReference, error) {
			return exa.SignReferences(ctx, search, word)
		}
	}
	return s
}
