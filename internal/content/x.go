package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode"
)

var xAPIBase = "https://api.fxtwitter.com"

// XStatusURL recognizes public X / Twitter status URLs and returns the handle
// (may be empty for /i/web/status/<id>) and numeric status ID.
func XStatusURL(raw string) (screenName, id string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	switch strings.ToLower(u.Hostname()) {
	case "x.com", "www.x.com", "mobile.x.com", "twitter.com", "www.twitter.com", "mobile.twitter.com":
	default:
		return "", "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 4 && parts[0] == "i" && parts[1] == "web" && (parts[2] == "status" || parts[2] == "statuses") && allDigits(parts[3]) {
		return "", parts[3], true
	}
	if len(parts) >= 3 && (parts[1] == "status" || parts[1] == "statuses") && allDigits(parts[2]) {
		return parts[0], parts[2], true
	}
	return "", "", false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) || r > 127 {
			return false
		}
	}
	return true
}

type fxTwitterResponse struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Tweet   *fxTweetData `json:"tweet"`
}

type fxTweetData struct {
	URL       string `json:"url"`
	ID        string `json:"id"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
	Author    struct {
		Name       string `json:"name"`
		ScreenName string `json:"screen_name"`
	} `json:"author"`
	RawText *struct {
		Facets []struct {
			Type        string `json:"type"`
			Replacement string `json:"replacement"`
		} `json:"facets"`
	} `json:"raw_text"`
	Article *struct {
		Title       string `json:"title"`
		PreviewText string `json:"preview_text"`
		Content     *struct {
			Blocks []struct {
				Text string `json:"text"`
			} `json:"blocks"`
		} `json:"content"`
	} `json:"article"`
	Quote *fxTweetData `json:"quote"`
}

// FetchXPost fetches the full text of a public X / Twitter status (including
// long Note Tweets and X Articles) via FxTwitter's public JSON endpoint using
// the provided SSRF-protected HTTP client.
func FetchXPost(ctx context.Context, client *http.Client, raw string) (Document, error) {
	screenName, id, ok := XStatusURL(raw)
	if !ok {
		return Document{}, errors.New("not an X status URL")
	}
	normalized, err := NormalizeURL(raw)
	if err != nil {
		return Document{}, err
	}
	endpoint := strings.TrimRight(xAPIBase, "/")
	if screenName == "" {
		endpoint += "/i/status/" + url.PathEscape(id)
	} else {
		endpoint += "/" + url.PathEscape(screenName) + "/status/" + url.PathEscape(id)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Document{}, err
	}
	req.Header.Set("User-Agent", "ShioriBookmark/1.0 (article summary)")
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return Document{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return Document{}, fmt.Errorf("X post API returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 2*1024*1024+1))
	if err != nil {
		return Document{}, err
	}
	if len(data) > 2*1024*1024 {
		return Document{}, errors.New("X post response too large")
	}
	var payload fxTwitterResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return Document{}, fmt.Errorf("decode X post response: %w", err)
	}
	if payload.Code != 200 || payload.Tweet == nil {
		return Document{}, fmt.Errorf("X post unavailable (code %d)", payload.Code)
	}
	return buildXDocument(normalized, payload.Tweet)
}

func buildXDocument(fallbackURL string, t *fxTweetData) (Document, error) {
	canonicalURL := fallbackURL
	if t.URL != "" {
		if norm, err := NormalizeURL(t.URL); err == nil {
			canonicalURL = norm
		}
	}
	var body strings.Builder
	author := formatXAuthor(t.Author.Name, t.Author.ScreenName)
	if author != "" {
		fmt.Fprintf(&body, "投稿者: %s\n", author)
	}
	if t.CreatedAt != "" {
		fmt.Fprintf(&body, "投稿日時: %s\n", t.CreatedAt)
	}
	if text := strings.TrimSpace(t.Text); text != "" {
		if body.Len() > 0 {
			body.WriteByte('\n')
		}
		body.WriteString(text)
	}
	title := ""
	if t.Article != nil {
		if at := strings.TrimSpace(t.Article.Title); at != "" {
			title = at
			fmt.Fprintf(&body, "\n\n【X記事】%s", at)
		}
		var blocks []string
		if t.Article.Content != nil {
			for _, b := range t.Article.Content.Blocks {
				if line := strings.TrimSpace(b.Text); line != "" {
					blocks = append(blocks, line)
				}
			}
		}
		if len(blocks) > 0 {
			body.WriteString("\n\n")
			body.WriteString(strings.Join(blocks, "\n\n"))
		} else if p := strings.TrimSpace(t.Article.PreviewText); p != "" {
			body.WriteString("\n\n")
			body.WriteString(p)
		}
	}
	if t.Quote != nil {
		if qt := strings.TrimSpace(t.Quote.Text); qt != "" {
			qAuthor := formatXAuthor(t.Quote.Author.Name, t.Quote.Author.ScreenName)
			body.WriteString("\n\n【引用ポスト】")
			if qAuthor != "" {
				fmt.Fprintf(&body, "%s\n", qAuthor)
			}
			body.WriteString(qt)
		}
	}
	contentText := strings.TrimSpace(body.String())
	if contentText == "" {
		return Document{}, errors.New("X post has no text content")
	}
	if title == "" {
		if author != "" {
			title = author + "のポスト"
		} else {
			title = "Xのポスト"
		}
	}
	var links []Link
	seen := map[string]bool{}
	if t.RawText != nil {
		for _, f := range t.RawText.Facets {
			if f.Type != "url" || f.Replacement == "" {
				continue
			}
			norm, err := NormalizeURL(f.Replacement)
			if err != nil || seen[norm] {
				continue
			}
			if _, _, isX := XStatusURL(norm); isX {
				continue
			}
			seen[norm] = true
			links = append(links, Link{URL: norm, Text: f.Replacement, Score: 5})
			if len(links) >= 5 {
				break
			}
		}
	}
	return Document{
		URL:         canonicalURL,
		Title:       truncate(title, 240),
		Text:        truncate(contentText, 24000),
		Links:       links,
		ContentType: "text/plain; charset=utf-8",
	}, nil
}

func formatXAuthor(name, screenName string) string {
	name = strings.TrimSpace(name)
	screenName = strings.TrimSpace(screenName)
	switch {
	case name != "" && screenName != "":
		return fmt.Sprintf("%s (@%s)", name, screenName)
	case name != "":
		return name
	case screenName != "":
		return "@" + screenName
	default:
		return ""
	}
}
