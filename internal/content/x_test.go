package content

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestXStatusURL(t *testing.T) {
	tests := []struct {
		raw      string
		wantUser string
		wantID   string
		wantOK   bool
	}{
		{"https://x.com/dpcs68/status/2135003050670448955?s=09", "dpcs68", "2135003050670448955", true},
		{"https://twitter.com/jack/status/20", "jack", "20", true},
		{"https://mobile.x.com/user_1/statuses/123456", "user_1", "123456", true},
		{"https://www.twitter.com/i/web/status/987654321", "", "987654321", true},
		{"https://x.com/home", "", "", false},
		{"https://x.com/dpcs68/status/not-a-number", "", "", false},
		{"https://example.com/dpcs68/status/2135003050670448955", "", "", false},
		{"ftp://x.com/dpcs68/status/2135003050670448955", "", "", false},
	}
	for _, tc := range tests {
		user, id, ok := XStatusURL(tc.raw)
		if ok != tc.wantOK || user != tc.wantUser || id != tc.wantID {
			t.Errorf("XStatusURL(%q) = (%q, %q, %t), want (%q, %q, %t)", tc.raw, user, id, ok, tc.wantUser, tc.wantID, tc.wantOK)
		}
	}
}

func TestFetchXPost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dpcs68/status/2135003050670448955":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"code": 200,
				"message": "OK",
				"tweet": {
					"url": "https://x.com/dpcs68/status/2135003050670448955",
					"id": "2135003050670448955",
					"text": "長文ポストの本文です。Google Gemini Helium の詳細解説。",
					"created_at": "Mon Dec 21 13:22:48 +0000 2026",
					"author": {"name": "大鹏财商", "screen_name": "dpcs68"},
					"raw_text": {"facets": [
						{"type": "url", "replacement": "https://example.com/report"},
						{"type": "url", "replacement": "https://x.com/other/status/1"}
					]},
					"quote": {
						"text": "引用された投稿のテキストです。",
						"author": {"name": "QuoteUser", "screen_name": "quote_u"}
					}
				}
			}`))
		case "/writer/status/999":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"code": 200,
				"tweet": {
					"url": "https://x.com/writer/status/999",
					"text": "",
					"author": {"name": "Writer", "screen_name": "writer"},
					"article": {
						"title": "X記事のタイトル",
						"content": {"blocks": [{"text": "第1段落です。"}, {"text": "第2段落です。"}]}
					}
				}
			}`))
		case "/missing/status/404":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	prev := xAPIBase
	xAPIBase = server.URL
	defer func() { xAPIBase = prev }()

	t.Run("fetches note tweet with quote and external link", func(t *testing.T) {
		doc, err := FetchXPost(context.Background(), server.Client(), "https://x.com/dpcs68/status/2135003050670448955?s=09")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if doc.URL != "https://x.com/dpcs68/status/2135003050670448955" {
			t.Fatalf("unexpected URL: %q", doc.URL)
		}
		if !strings.Contains(doc.Text, "長文ポストの本文です") || !strings.Contains(doc.Text, "引用された投稿のテキストです") {
			t.Fatalf("missing post/quote text: %q", doc.Text)
		}
		if len(doc.Links) != 1 || doc.Links[0].URL != "https://example.com/report" {
			t.Fatalf("unexpected links: %+v", doc.Links)
		}
	})

	t.Run("fetches X article blocks and title", func(t *testing.T) {
		doc, err := FetchXPost(context.Background(), server.Client(), "https://x.com/writer/status/999")
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if doc.Title != "X記事のタイトル" {
			t.Fatalf("unexpected title: %q", doc.Title)
		}
		if !strings.Contains(doc.Text, "第1段落です。") || !strings.Contains(doc.Text, "第2段落です。") {
			t.Fatalf("missing article blocks: %q", doc.Text)
		}
	})

	t.Run("returns error on HTTP 404", func(t *testing.T) {
		if _, err := FetchXPost(context.Background(), server.Client(), "https://x.com/missing/status/404"); err == nil {
			t.Fatal("expected error on 404")
		}
	})
}
