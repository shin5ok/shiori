package content

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// TestXAnalyzer_FallbackProperties は SelectFallbackXReplies の上限・重複なし・他者除外不変条件を検証する。
func TestXAnalyzer_FallbackProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		candGen := rapid.Custom(func(t *rapid.T) XReplyCandidate {
			return XReplyCandidate{
				ID:           rapid.StringOfN(rapid.RuneFrom([]rune("0123456789")), 1, 10, -1).Draw(t, "id"),
				Author:       rapid.StringN(0, 20, -1).Draw(t, "author"),
				Text:         rapid.StringN(0, 120, -1).Draw(t, "text"),
				IsSameAuthor: rapid.Bool().Draw(t, "sameAuthor"),
				Kind:         rapid.SampledFrom([]string{"self_thread", "reply", "quote", ""}).Draw(t, "kind"),
			}
		})
		candidates := rapid.SliceOfN(candGen, 0, 40).Draw(t, "candidates")
		limit := rapid.IntRange(-5, 20).Draw(t, "limit")

		got := SelectFallbackXReplies(candidates, limit)
		if limit <= 0 {
			if len(got) != 0 {
				t.Fatalf("limit=%d returned %v, want empty", limit, got)
			}
			return
		}
		maxAllowed := min(limit, maxXContextLimit)
		if len(got) > maxAllowed {
			t.Fatalf("returned %d indices (> %d) for limit=%d", len(got), maxAllowed, limit)
		}
		seen := make(map[int]bool, len(got))
		for _, idx := range got {
			if idx < 0 || idx >= len(candidates) {
				t.Fatalf("index %d out of range [0,%d)", idx, len(candidates))
			}
			if seen[idx] {
				t.Fatalf("duplicate index %d in %v", idx, got)
			}
			seen[idx] = true
			if !candidates[idx].IsSameAuthor {
				t.Fatalf("selected non-author candidate at index %d: %+v", idx, candidates[idx])
			}
		}
	})
}

// TestXContext_DocumentAndSourceURLProperties は文書組み立てと参照 URL 抽出の上限・重複排除を検証する。
func TestXContext_DocumentAndSourceURLProperties(t *testing.T) {
	idGen := rapid.SampledFrom([]string{"1", "2", "3", "4", "5", "6"})
	linkGen := rapid.Custom(func(t *rapid.T) Link {
		u := rapid.SampledFrom([]string{
			"https://example.com/a",
			"https://example.com/b",
			"https://example.com/c",
			"https://example.com/d",
			"https://example.com/e",
			"https://example.com/f",
			"https://example.com/g",
			"https://x.com/other/status/99",
			"http://127.0.0.1/secret",
			"not-a-url",
		}).Draw(t, "linkURL")
		return Link{URL: u, Text: rapid.StringN(0, 20, -1).Draw(t, "linkText"), Score: 5}
	})
	itemGen := func(kind string) *rapid.Generator[XPostItem] {
		return rapid.Custom(func(t *rapid.T) XPostItem {
			id := idGen.Draw(t, "id")
			text := rapid.StringN(0, 4000, -1).Draw(t, "text")
			if rapid.Bool().Draw(t, "withArticle") {
				text = xArticleHeadingPrefix + rapid.StringN(1, 300, -1).Draw(t, "articleTitle") + "\n\n" + text
			}
			return XPostItem{
				ID:           id,
				URL:          "https://x.com/u" + id + "/status/" + id,
				AuthorName:   rapid.StringN(0, 30, -1).Draw(t, "authorName"),
				AuthorHandle: rapid.SampledFrom([]string{"", "alice", "bob", "../bad"}).Draw(t, "handle"),
				Text:         text,
				Kind:         kind,
				Links:        rapid.SliceOfN(linkGen, 0, 4).Draw(t, "links"),
			}
		})
	}
	rapid.Check(t, func(t *rapid.T) {
		ctxData := XPostContext{
			Root:            itemGen("root").Draw(t, "root"),
			Quotes:          rapid.SliceOfN(itemGen("quote"), 0, 5).Draw(t, "quotes"),
			Parents:         rapid.SliceOfN(itemGen("parent"), 0, 5).Draw(t, "parents"),
			SelfThread:      rapid.SliceOfN(itemGen("self_thread"), 0, 5).Draw(t, "selfThread"),
			ReplyCandidates: rapid.SliceOfN(itemGen("reply"), 0, 5).Draw(t, "replyCandidates"),
			Links:           rapid.SliceOfN(linkGen, 0, 8).Draw(t, "topLinks"),
		}
		selected := rapid.SliceOfN(itemGen("reply"), 0, 6).Draw(t, "selected")

		doc := BuildXDocument(ctxData, selected)
		if n := utf8.RuneCountInString(doc.Text); n > maxXContextDocumentRunes {
			t.Fatalf("doc.Text has %d runes (> %d)", n, maxXContextDocumentRunes)
		}
		if n := utf8.RuneCountInString(doc.Title); n > 240 {
			t.Fatalf("doc.Title has %d runes (> 240)", n)
		}
		if len(doc.Links) > maxXContextLinks {
			t.Fatalf("doc.Links has %d links (> %d)", len(doc.Links), maxXContextLinks)
		}
		seenLinks := make(map[string]bool, len(doc.Links))
		for _, l := range doc.Links {
			if _, _, isX := XStatusURL(l.URL); isX {
				t.Fatalf("doc.Links must exclude X URL: %q", l.URL)
			}
			norm, err := NormalizeURL(l.URL)
			if err != nil {
				t.Fatalf("doc.Links contains invalid URL %q: %v", l.URL, err)
			}
			if seenLinks[norm] {
				t.Fatalf("doc.Links contains duplicate URL %q", norm)
			}
			seenLinks[norm] = true
		}

		urls := XContextSourceURLs(ctxData, selected)
		seenURLs := make(map[string]bool, len(urls))
		for _, u := range urls {
			if seenURLs[u] {
				t.Fatalf("XContextSourceURLs returned duplicate URL %q", u)
			}
			seenURLs[u] = true
		}
		if ctxData.Root.URL != "" && (len(urls) == 0 || urls[0] != ctxData.Root.URL) {
			t.Fatalf("expected root URL %q first, got %v", ctxData.Root.URL, urls)
		}
	})
}

type xPropRoundTripFunc func(*http.Request) (*http.Response, error)

func (f xPropRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestXContext_GraphTerminationAndBoundsProperty は循環引用・自己返信・不正 ID を含む
// ランダムな投稿グラフで FetchXContext が必ず有限終了し上限・重複排除・SSRF 制約を守ることを検証する。
func TestXContext_GraphTerminationAndBoundsProperty(t *testing.T) {
	prev := xAPIBase
	xAPIBase = "https://fx.test"
	defer func() { xAPIBase = prev }()

	rapid.Check(t, func(t *rapid.T) {
		nodeCount := rapid.IntRange(2, 8).Draw(t, "nodeCount")
		nodes := make(map[string]fxExtTweet, nodeCount)
		for i := 1; i <= nodeCount; i++ {
			id := strconv.Itoa(i)
			handle := rapid.SampledFrom([]string{"author", "other"}).Draw(t, "handle"+id)
			if i == 1 {
				handle = "author"
			}
			tw := fxExtTweet{
				ID:   id,
				URL:  "https://x.com/" + handle + "/status/" + id,
				Text: fmt.Sprintf("post %s body text", id),
			}
			tw.Author.Name = handle
			tw.Author.ScreenName = handle
			// 循環や不正 ID を意図的に混在させる
			replyTarget := rapid.IntRange(0, nodeCount+2).Draw(t, "reply"+id)
			switch {
			case replyTarget == nodeCount+1:
				tw.ReplyingToStatus = "../admin"
			case replyTarget == nodeCount+2:
				tw.ReplyingToStatus = "123?evil=1"
			case replyTarget >= 1:
				tw.ReplyingToStatus = strconv.Itoa(replyTarget)
			}
			quoteTarget := rapid.IntRange(0, nodeCount).Draw(t, "quote"+id)
			if quoteTarget >= 1 {
				qid := strconv.Itoa(quoteTarget)
				// スタブ引用または本文付き引用をランダム生成
				tw.Quote = &fxExtTweet{ID: qid, URL: "https://x.com/author/status/" + qid}
				if rapid.Bool().Draw(t, "inlineQuoteText"+id) {
					tw.Quote.Text = "inline quote " + qid
					tw.Quote.Author.ScreenName = "author"
				}
			}
			nodes[id] = tw
		}
		threadIDs := rapid.SliceOfN(rapid.IntRange(1, nodeCount), 0, 10).Draw(t, "threadIDs")
		convIDs := rapid.SliceOfN(rapid.IntRange(1, nodeCount), 0, 10).Draw(t, "convIDs")

		opts := XContextOptions{
			MaxQuoteDepth:       rapid.IntRange(-1, 5).Draw(t, "maxQuote"),
			MaxParentDepth:      rapid.IntRange(-1, 5).Draw(t, "maxParent"),
			MaxThreadPosts:      rapid.IntRange(-1, 5).Draw(t, "maxThread"),
			MaxReplyCandidates:  rapid.IntRange(-1, 5).Draw(t, "maxReplies"),
			IncludeConversation: rapid.Bool().Draw(t, "includeConv"),
		}

		var mu sync.Mutex
		reqCount := 0
		client := &http.Client{
			Transport: xPropRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				mu.Lock()
				reqCount++
				n := reqCount
				mu.Unlock()
				if n > 200 {
					t.Fatalf("FetchXContext exceeded request bound (%d requests)", n)
				}
				if r.URL.Host != "fx.test" {
					t.Fatalf("unexpected outgoing host: %s", r.URL.Host)
				}
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				var body any
				switch {
				case len(parts) == 3 && parts[0] == "2" && parts[1] == "thread":
					if !allDigits(parts[2]) {
						t.Fatalf("non-numeric ID requested on /2/thread: %q", r.URL.Path)
					}
					thread := make([]fxExtTweet, 0, len(threadIDs))
					for _, tid := range threadIDs {
						thread = append(thread, nodes[strconv.Itoa(tid)])
					}
					body = fxExtThreadResponse{Code: 200, Thread: thread}
				case len(parts) == 3 && parts[0] == "2" && parts[1] == "conversation":
					if !allDigits(parts[2]) {
						t.Fatalf("non-numeric ID requested on /2/conversation: %q", r.URL.Path)
					}
					replies := make([]fxExtTweet, 0, len(convIDs))
					for _, cid := range convIDs {
						replies = append(replies, nodes[strconv.Itoa(cid)])
					}
					body = fxExtThreadResponse{Code: 200, Replies: replies}
				case len(parts) == 3 && parts[1] == "status":
					if !allDigits(parts[2]) {
						t.Fatalf("non-numeric status ID requested: %q", r.URL.Path)
					}
					tw, ok := nodes[parts[2]]
					if !ok {
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}
					body = fxExtStatusResponse{Code: 200, Tweet: &tw}
				default:
					t.Fatalf("unexpected path requested: %q", r.URL.Path)
				}
				b, _ := json.Marshal(body)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(b)),
					Request:    r,
				}, nil
			}),
		}

		res, err := FetchXContext(context.Background(), client, "https://x.com/author/status/1", opts)
		if err != nil {
			t.Fatalf("FetchXContext failed on valid root: %v", err)
		}
		norm := normalizeXContextOptions(opts)
		if len(res.Parents) > norm.MaxParentDepth {
			t.Fatalf("Parents len=%d > MaxParentDepth=%d", len(res.Parents), norm.MaxParentDepth)
		}
		if len(res.SelfThread) > norm.MaxThreadPosts {
			t.Fatalf("SelfThread len=%d > MaxThreadPosts=%d", len(res.SelfThread), norm.MaxThreadPosts)
		}
		if len(res.ReplyCandidates) > norm.MaxReplyCandidates {
			t.Fatalf("ReplyCandidates len=%d > MaxReplyCandidates=%d", len(res.ReplyCandidates), norm.MaxReplyCandidates)
		}
		for _, q := range res.Quotes {
			if q.Depth > norm.MaxQuoteDepth {
				t.Fatalf("quote depth=%d > MaxQuoteDepth=%d", q.Depth, norm.MaxQuoteDepth)
			}
		}
		if len(res.Links) > maxXContextLinks {
			t.Fatalf("Links len=%d > %d", len(res.Links), maxXContextLinks)
		}
		// 役割をまたいで同じ ID が重複しないこと（循環防止）
		seenIDs := map[string]bool{res.Root.ID: true}
		for _, group := range [][]XPostItem{res.Quotes, res.Parents, res.SelfThread, res.ReplyCandidates} {
			for _, item := range group {
				if item.ID == "" {
					continue
				}
				if seenIDs[item.ID] {
					t.Fatalf("duplicate post ID %q across context groups", item.ID)
				}
				seenIDs[item.ID] = true
			}
		}
	})
}
