package content

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"golang.org/x/oauth2"
	"my-bookmark/internal/summary"
)

func TestNewLLMModel(t *testing.T) {
	tests := []struct {
		name      string
		region    string
		modelName string
		want      []string
		wantErr   error
	}{
		{
			name:      "defaults when both empty",
			region:    "",
			modelName: "",
			want:      []string{"gemini-3.8-flash", "global"},
		},
		{
			name:      "custom pair",
			region:    "us-central1",
			modelName: "gemini-2.5-flash",
			want:      []string{"gemini-2.5-flash", "us-central1"},
		},
		{
			name:      "trimmed custom pair",
			region:    " asia-northeast1 ",
			modelName: " gemini-2.5-pro ",
			want:      []string{"gemini-2.5-pro", "asia-northeast1"},
		},
		{
			name:      "missing name",
			region:    "us-central1",
			modelName: "",
			wantErr:   ErrInvalidLLMConfig,
		},
		{
			name:      "missing region",
			region:    "",
			modelName: "gemini-2.5-flash",
			wantErr:   ErrInvalidLLMConfig,
		},
		{
			name:      "whitespace-only region with name",
			region:    "   ",
			modelName: "gemini-2.5-flash",
			wantErr:   ErrInvalidLLMConfig,
		},
		{
			name:      "region with whitespace-only name",
			region:    "us-central1",
			modelName: "   ",
			wantErr:   ErrInvalidLLMConfig,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, err := NewLLMModel(tc.region, tc.modelName)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got err=%v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got := m.GetLLM(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("GetLLM()=%v, want %v", got, tc.want)
			}
		})
	}

	var nilModel *LLMModel
	if got := nilModel.GetLLM(); !reflect.DeepEqual(got, []string{"gemini-3.8-flash", "global"}) {
		t.Fatalf("nil GetLLM()=%v", got)
	}
	if got := (&LLMModel{}).GetLLM(); !reflect.DeepEqual(got, []string{"gemini-3.8-flash", "global"}) {
		t.Fatalf("zero GetLLM()=%v", got)
	}
}

func TestGeminiModelSwitchAndErrors(t *testing.T) {
	llm, err := NewLLMModel("us-central1", "gemini-2.5-flash")
	if err != nil {
		t.Fatal(err)
	}
	pair := llm.GetLLM()
	wantPath := "/v1/projects/test-project/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent"

	t.Run("summarize uses switched model and region", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != wantPath {
				t.Errorf("path=%s, want %s", r.URL.Path, wantPath)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []any{map[string]any{
					"finishReason": "STOP",
					"content": map[string]any{
						"parts": []any{map[string]string{
							"text": `{"sufficient":true,"title":"切り替え後の要約タイトル","tldr":["結論の短文","重要性の短文"],"points":["要点1","要点2"]}`,
						}},
					},
				}},
			})
		}))
		defer server.Close()

		g := &Gemini{
			Project:     "test-project",
			Model:       pair[0],
			Location:    pair[1],
			TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}),
			Endpoint:    server.URL,
			Client:      server.Client(),
		}
		res, err := g.Summarize(context.Background(), "title", "body", summary.Standard, "")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Title != "切り替え後の要約タイトル" || calls != 1 {
			t.Fatalf("res=%+v calls=%d", res, calls)
		}
	})

	for _, status := range []int{http.StatusNotFound, http.StatusBadRequest, http.StatusForbidden} {
		t.Run("summarize permanent unavailable without fallback", func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != wantPath {
					t.Errorf("path=%s, want %s", r.URL.Path, wantPath)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()

			g := &Gemini{
				Project:     "test-project",
				Model:       pair[0],
				Location:    pair[1],
				TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}),
				Endpoint:    server.URL,
				Client:      server.Client(),
			}
			_, err := g.Summarize(context.Background(), "title", "body", summary.Standard, "")
			if !errors.Is(err, ErrLLMUnavailable) {
				t.Fatalf("status=%d err=%v, want ErrLLMUnavailable", status, err)
			}
			if calls != 1 {
				t.Fatalf("expected no fallback, got %d calls", calls)
			}
		})
	}

	t.Run("summarize 429 does not fallback and is not ErrLLMUnavailable", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != wantPath {
				t.Errorf("path=%s, want %s", r.URL.Path, wantPath)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		g := &Gemini{
			Project:     "test-project",
			Model:       pair[0],
			Location:    pair[1],
			TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}),
			Endpoint:    server.URL,
			Client:      server.Client(),
		}
		_, err := g.Summarize(context.Background(), "title", "body", summary.Standard, "")
		if err == nil || errors.Is(err, ErrLLMUnavailable) || !Retryable(err) {
			t.Fatalf("got err=%v (Retryable=%v)", err, Retryable(err))
		}
		if calls != 1 {
			t.Fatalf("expected no fallback on 429, got %d calls", calls)
		}
	})

	t.Run("infographic uses switched model and region", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != wantPath {
				t.Errorf("path=%s, want %s", r.URL.Path, wantPath)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []any{map[string]any{
					"finishReason": "STOP",
					"content": map[string]any{
						"parts": []any{map[string]any{
							"inlineData": map[string]any{
								"mimeType": "image/png",
								"data":     infographicPNG(t),
							},
						}},
					},
				}},
			})
		}))
		defer server.Close()

		g := &Gemini{
			Project:       "test-project",
			ImageModel:    pair[0],
			ImageLocation: pair[1],
			TokenSource:   oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}),
			Endpoint:      server.URL,
			Client:        server.Client(),
		}
		img, err := g.generateInfographicImage(context.Background(), "draw", "4:3")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if len(img.Data) == 0 || calls != 1 {
			t.Fatalf("img=%d bytes calls=%d", len(img.Data), calls)
		}
	})

	t.Run("infographic 429 does not fallback and is not ErrLLMUnavailable", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != wantPath {
				t.Errorf("path=%s, want %s", r.URL.Path, wantPath)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		g := &Gemini{
			Project:       "test-project",
			ImageModel:    pair[0],
			ImageLocation: pair[1],
			TokenSource:   oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}),
			Endpoint:      server.URL,
			Client:        server.Client(),
		}
		_, err := g.generateInfographicImage(context.Background(), "draw", "4:3")
		if err == nil || errors.Is(err, ErrLLMUnavailable) || !Retryable(err) {
			t.Fatalf("got err=%v (Retryable=%v)", err, Retryable(err))
		}
		if calls != 1 {
			t.Fatalf("expected no fallback on 429, got %d calls", calls)
		}
	})

	t.Run("infographic uses switched model and returns ErrLLMUnavailable on 404", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != wantPath {
				t.Errorf("path=%s, want %s", r.URL.Path, wantPath)
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		g := &Gemini{
			Project:       "test-project",
			ImageModel:    pair[0],
			ImageLocation: pair[1],
			TokenSource:   oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}),
			Endpoint:      server.URL,
			Client:        server.Client(),
		}
		_, err := g.generateInfographicImage(context.Background(), "draw", "4:3")
		if !errors.Is(err, ErrLLMUnavailable) {
			t.Fatalf("got err=%v, want ErrLLMUnavailable", err)
		}
		if calls != 1 {
			t.Fatalf("expected no fallback, got %d calls", calls)
		}
	})
}
