// Package config reads the API configuration from environment variables.
// Variable names match the original project's .env.example.
package config

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config is the validated configuration.
type Config struct {
	Port           int
	CerebrasAPIKey string
	CerebrasModel  string
	// CerebrasTier "free" paces requests for the free trial; anything else uses paid defaults.
	CerebrasTier string
	// Account-wide Cerebras budget overrides. Zero means "use the tier default".
	CerebrasRequestsPerMinute int
	CerebrasMaxConcurrent     int
	CerebrasTokensPerMinute   int
	// Per-video gloss settings. Zero means "use the tier default".
	CerebrasBatchSize   int
	CerebrasConcurrency int
	ExaAPIKey           string
	// DatabaseURL is the SQLite cache file, or ":memory:".
	DatabaseURL string
	// DictionaryPath is the sign dictionary JSON ({"lang": "ASL", "signs": {...}}).
	DictionaryPath string
	// AllowedOrigins are extra CORS origins.
	AllowedOrigins []string
	// AdminSecret enables ?refresh=1 and caption uploads. Both are disabled when empty.
	AdminSecret               string
	RateLimitNewVideosPerHour int
	RateLimitDiscoverPerHour  int
	MaxVideoSeconds           int
}

// Load validates the given lookup function (os.LookupEnv in production).
func Load(lookup func(string) (string, bool)) (Config, error) {
	var problems []string
	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}
	positive := func(key string, fallback int) int {
		raw := get(key)
		if raw == "" {
			return fallback
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			problems = append(problems, fmt.Sprintf("%s must be a positive whole number", key))
			return fallback
		}
		return n
	}
	bounded := func(key string, max int) int {
		raw := get(key)
		if raw == "" {
			return 0
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > max {
			problems = append(problems, fmt.Sprintf("%s must be between 1 and %d", key, max))
			return 0
		}
		return n
	}
	orDefault := func(key, fallback string) string {
		if v := get(key); v != "" {
			return v
		}
		return fallback
	}

	cfg := Config{
		Port:                      positive("PORT", 8787),
		CerebrasAPIKey:            get("CEREBRAS_API_KEY"),
		CerebrasModel:             orDefault("CEREBRAS_MODEL", "gpt-oss-120b"),
		CerebrasTier:              get("CEREBRAS_TIER"),
		CerebrasRequestsPerMinute: positive("CEREBRAS_REQUESTS_PER_MINUTE", 0),
		CerebrasMaxConcurrent:     positive("CEREBRAS_MAX_CONCURRENT", 0),
		CerebrasTokensPerMinute:   positive("CEREBRAS_TOKENS_PER_MINUTE", 0),
		CerebrasBatchSize:         bounded("CEREBRAS_BATCH_SIZE", 60),
		CerebrasConcurrency:       bounded("CEREBRAS_CONCURRENCY", 4),
		ExaAPIKey:                 get("EXA_API_KEY"),
		DatabaseURL:               orDefault("DATABASE_URL", "./data/signstream.sqlite"),
		DictionaryPath:            orDefault("DICTIONARY_PATH", "./dictionary.json"),
		AdminSecret:               get("ADMIN_SECRET"),
		RateLimitNewVideosPerHour: positive("RATE_LIMIT_NEW_VIDEOS_PER_HOUR", 20),
		RateLimitDiscoverPerHour:  positive("RATE_LIMIT_DISCOVER_PER_HOUR", 30),
		MaxVideoSeconds:           positive("MAX_VIDEO_SECONDS", 15*60),
	}
	for _, origin := range strings.Split(get("ALLOWED_ORIGINS"), ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			cfg.AllowedOrigins = append(cfg.AllowedOrigins, origin)
		}
	}
	if len(problems) > 0 {
		return Config{}, fmt.Errorf("invalid environment:\n  %s", strings.Join(problems, "\n  "))
	}
	return cfg, nil
}

// Describe is a summary that is safe to log: it says whether keys are set, never their values.
func (c Config) Describe() map[string]any {
	set := func(s string) string {
		if s == "" {
			return "missing"
		}
		return "set"
	}
	tier := c.CerebrasTier
	if tier == "" {
		tier = "(paid defaults)"
	}
	origins := strings.Join(c.AllowedOrigins, ",")
	if origins == "" {
		origins = "(defaults)"
	}
	return map[string]any{
		"PORT":              c.Port,
		"CEREBRAS_API_KEY":  set(c.CerebrasAPIKey),
		"CEREBRAS_MODEL":    c.CerebrasModel,
		"CEREBRAS_TIER":     tier,
		"EXA_API_KEY":       set(c.ExaAPIKey),
		"DATABASE_URL":      c.DatabaseURL,
		"DICTIONARY_PATH":   c.DictionaryPath,
		"ALLOWED_ORIGINS":   origins,
		"ADMIN_SECRET":      set(c.AdminSecret),
		"MAX_VIDEO_SECONDS": c.MaxVideoSeconds,
	}
}

// LoadDotEnv sets variables from a KEY=VALUE file without overriding ones already set.
// A missing file is not an error.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			os.Setenv(key, value)
		}
	}
	return scanner.Err()
}
