package content

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// setTestXAPIBase はテスト中のみ FxTwitter API のベース URL をローカルサーバーへ向ける。
func setTestXAPIBase(t *testing.T, baseURL string) {
	t.Helper()
	prev := xAPIBase
	xAPIBase = baseURL
	t.Cleanup(func() { xAPIBase = prev })
}

// writeJSON はテストサーバーの JSON レスポンスを書き出す。
func writeJSON(t *testing.T, w http.ResponseWriter, status int, payload any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Errorf("encode JSON response: %v", err)
	}
}

// makeTweetMap は FxTwitter 互換のツイート JSON マップを生成する。
func makeTweetMap(id, screenName, name, text string) map[string]any {
	return map[string]any{
		"id":         id,
		"url":        fmt.Sprintf("https://x.com/%s/status/%s", screenName, id),
		"text":       text,
		"created_at": "Mon Dec 21 13:22:48 +0000 2026",
		"author": map[string]any{
			"name":        name,
			"screen_name": screenName,
		},
	}
}

// makeExternalFacets は外部リンク facets を構築する。
func makeExternalFacets(urls ...string) map[string]any {
	facets := make([]map[string]any, 0, len(urls))
	for _, u := range urls {
		facets = append(facets, map[string]any{
			"type":        "url",
			"replacement": u,
		})
	}
	return map[string]any{"facets": facets}
}

// statusIDFromPath は /{user}/status/{id} または /i/status/{id} から ID を取り出す。
func statusIDFromPath(path string) (string, bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 3 && parts[1] == "status" {
		return parts[2], true
	}
	return "", false
}

// TestXContext_R01_QuoteChainIncludesTextArticleLinksAndNestedQuotes は多段引用・本文省略引用の補完・引用内 X 記事・外部リンク収集を検証する。
func TestXContext_R01_QuoteChainIncludesTextArticleLinksAndNestedQuotes(t *testing.T) {
	root := makeTweetMap("100", "alice", "Alice", "これすごい、後で読む")
	// 本文が省略され ID のみ残っている引用スタブを想定する。
	root["quote"] = map[string]any{
		"id":     "200",
		"author": map[string]any{"name": "Bob", "screen_name": "bob"},
	}

	quote200 := makeTweetMap("200", "bob", "Bob", "ボブの解説ポスト")
	quote200["article"] = map[string]any{
		"title": "ボブのX記事タイトル",
		"content": map[string]any{
			"blocks": []map[string]any{
				{"text": "X記事本文の重要ポイント"},
			},
		},
	}
	quote200["raw_text"] = makeExternalFacets("https://example.com/bob-doc")

	quote300 := makeTweetMap("300", "carol", "Carol", "キャロルの2段目引用本文")
	quote300["raw_text"] = makeExternalFacets("https://example.com/carol-paper")
	quote200["quote"] = quote300

	tweets := map[string]map[string]any{
		"100": root,
		"200": quote200,
		"300": quote300,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := statusIDFromPath(r.URL.Path); ok {
			if tw, exists := tweets[id]; exists {
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": tw})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/100", XContextOptions{})
	if err != nil {
		t.Fatalf("FetchXContext unexpected error: %v", err)
	}
	if ctxData.Root.ID != "100" {
		t.Fatalf("Root.ID = %q, want %q", ctxData.Root.ID, "100")
	}

	var gotQuote200, gotQuote300 *XPostItem
	for i := range ctxData.Quotes {
		switch ctxData.Quotes[i].ID {
		case "200":
			gotQuote200 = &ctxData.Quotes[i]
		case "300":
			gotQuote300 = &ctxData.Quotes[i]
		}
	}
	if gotQuote200 == nil {
		t.Fatalf("missing quote 200 in %+v", ctxData.Quotes)
	}
	if !strings.Contains(gotQuote200.Text, "ボブの解説ポスト") ||
		!strings.Contains(gotQuote200.Text, "ボブのX記事タイトル") ||
		!strings.Contains(gotQuote200.Text, "X記事本文の重要ポイント") {
		t.Fatalf("quote 200 missing text or article content: %q", gotQuote200.Text)
	}
	if gotQuote300 == nil {
		t.Fatalf("missing nested quote 300 in %+v", ctxData.Quotes)
	}
	if !strings.Contains(gotQuote300.Text, "キャロルの2段目引用本文") {
		t.Fatalf("quote 300 missing text: %q", gotQuote300.Text)
	}

	linkSet := map[string]bool{}
	for _, l := range ctxData.Links {
		linkSet[l.URL] = true
	}
	for _, want := range []string{"https://example.com/bob-doc", "https://example.com/carol-paper"} {
		if !linkSet[want] {
			t.Fatalf("missing external link %q in %+v", want, ctxData.Links)
		}
	}

	// 元投稿に X 記事がない場合、引用先の X 記事タイトルを仮タイトルに採用する（3A 決定）。
	doc := BuildXDocument(ctxData, nil)
	if doc.Title != "ボブのX記事タイトル" {
		t.Fatalf("doc.Title = %q, want %q", doc.Title, "ボブのX記事タイトル")
	}
	for _, want := range []string{"これすごい、後で読む", "X記事本文の重要ポイント", "キャロルの2段目引用本文"} {
		if !strings.Contains(doc.Text, want) {
			t.Fatalf("doc.Text missing %q", want)
		}
	}
}

// TestXContext_R02_ParentChainCollectedChronologically は返信元チェーンが古い順（祖父母→親→子）で収集・出力されることを検証する。
func TestXContext_R02_ParentChainCollectedChronologically(t *testing.T) {
	grandparent := makeTweetMap("101", "alice", "Alice", "祖父母の投稿")
	parent := makeTweetMap("102", "bob", "Bob", "親の投稿")
	parent["replying_to"] = "alice"
	parent["replying_to_status"] = "101"
	child := makeTweetMap("103", "carol", "Carol", "子の投稿")
	child["replying_to"] = "bob"
	child["replying_to_status"] = "102"

	tweets := map[string]map[string]any{
		"101": grandparent,
		"102": parent,
		"103": child,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := statusIDFromPath(r.URL.Path); ok {
			if tw, exists := tweets[id]; exists {
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": tw})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/carol/status/103", XContextOptions{})
	if err != nil {
		t.Fatalf("FetchXContext unexpected error: %v", err)
	}
	if len(ctxData.Parents) != 2 {
		t.Fatalf("len(Parents) = %d, want 2 (%+v)", len(ctxData.Parents), ctxData.Parents)
	}
	if ctxData.Parents[0].ID != "101" || ctxData.Parents[1].ID != "102" {
		t.Fatalf("Parents order = [%s, %s], want [101, 102]", ctxData.Parents[0].ID, ctxData.Parents[1].ID)
	}
	if ctxData.Parents[0].Kind != "parent" || ctxData.Parents[1].Kind != "parent" {
		t.Fatalf("unexpected Parent kinds: %q, %q", ctxData.Parents[0].Kind, ctxData.Parents[1].Kind)
	}

	doc := BuildXDocument(ctxData, nil)
	idxGrand := strings.Index(doc.Text, "祖父母の投稿")
	idxParent := strings.Index(doc.Text, "親の投稿")
	idxChild := strings.Index(doc.Text, "子の投稿")
	if idxGrand < 0 || idxParent < 0 || idxChild < 0 {
		t.Fatalf("doc.Text missing chain entries: %q", doc.Text)
	}
	if !(idxGrand < idxParent && idxParent < idxChild) {
		t.Fatalf("unexpected order in doc.Text: grand=%d parent=%d child=%d", idxGrand, idxParent, idxChild)
	}
}

// TestXContext_R03_SelfThreadCollectedChronologically は /2/thread/{id} 優先取得と失敗時のフォールバックを検証する。
func TestXContext_R03_SelfThreadCollectedChronologically(t *testing.T) {
	t.Run("collects author self-thread chronologically from /2/thread", func(t *testing.T) {
		p1 := makeTweetMap("201", "author_a", "Author A", "スレッド1件目")
		p2 := makeTweetMap("202", "author_a", "Author A", "スレッド2件目")
		p2["replying_to"] = "author_a"
		p2["replying_to_status"] = "201"
		p3 := makeTweetMap("203", "author_a", "Author A", "スレッド3件目")
		p3["replying_to"] = "author_a"
		p3["replying_to_status"] = "202"
		otherReply := makeTweetMap("299", "other", "Other", "他者の返信")
		otherReply["replying_to"] = "author_a"
		otherReply["replying_to_status"] = "201"

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/author_a/status/201", "/i/status/201":
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": p1})
			case "/2/thread/201":
				writeJSON(t, w, http.StatusOK, map[string]any{
					"code":    200,
					"message": "OK",
					"status":  p1,
					"thread":  []map[string]any{p1, p2, p3, otherReply},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		setTestXAPIBase(t, srv.URL)

		ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/author_a/status/201", XContextOptions{})
		if err != nil {
			t.Fatalf("FetchXContext unexpected error: %v", err)
		}
		if len(ctxData.SelfThread) != 2 {
			t.Fatalf("len(SelfThread) = %d, want 2 (%+v)", len(ctxData.SelfThread), ctxData.SelfThread)
		}
		if ctxData.SelfThread[0].ID != "202" || ctxData.SelfThread[1].ID != "203" {
			t.Fatalf("SelfThread order = [%s, %s], want [202, 203]", ctxData.SelfThread[0].ID, ctxData.SelfThread[1].ID)
		}
		if ctxData.SelfThread[0].Kind != "self_thread" || ctxData.SelfThread[1].Kind != "self_thread" {
			t.Fatalf("unexpected SelfThread kinds: %q, %q", ctxData.SelfThread[0].Kind, ctxData.SelfThread[1].Kind)
		}

		doc := BuildXDocument(ctxData, nil)
		if !strings.Contains(doc.Text, "【投稿者の続き】") {
			t.Fatalf("doc.Text missing self-thread heading: %q", doc.Text)
		}
		i1 := strings.Index(doc.Text, "スレッド1件目")
		i2 := strings.Index(doc.Text, "スレッド2件目")
		i3 := strings.Index(doc.Text, "スレッド3件目")
		if !(i1 >= 0 && i1 < i2 && i2 < i3) {
			t.Fatalf("unexpected thread order in doc.Text: i1=%d i2=%d i3=%d", i1, i2, i3)
		}
	})

	t.Run("falls back to replying_to_status when /2/thread is unavailable", func(t *testing.T) {
		p1 := makeTweetMap("211", "author_b", "Author B", "フォールバック親投稿")
		p2 := makeTweetMap("212", "author_b", "Author B", "フォールバック子投稿")
		p2["replying_to"] = "author_b"
		p2["replying_to_status"] = "211"

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/author_b/status/212", "/i/status/212":
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": p2})
			case "/author_b/status/211", "/i/status/211":
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": p1})
			case "/2/thread/212":
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		setTestXAPIBase(t, srv.URL)

		ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/author_b/status/212", XContextOptions{})
		if err != nil {
			t.Fatalf("FetchXContext unexpected error on fallback: %v", err)
		}
		if ctxData.Root.ID != "212" {
			t.Fatalf("Root.ID = %q, want %q", ctxData.Root.ID, "212")
		}
		if len(ctxData.Parents) != 1 || ctxData.Parents[0].ID != "211" {
			t.Fatalf("Parents = %+v, want [211]", ctxData.Parents)
		}
	})
}

// TestXContext_R04_BuildXDocumentAndSourceURLs は役割見出し・重複排除 URL・文字数上限・リンク上限・タイトル既定値を検証する。
func TestXContext_R04_BuildXDocumentAndSourceURLs(t *testing.T) {
	ctxData := XPostContext{
		Root: XPostItem{
			ID:           "10",
			URL:          "https://x.com/alice/status/10",
			AuthorName:   "Alice",
			AuthorHandle: "alice",
			Text:         "元投稿本文 " + strings.Repeat("あ", 25000),
			Kind:         "root",
		},
		Parents: []XPostItem{
			{
				ID:           "9",
				URL:          "https://x.com/bob/status/9",
				AuthorName:   "Bob",
				AuthorHandle: "bob",
				Text:         "親投稿本文",
				Kind:         "parent",
			},
		},
		Quotes: []XPostItem{
			{
				ID:           "8",
				URL:          "https://x.com/carol/status/8",
				AuthorName:   "Carol",
				AuthorHandle: "carol",
				Text:         "引用投稿本文",
				Kind:         "quote",
				Depth:        1,
			},
		},
		SelfThread: []XPostItem{
			{
				ID:           "11",
				URL:          "https://x.com/alice/status/11",
				AuthorName:   "Alice",
				AuthorHandle: "alice",
				Text:         "続き投稿本文",
				Kind:         "self_thread",
			},
		},
		Links: []Link{
			{URL: "https://example.com/1"},
			{URL: "https://example.com/1"},
			{URL: "https://x.com/ignored/status/999"},
			{URL: "https://example.com/2"},
			{URL: "https://example.com/3"},
			{URL: "https://example.com/4"},
			{URL: "https://example.com/5"},
			{URL: "https://example.com/6"},
		},
	}
	selected := []XPostItem{
		{
			ID:           "12",
			URL:          "https://x.com/dave/status/12",
			AuthorName:   "Dave",
			AuthorHandle: "dave",
			Text:         "採用された関連返信",
			Kind:         "reply",
		},
		// 元投稿と重複する URL が紛れても重複排除される。
		{
			ID:   "10",
			URL:  "https://x.com/alice/status/10",
			Text: "重複元投稿",
			Kind: "reply",
		},
	}

	shortCtx := ctxData
	shortCtx.Root.Text = "元投稿本文"
	doc := BuildXDocument(shortCtx, selected[:1])
	for _, heading := range []string{"【返信元】", "【元投稿】", "【引用ポスト】", "【投稿者の続き】", "【関連返信】"} {
		if !strings.Contains(doc.Text, heading) {
			t.Fatalf("doc.Text missing heading %q: %q", heading, doc.Text)
		}
	}
	if !strings.Contains(doc.Text, "採用された関連返信") {
		t.Fatalf("doc.Text missing selected reply: %q", doc.Text)
	}
	if !strings.Contains(doc.Title, "Alice") {
		t.Fatalf("doc.Title = %q, want author name Alice", doc.Title)
	}
	if len(doc.Links) > 5 {
		t.Fatalf("len(doc.Links) = %d, want <= 5", len(doc.Links))
	}
	seenLinks := map[string]bool{}
	for _, l := range doc.Links {
		if _, _, isX := XStatusURL(l.URL); isX {
			t.Fatalf("doc.Links should exclude X status URL: %q", l.URL)
		}
		if seenLinks[l.URL] {
			t.Fatalf("duplicate link in doc.Links: %q", l.URL)
		}
		seenLinks[l.URL] = true
	}

	longDoc := BuildXDocument(ctxData, selected[:1])
	if utf8.RuneCountInString(longDoc.Text) > 24000 {
		t.Fatalf("longDoc.Text rune count = %d, want <= 24000", utf8.RuneCountInString(longDoc.Text))
	}

	urls := XContextSourceURLs(shortCtx, selected)
	if len(urls) == 0 || urls[0] != shortCtx.Root.URL {
		t.Fatalf("urls = %v, want root URL %q first", urls, shortCtx.Root.URL)
	}
	seenURLs := map[string]bool{}
	for _, u := range urls {
		if seenURLs[u] {
			t.Fatalf("duplicate source URL: %q in %v", u, urls)
		}
		seenURLs[u] = true
	}
	for _, want := range []string{
		"https://x.com/alice/status/10",
		"https://x.com/bob/status/9",
		"https://x.com/carol/status/8",
		"https://x.com/alice/status/11",
		"https://x.com/dave/status/12",
	} {
		if !seenURLs[want] {
			t.Fatalf("missing source URL %q in %v", want, urls)
		}
	}

	noAuthorDoc := BuildXDocument(XPostContext{
		Root: XPostItem{ID: "1", URL: "https://x.com/i/status/1", Text: "匿名投稿", Kind: "root"},
	}, nil)
	if noAuthorDoc.Title != "Xのポスト" {
		t.Fatalf("noAuthorDoc.Title = %q, want %q", noAuthorDoc.Title, "Xのポスト")
	}
}

// TestXContext_I01_CircularReferencesAndDuplicatesAvoided は相互引用や重複レスポンスで無限ループや重複出力が起きないことを検証する。
func TestXContext_I01_CircularReferencesAndDuplicatesAvoided(t *testing.T) {
	twA := makeTweetMap("301", "user_a", "User A", "投稿A")
	twA["quote"] = map[string]any{"id": "302", "author": map[string]any{"name": "User B", "screen_name": "user_b"}}
	twB := makeTweetMap("302", "user_b", "User B", "投稿B")
	twB["quote"] = map[string]any{"id": "301", "author": map[string]any{"name": "User A", "screen_name": "user_a"}}
	twSelf := makeTweetMap("303", "user_a", "User A", "本人続き")
	twReply := makeTweetMap("304", "user_c", "User C", "重複返信")

	var mu sync.Mutex
	counts := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		total := 0
		for _, c := range counts {
			total += c
		}
		mu.Unlock()
		if total > 30 {
			w.WriteHeader(http.StatusLoopDetected)
			return
		}
		switch r.URL.Path {
		case "/user_a/status/301", "/i/status/301":
			writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": twA})
		case "/user_b/status/302", "/i/status/302":
			writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": twB})
		case "/2/thread/301":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"code":    200,
				"message": "OK",
				"status":  twA,
				"thread":  []map[string]any{twA, twSelf, twSelf},
			})
		case "/2/conversation/301":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"code":    200,
				"message": "OK",
				"status":  twA,
				"replies": []map[string]any{twA, twSelf, twReply, twReply},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/user_a/status/301", XContextOptions{
		IncludeConversation: true,
	})
	if err != nil {
		t.Fatalf("FetchXContext unexpected error: %v", err)
	}

	seen := map[string]string{ctxData.Root.ID: "root"}
	checkUnique := func(label string, items []XPostItem) {
		for _, it := range items {
			if prev, exists := seen[it.ID]; exists {
				t.Fatalf("duplicate ID %q found in %s (already in %s)", it.ID, label, prev)
			}
			seen[it.ID] = label
		}
	}
	checkUnique("Quotes", ctxData.Quotes)
	checkUnique("Parents", ctxData.Parents)
	checkUnique("SelfThread", ctxData.SelfThread)
	checkUnique("ReplyCandidates", ctxData.ReplyCandidates)

	mu.Lock()
	defer mu.Unlock()
	for path, c := range counts {
		if strings.Contains(path, "/status/") && c > 1 {
			t.Fatalf("status endpoint %q fetched %d times, want <= 1", path, c)
		}
	}
}

// TestXContext_I02_EnforcesDepthCountLinkAndLengthLimits は既定上限（引用深さ3・親5・スレッド20・返信候補30・リンク5・本文24,000）を厳守することを検証する。
func TestXContext_I02_EnforcesDepthCountLinkAndLengthLimits(t *testing.T) {
	tweets := map[string]map[string]any{}

	// 深さ 5 の引用チェーン（400 -> 401 -> 402 -> 403 -> 404 -> 405）と 10 件の外部リンク。
	for d := 0; d <= 5; d++ {
		id := fmt.Sprintf("40%d", d)
		tw := makeTweetMap(id, "q_user", "QUser", fmt.Sprintf("引用深さ%d", d))
		tw["raw_text"] = makeExternalFacets(
			fmt.Sprintf("https://example.com/link-%da", d),
			fmt.Sprintf("https://example.com/link-%db", d),
		)
		if d < 5 {
			tw["quote"] = map[string]any{
				"id":     fmt.Sprintf("40%d", d+1),
				"author": map[string]any{"name": "QUser", "screen_name": "q_user"},
			}
		}
		tweets[id] = tw
	}

	// 7 件の親チェーン（400 -> 411 -> 412 -> ... -> 417）。
	tweets["400"]["replying_to"] = "p_user"
	tweets["400"]["replying_to_status"] = "411"
	for p := 1; p <= 7; p++ {
		id := fmt.Sprintf("41%d", p)
		tw := makeTweetMap(id, "p_user", "PUser", fmt.Sprintf("親投稿%d", p))
		if p < 7 {
			tw["replying_to"] = "p_user"
			tw["replying_to_status"] = fmt.Sprintf("41%d", p+1)
		}
		tweets[id] = tw
	}

	// 25 件の投稿者本人続きスレッド。
	threadPosts := []map[string]any{tweets["400"]}
	for i := 1; i <= 25; i++ {
		id := fmt.Sprintf("45%02d", i)
		threadPosts = append(threadPosts, makeTweetMap(id, "q_user", "QUser", fmt.Sprintf("続き%d", i)))
	}

	// 40 件の他者返信候補。
	replies := make([]map[string]any, 0, 40)
	for i := 1; i <= 40; i++ {
		id := fmt.Sprintf("46%02d", i)
		replies = append(replies, makeTweetMap(id, fmt.Sprintf("r_%d", i), "ReplyUser", fmt.Sprintf("返信候補%d", i)))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/2/thread/400":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"code":    200,
				"message": "OK",
				"status":  tweets["400"],
				"thread":  threadPosts,
			})
			return
		case "/2/conversation/400":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"code":    200,
				"message": "OK",
				"status":  tweets["400"],
				"replies": replies,
			})
			return
		}
		if id, ok := statusIDFromPath(r.URL.Path); ok {
			if tw, exists := tweets[id]; exists {
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": tw})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	t.Run("default limits", func(t *testing.T) {
		ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/q_user/status/400", XContextOptions{
			IncludeConversation: true,
		})
		if err != nil {
			t.Fatalf("FetchXContext unexpected error: %v", err)
		}
		if len(ctxData.Quotes) > 3 {
			t.Fatalf("len(Quotes) = %d, want <= 3", len(ctxData.Quotes))
		}
		for _, q := range ctxData.Quotes {
			if q.Depth > 3 {
				t.Fatalf("quote %q Depth = %d, want <= 3", q.ID, q.Depth)
			}
		}
		if len(ctxData.Parents) > 5 {
			t.Fatalf("len(Parents) = %d, want <= 5", len(ctxData.Parents))
		}
		if len(ctxData.SelfThread) > 20 {
			t.Fatalf("len(SelfThread) = %d, want <= 20", len(ctxData.SelfThread))
		}
		if len(ctxData.ReplyCandidates) > 30 {
			t.Fatalf("len(ReplyCandidates) = %d, want <= 30", len(ctxData.ReplyCandidates))
		}
		if len(ctxData.Links) > 5 {
			t.Fatalf("len(Links) = %d, want <= 5", len(ctxData.Links))
		}
	})

	t.Run("explicit custom limits", func(t *testing.T) {
		ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/q_user/status/400", XContextOptions{
			MaxQuoteDepth:       1,
			MaxParentDepth:      2,
			MaxThreadPosts:      3,
			MaxReplyCandidates:  4,
			IncludeConversation: true,
		})
		if err != nil {
			t.Fatalf("FetchXContext unexpected error: %v", err)
		}
		if len(ctxData.Quotes) > 1 {
			t.Fatalf("len(Quotes) = %d, want <= 1", len(ctxData.Quotes))
		}
		if len(ctxData.Parents) > 2 {
			t.Fatalf("len(Parents) = %d, want <= 2", len(ctxData.Parents))
		}
		if len(ctxData.SelfThread) > 3 {
			t.Fatalf("len(SelfThread) = %d, want <= 3", len(ctxData.SelfThread))
		}
		if len(ctxData.ReplyCandidates) > 4 {
			t.Fatalf("len(ReplyCandidates) = %d, want <= 4", len(ctxData.ReplyCandidates))
		}
	})
}

// TestXContext_I03_DoesNotFetchExternalURLsOrNonNumericIDs は外部 URL の直接取得や不正 ID の API 呼び出しを行わないことを検証する。
func TestXContext_I03_DoesNotFetchExternalURLsOrNonNumericIDs(t *testing.T) {
	var externalHits atomic.Int32
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer extSrv.Close()

	root := makeTweetMap("600", "alice", "Alice", "外部リンク付き投稿")
	root["raw_text"] = makeExternalFacets(extSrv.URL + "/secret")
	root["replying_to_status"] = "../admin"
	root["quote"] = map[string]any{
		"id":     "12/../../secret",
		"url":    extSrv.URL + "/evil-quote",
		"author": map[string]any{"name": "Evil", "screen_name": "evil"},
	}

	var mu sync.Mutex
	var badPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawPath+r.URL.Path, "admin") ||
			strings.Contains(r.URL.RawPath+r.URL.Path, "secret") ||
			strings.Contains(r.URL.RawPath+r.URL.Path, "..") {
			mu.Lock()
			badPaths = append(badPaths, r.URL.RequestURI())
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/alice/status/600", "/i/status/600":
			writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": root})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/600", XContextOptions{})
	if err != nil {
		t.Fatalf("FetchXContext unexpected error: %v", err)
	}
	if ctxData.Root.ID != "600" {
		t.Fatalf("Root.ID = %q, want %q", ctxData.Root.ID, "600")
	}
	if externalHits.Load() != 0 {
		t.Fatalf("external server hit %d times, want 0", externalHits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(badPaths) != 0 {
		t.Fatalf("unexpected requests with invalid IDs: %v", badPaths)
	}
}

// TestXContext_I04_ExistingXStatusURLAndFetchXPostCompatibility は既存 x.go の公開関数の振る舞いが維持されていることを確認する。
func TestXContext_I04_ExistingXStatusURLAndFetchXPostCompatibility(t *testing.T) {
	user, id, ok := XStatusURL("https://x.com/alice/status/700?s=20")
	if !ok || user != "alice" || id != "700" {
		t.Fatalf("XStatusURL = (%q, %q, %t), want (alice, 700, true)", user, id, ok)
	}

	tw := makeTweetMap("700", "alice", "Alice", "既存互換ポスト本文")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/alice/status/700" {
			writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": tw})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	doc, err := FetchXPost(context.Background(), srv.Client(), "https://x.com/alice/status/700?s=20")
	if err != nil {
		t.Fatalf("FetchXPost unexpected error: %v", err)
	}
	if !strings.Contains(doc.Text, "既存互換ポスト本文") {
		t.Fatalf("FetchXPost doc.Text = %q, missing expected text", doc.Text)
	}
}

// TestXContext_E01_RootErrorsReturnError は元投稿取得が 404・500・JSON 破損・本文空の場合にエラーを返すことを検証する。
func TestXContext_E01_RootErrorsReturnError(t *testing.T) {
	tests := []struct {
		name    string
		handler func(w http.ResponseWriter)
	}{
		{
			name:    "HTTP 404",
			handler: func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) },
		},
		{
			name:    "HTTP 500",
			handler: func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) },
		},
		{
			name: "broken JSON",
			handler: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{bad json`))
			},
		},
		{
			name: "empty text",
			handler: func(w http.ResponseWriter) {
				tw := makeTweetMap("800", "alice", "Alice", "   ")
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": tw})
			},
		},
		{
			name: "API code 404 with null tweet",
			handler: func(w http.ResponseWriter) {
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 404, "message": "NOT_FOUND", "tweet": nil})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/alice/status/800" || r.URL.Path == "/i/status/800" {
					tc.handler(w)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			setTestXAPIBase(t, srv.URL)

			if _, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/800", XContextOptions{}); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

// TestXContext_E02_PartialAPIFailuresContinueBestEffort は追加取得が失敗しても元投稿を含めて正常返却することを検証する。
func TestXContext_E02_PartialAPIFailuresContinueBestEffort(t *testing.T) {
	root := makeTweetMap("500", "alice", "Alice", "元投稿本文は維持される")
	root["replying_to"] = "bob"
	root["replying_to_status"] = "499"
	root["quote"] = map[string]any{
		"id":     "501",
		"author": map[string]any{"name": "Carol", "screen_name": "carol"},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice/status/500", "/i/status/500":
			writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": root})
		case "/2/thread/500":
			w.WriteHeader(http.StatusInternalServerError)
		case "/2/conversation/500":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/bob/status/499", "/i/status/499":
			w.WriteHeader(http.StatusInternalServerError)
		case "/carol/status/501", "/i/status/501":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{broken`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/500", XContextOptions{
		IncludeConversation: true,
	})
	if err != nil {
		t.Fatalf("expected best-effort success, got error: %v", err)
	}
	if ctxData.Root.ID != "500" || !strings.Contains(ctxData.Root.Text, "元投稿本文は維持される") {
		t.Fatalf("unexpected Root: %+v", ctxData.Root)
	}
}

// TestXContext_E03_ResponseOver2MBRejectedOrSkipped は 2MB 超のレスポンスが安全に拒否・スキップされることを検証する。
func TestXContext_E03_ResponseOver2MBRejectedOrSkipped(t *testing.T) {
	oversized := strings.Repeat("a", 2*1024*1024+1)

	t.Run("root response over 2MB returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(oversized))
		}))
		defer srv.Close()
		setTestXAPIBase(t, srv.URL)

		if _, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/900", XContextOptions{}); err == nil {
			t.Fatal("expected error for oversized root response, got nil")
		}
	})

	t.Run("secondary response over 2MB is skipped", func(t *testing.T) {
		root := makeTweetMap("901", "alice", "Alice", "正常な元投稿")
		root["replying_to"] = "bob"
		root["replying_to_status"] = "902"

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/alice/status/901", "/i/status/901":
				writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": root})
			case "/2/thread/901", "/bob/status/902", "/i/status/902":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(oversized))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		setTestXAPIBase(t, srv.URL)

		ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/901", XContextOptions{})
		if err != nil {
			t.Fatalf("expected oversized secondary response to be skipped, got error: %v", err)
		}
		if ctxData.Root.ID != "901" {
			t.Fatalf("Root.ID = %q, want %q", ctxData.Root.ID, "901")
		}
		if len(ctxData.Parents) != 0 {
			t.Fatalf("expected oversized parent to be skipped, got %+v", ctxData.Parents)
		}
	})
}

// TestXContext_E04_NonXURLFailsWithoutHTTPRequest は X 以外の URL や不正ステータス URL が通信せずにエラーとなることを検証する。
func TestXContext_E04_NonXURLFailsWithoutHTTPRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	setTestXAPIBase(t, srv.URL)

	inputs := []string{
		"https://example.com/status/123",
		"https://x.com/home",
		"https://x.com/alice/status/not-a-number",
	}
	for _, raw := range inputs {
		if _, err := FetchXContext(context.Background(), srv.Client(), raw, XContextOptions{}); err == nil {
			t.Fatalf("expected error for %q, got nil", raw)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("server hit %d times, want 0", hits.Load())
	}
}

// TestXContext_E05_NonNumericReplyToStatusRejected は数字以外の replying_to_status を弾き API 呼び出しを行わないことを検証する。
func TestXContext_E05_NonNumericReplyToStatusRejected(t *testing.T) {
	invalidIDs := []string{
		"../admin",
		"123/extra",
		"abc",
		"123?foo=bar",
		"123#frag",
	}
	for _, badID := range invalidIDs {
		t.Run(badID, func(t *testing.T) {
			root := makeTweetMap("950", "alice", "Alice", "不正な返信先IDテスト")
			root["replying_to"] = "bob"
			root["replying_to_status"] = badID

			var mu sync.Mutex
			var requested []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requested = append(requested, r.URL.RequestURI())
				mu.Unlock()
				switch r.URL.Path {
				case "/alice/status/950", "/i/status/950":
					writeJSON(t, w, http.StatusOK, map[string]any{"code": 200, "message": "OK", "tweet": root})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			setTestXAPIBase(t, srv.URL)

			ctxData, err := FetchXContext(context.Background(), srv.Client(), "https://x.com/alice/status/950", XContextOptions{})
			if err != nil {
				t.Fatalf("FetchXContext unexpected error: %v", err)
			}
			if len(ctxData.Parents) != 0 {
				t.Fatalf("expected 0 parents for invalid ID %q, got %+v", badID, ctxData.Parents)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, uri := range requested {
				for _, forbidden := range []string{"admin", "extra", "abc", "foo", "frag", ".."} {
					if strings.Contains(uri, forbidden) {
						t.Fatalf("forbidden request URI %q sent for invalid replying_to_status %q", uri, badID)
					}
				}
			}
		})
	}
}
