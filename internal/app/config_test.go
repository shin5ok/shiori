package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"my-bookmark/internal/content"
)

func TestLoadConfigModelEnv(t *testing.T) {
	setupBaseEnv := func(t *testing.T) {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(cfgPath, []byte("domains: [data-cloud.jp]\ntags: [技術, AI]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APP_ENV", "development")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "test-project")
		t.Setenv("BASE_URL", "http://localhost:8080")
		t.Setenv("FIRESTORE_EMULATOR_HOST", "127.0.0.1:8085")
		t.Setenv("CONFIG_FILE", cfgPath)
		t.Setenv("GOOGLE_CLIENT_ID", "")
		t.Setenv("GOOGLE_CLIENT_SECRET", "")
		t.Setenv("GEMINI_MODEL", "")
		t.Setenv("GEMINI_LOCATION", "")
		t.Setenv("GEMINI_EFFORT", "")
		t.Setenv("GEMINI_IMAGE_MODEL", "")
		t.Setenv("GEMINI_IMAGE_LOCATION", "")
	}

	t.Run("defaults when MODEL_NAME and MODEL_REGION unset", func(t *testing.T) {
		setupBaseEnv(t)
		t.Setenv("MODEL_NAME", "")
		t.Setenv("MODEL_REGION", "")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if cfg.GeminiModel != "gemini-3.8-flash" || cfg.GeminiLocation != "global" {
			t.Fatalf("unexpected summary model/location: %s/%s", cfg.GeminiModel, cfg.GeminiLocation)
		}
		if cfg.GeminiEffort != "medium" {
			t.Fatalf("unexpected effort: %q, want %q", cfg.GeminiEffort, "medium")
		}
		if cfg.GeminiImageModel != "gemini-3-pro-image" || cfg.GeminiImageLocation != "global" {
			t.Fatalf("unexpected image model/location: %s/%s", cfg.GeminiImageModel, cfg.GeminiImageLocation)
		}
	})

	t.Run("overrides summary model and preserves image model when paired", func(t *testing.T) {
		setupBaseEnv(t)
		t.Setenv("GEMINI_MODEL", "gemini-2.0-flash")
		t.Setenv("GEMINI_LOCATION", "asia-northeast1")
		t.Setenv("GEMINI_IMAGE_MODEL", "gemini-3-pro-image")
		t.Setenv("GEMINI_IMAGE_LOCATION", "global")
		t.Setenv("MODEL_NAME", "gemini-helium")
		t.Setenv("MODEL_REGION", "global")
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if cfg.GeminiModel != "gemini-helium" || cfg.GeminiLocation != "global" {
			t.Fatalf("summary model not overridden: %s/%s", cfg.GeminiModel, cfg.GeminiLocation)
		}
		if cfg.GeminiImageModel != "gemini-3-pro-image" || cfg.GeminiImageLocation != "global" {
			t.Fatalf("image model should be preserved: %s/%s", cfg.GeminiImageModel, cfg.GeminiImageLocation)
		}
	})

	t.Run("error when only MODEL_NAME is set", func(t *testing.T) {
		setupBaseEnv(t)
		t.Setenv("MODEL_NAME", "gemini-2.5-flash")
		t.Setenv("MODEL_REGION", "")
		if _, err := LoadConfig(); !errors.Is(err, content.ErrInvalidLLMConfig) {
			t.Fatalf("got err=%v, want ErrInvalidLLMConfig", err)
		}
	})

	t.Run("error when only MODEL_REGION is set", func(t *testing.T) {
		setupBaseEnv(t)
		t.Setenv("MODEL_NAME", "")
		t.Setenv("MODEL_REGION", "us-central1")
		if _, err := LoadConfig(); !errors.Is(err, content.ErrInvalidLLMConfig) {
			t.Fatalf("got err=%v, want ErrInvalidLLMConfig", err)
		}
	})
}

func TestLoadConfigGeminiEffort(t *testing.T) {
	setupBaseEnv := func(t *testing.T) {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(cfgPath, []byte("domains: [data-cloud.jp]\ntags: [技術, AI]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APP_ENV", "development")
		t.Setenv("GOOGLE_CLOUD_PROJECT", "test-project")
		t.Setenv("BASE_URL", "http://localhost:8080")
		t.Setenv("FIRESTORE_EMULATOR_HOST", "127.0.0.1:8085")
		t.Setenv("CONFIG_FILE", cfgPath)
		t.Setenv("GOOGLE_CLIENT_ID", "")
		t.Setenv("GOOGLE_CLIENT_SECRET", "")
		t.Setenv("MODEL_NAME", "")
		t.Setenv("MODEL_REGION", "")
	}

	tests := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{name: "empty defaults to medium", value: "", want: "medium"},
		{name: "whitespace defaults to medium", value: "   \t  ", want: "medium"},
		{name: "minimal", value: "minimal", want: "minimal"},
		{name: "low", value: "low", want: "low"},
		{name: "medium", value: "medium", want: "medium"},
		{name: "high", value: "high", want: "high"},
		{name: "normalized uppercase and spaces", value: "  HIGH  ", want: "high"},
		{name: "invalid value", value: "max", wantErr: true},
		{name: "invalid numeric value", value: "1024", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupBaseEnv(t)
			t.Setenv("GEMINI_EFFORT", tc.value)
			cfg, err := LoadConfig()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for GEMINI_EFFORT=%q, got nil", tc.value)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for GEMINI_EFFORT=%q: %v", tc.value, err)
			}
			if cfg.GeminiEffort != tc.want {
				t.Fatalf("GeminiEffort=%q, want %q", cfg.GeminiEffort, tc.want)
			}
		})
	}
}
