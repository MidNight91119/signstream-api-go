package config

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaultsAndParsing(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALLOWED_ORIGINS": " https://a.example , ,https://b.example", "CEREBRAS_MODEL": "  ", "CEREBRAS_API_KEY": " csk-1 "}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8787 || cfg.CerebrasModel != "gpt-oss-120b" || cfg.MaxVideoSeconds != 900 || cfg.RateLimitDiscoverPerHour != 30 || len(cfg.AllowedOrigins) != 2 || cfg.CerebrasAPIKey != "csk-1" {
		t.Fatalf("%+v", cfg)
	}
	for k, v := range cfg.Describe() {
		if toString(v) == "csk-1" {
			t.Fatalf("Describe leaked the key in %s", k)
		}
	}
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func TestInvalidValues(t *testing.T) {
	_, err := Load(env(map[string]string{"PORT": "abc", "CEREBRAS_BATCH_SIZE": "61", "MAX_VIDEO_SECONDS": "-1"}))
	if err == nil || !strings.Contains(err.Error(), "PORT") || !strings.Contains(err.Error(), "CEREBRAS_BATCH_SIZE") || !strings.Contains(err.Error(), "MAX_VIDEO_SECONDS") {
		t.Fatalf("got %v", err)
	}
}
