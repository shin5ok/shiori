package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"my-bookmark/internal/content"
	"my-bookmark/internal/store"
	"my-bookmark/internal/summary"
)

// xStageCall は UpdateStage の呼び出し内容を記録する。
type xStageCall struct {
	stage    string
	progress string
	sources  []string
}

// xJobQueue は Worker の X 要約フロー結合テスト用ジョブキュー。
type xJobQueue struct {
	mu          sync.Mutex
	article     store.Article
	stages      []xStageCall
	stageErrFn  func(callIndex int, stage string) error
	finishCalls int
	title       string
	points      []string
	sources     []string
	failure     string
	tldr        []string
}

func (q *xJobQueue) NextQueued(context.Context) (*store.SummaryJob, string, error) {
	return nil, "", nil
}

func (q *xJobQueue) Get(context.Context, string) (store.Article, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.article, nil
}

func (q *xJobQueue) UpdateStage(_ context.Context, _, _, stage, progress string, sources []string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	idx := len(q.stages) + 1
	q.stages = append(q.stages, xStageCall{
		stage:    stage,
		progress: progress,
		sources:  slices.Clone(sources),
	})
	if q.stageErrFn != nil {
		return q.stageErrFn(idx, stage)
	}
	return nil
}

func (q *xJobQueue) FinishJob(_ context.Context, _, _, title string, points []string, _ string, sources []string, failure string, tldr []string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.finishCalls++
	q.title = title
	q.points = slices.Clone(points)
	q.sources = slices.Clone(sources)
	q.failure = failure
	q.tldr = slices.Clone(tldr)
	return nil
}

func (q *xJobQueue) stageNames() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, len(q.stages))
	for i, s := range q.stages {
		out[i] = s.stage
	}
	return out
}

// xTestSummarizer は AnalyzeXContext を実装しない最小の Summarizer スタブ。
type xTestSummarizer struct {
	mu     sync.Mutex
	calls  int
	title  string
	body   string
	result summary.Result
	err    error
}

func (s *xTestSummarizer) Summarize(_ context.Context, title, body string, _ summary.Style, _ string) (summary.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.title = title
	s.body = body
	if s.err != nil {
		return summary.Result{}, s.err
	}
	if len(s.result.Points) > 0 || s.result.Title != "" || len(s.result.TLDR) > 0 {
		return s.result, nil
	}
	return summary.Result{
		Title:  "X投稿の要約",
		Points: []string{"関連情報を含めて要約した要点です。"},
		TLDR:   []string{"要点の結論です。", "理由と背景です。"},
	}, nil
}

// xTestAnalyzerSummarizer は xContextAnalyzer を実装する Summarizer スタブ。
type xTestAnalyzerSummarizer struct {
	xTestSummarizer
	analyzeCalls int
	lastRoot     string
	lastContext  string
	lastLimit    int
	lastCands    []content.XReplyCandidate
	analyzeFn    func(ctx context.Context, rootText, contextText string, candidates []content.XReplyCandidate, limit int) (content.XContextSelection, error)
}

func (s *xTestAnalyzerSummarizer) AnalyzeXContext(ctx context.Context, rootText, contextText string, candidates []content.XReplyCandidate, limit int) (content.XContextSelection, error) {
	s.mu.Lock()
	s.analyzeCalls++
	s.lastRoot = rootText
	s.lastContext = contextText
	s.lastLimit = limit
	s.lastCands = slices.Clone(candidates)
	fn := s.analyzeFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, rootText, contextText, candidates, limit)
	}
	return content.XContextSelection{Sufficient: true}, nil
}

// xTestVideoSummarizer は YouTube 分岐確認用の SummarizeVideo 実装スタブ。
type xTestVideoSummarizer struct {
	xTestSummarizer
	videoCalls int
}

func (s *xTestVideoSummarizer) SummarizeVideo(context.Context, string, summary.Style, string) (summary.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.videoCalls++
	return summary.Result{
		Title:  "動画の要約",
		Points: []string{"動画の主要なポイントです。"},
		TLDR:   []string{"動画の結論です。", "重要な影響です。"},
	}, nil
}

// xTestTransport は FxTwitter API と外部記事への HTTP 通信をローカルで模擬する。
type xTestTransport struct {
	mu            sync.Mutex
	requests      []string
	deadlines     map[string]time.Duration
	tweets        map[string]map[string]any
	statusCodes   map[string]int
	threads       map[string][]map[string]any
	conversations map[string][]map[string]any
	externalPages map[string]string
	onRequest     func(r *http.Request) (*http.Response, bool, error)
}

func newXTestTransport() *xTestTransport {
	return &xTestTransport{
		deadlines:     map[string]time.Duration{},
		tweets:        map[string]map[string]any{},
		statusCodes:   map[string]int{},
		threads:       map[string][]map[string]any{},
		conversations: map[string][]map[string]any{},
		externalPages: map[string]string{},
	}
}

func (tr *xTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.mu.Lock()
	tr.requests = append(tr.requests, r.URL.String())
	if d, ok := r.Context().Deadline(); ok {
		tr.deadlines[r.URL.String()] = time.Until(d)
	}
	onRequest := tr.onRequest
	tr.mu.Unlock()

	if onRequest != nil {
		if resp, handled, err := onRequest(r); handled {
			return resp, err
		}
	}

	w := httptest.NewRecorder()
	if r.URL.Host == "api.fxtwitter.com" {
		path := strings.Trim(r.URL.Path, "/")
		parts := strings.Split(path, "/")
		if len(parts) == 3 && parts[0] == "2" && parts[1] == "thread" {
			id := parts[2]
			tr.mu.Lock()
			thread := tr.threads[id]
			tr.mu.Unlock()
			writeMockJSON(w, http.StatusOK, map[string]any{"code": 200, "thread": thread})
			return w.Result(), nil
		}
		if len(parts) == 3 && parts[0] == "2" && parts[1] == "conversation" {
			id := parts[2]
			tr.mu.Lock()
			replies := tr.conversations[id]
			tr.mu.Unlock()
			writeMockJSON(w, http.StatusOK, map[string]any{"code": 200, "replies": replies})
			return w.Result(), nil
		}
		if len(parts) == 3 && parts[1] == "status" {
			id := parts[2]
			tr.mu.Lock()
			code, hasCode := tr.statusCodes[id]
			tweet, hasTweet := tr.tweets[id]
			tr.mu.Unlock()
			if hasCode && code != http.StatusOK {
				w.WriteHeader(code)
				return w.Result(), nil
			}
			if !hasTweet {
				w.WriteHeader(http.StatusNotFound)
				return w.Result(), nil
			}
			writeMockJSON(w, http.StatusOK, map[string]any{"code": 200, "tweet": tweet})
			return w.Result(), nil
		}
		w.WriteHeader(http.StatusNotFound)
		return w.Result(), nil
	}

	tr.mu.Lock()
	htmlBody, ok := tr.externalPages[r.URL.String()]
	tr.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return w.Result(), nil
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, htmlBody)
	return w.Result(), nil
}

func (tr *xTestTransport) requestCount() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return len(tr.requests)
}

func (tr *xTestTransport) hasRequestContaining(sub string) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, u := range tr.requests {
		if strings.Contains(u, sub) {
			return true
		}
	}
	return false
}

func (tr *xTestTransport) externalRequestURLs() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var out []string
	for _, u := range tr.requests {
		if !strings.Contains(u, "api.fxtwitter.com") {
			out = append(out, u)
		}
	}
	return out
}

func writeMockJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func makeXTweet(id, screenName, name, text string) map[string]any {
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

func makeXURLFacets(urls ...string) map[string]any {
	facets := make([]map[string]any, 0, len(urls))
	for _, u := range urls {
		facets = append(facets, map[string]any{
			"type":        "url",
			"replacement": u,
		})
	}
	return map[string]any{"facets": facets}
}

func makeExternalArticleHTML(title, marker string) string {
	body := marker + strings.Repeat("外部記事の詳細な本文テキストです。", 20)
	return fmt.Sprintf("<html><head><title>%s</title></head><body><article><p>%s</p></article></body></html>", title, body)
}

// slogCaptureHandler はテスト中に WARN 以上のログ記録を捕捉する。
type slogCaptureHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *slogCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *slogCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}
func (h *slogCaptureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *slogCaptureHandler) WithGroup(string) slog.Handler      { return h }
func (h *slogCaptureHandler) hasWarn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.records {
		if r.Level >= slog.LevelWarn {
			return true
		}
	}
	return false
}

// TestWorkerX_R01_ShortQuoteWithArticleAndNestedQuote は短文引用ポストがネスト引用・引用内 X 記事込みで要約され sources に記録されることを検証する。
func TestWorkerX_R01_ShortQuoteWithArticleAndNestedQuote(t *testing.T) {
	tr := newXTestTransport()
	root := makeXTweet("100", "alice", "アリス", "これすごい、後で読む")
	quote1 := makeXTweet("200", "bob", "ボブ", "ボブの引用解説テキストです。")
	quote1["article"] = map[string]any{
		"title": "ボブのX記事タイトル",
		"content": map[string]any{
			"blocks": []map[string]any{
				{"text": "引用内X記事の重要ポイントです。"},
			},
		},
	}
	quote2 := makeXTweet("300", "carol", "キャロル", "キャロルのネスト引用テキストです。")
	quote1["quote"] = quote2
	root["quote"] = quote1
	tr.tweets["100"] = root
	tr.tweets["200"] = quote1
	tr.tweets["300"] = quote2

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	if q.failure != "" {
		t.Fatalf("unexpected failure: %q", q.failure)
	}
	for _, want := range []string{
		"これすごい、後で読む",
		"ボブの引用解説テキストです。",
		"引用内X記事の重要ポイントです。",
		"キャロルのネスト引用テキストです。",
	} {
		if !strings.Contains(s.body, want) {
			t.Fatalf("summarizer body missing %q; body=%q", want, s.body)
		}
	}
	for _, wantURL := range []string{
		"https://x.com/alice/status/100",
		"https://x.com/bob/status/200",
		"https://x.com/carol/status/300",
	} {
		if !slices.Contains(q.sources, wantURL) {
			t.Fatalf("sources missing %q; sources=%v", wantURL, q.sources)
		}
	}
}

// TestWorkerX_R02_ReplyThreadIncludesParentRootAndSelfThreadInOrder は返信スレッドが親→元→本人続きの時系列順で要約入力に含まれることを検証する。
func TestWorkerX_R02_ReplyThreadIncludesParentRootAndSelfThreadInOrder(t *testing.T) {
	tr := newXTestTransport()
	parent := makeXTweet("90", "origin", "オリジン", "親投稿の前提コンテキストです。")
	root := makeXTweet("100", "alice", "アリス", "元投稿の本文です。")
	root["replying_to"] = "origin"
	root["replying_to_status"] = "90"
	selfNext := makeXTweet("101", "alice", "アリス", "投稿者本人の続きスレッド本文です。")

	tr.tweets["90"] = parent
	tr.tweets["100"] = root
	tr.threads["100"] = []map[string]any{root, selfNext}

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{
		analyzeFn: func(_ context.Context, _, _ string, candidates []content.XReplyCandidate, _ int) (content.XContextSelection, error) {
			var idx []int
			for i := range candidates {
				idx = append(idx, i)
			}
			return content.XContextSelection{Sufficient: true, SelectedIndices: idx}, nil
		},
	}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	if q.failure != "" {
		t.Fatalf("unexpected failure: %q", q.failure)
	}
	parentIdx := strings.Index(s.body, "親投稿の前提コンテキストです。")
	rootIdx := strings.Index(s.body, "元投稿の本文です。")
	threadIdx := strings.Index(s.body, "投稿者本人の続きスレッド本文です。")
	if parentIdx < 0 || rootIdx < 0 || threadIdx < 0 {
		t.Fatalf("missing thread sections (parent=%d root=%d thread=%d); body=%q", parentIdx, rootIdx, threadIdx, s.body)
	}
	if !(parentIdx < rootIdx && rootIdx < threadIdx) {
		t.Fatalf("posts not in chronological order (parent=%d root=%d thread=%d)", parentIdx, rootIdx, threadIdx)
	}
	for _, wantURL := range []string{
		"https://x.com/alice/status/100",
		"https://x.com/origin/status/90",
		"https://x.com/alice/status/101",
	} {
		if !slices.Contains(q.sources, wantURL) {
			t.Fatalf("sources missing %q; sources=%v", wantURL, q.sources)
		}
	}
}

// TestWorkerX_R03_CallsAnalyzerAndIncludesOnlySelectedSameAuthorReplies は会話APIを呼ばず、引用・親・続き存在時にAnalyzeXContextを呼び選択された本人投稿のみ含めることを検証する。
func TestWorkerX_R03_CallsAnalyzerAndIncludesOnlySelectedSameAuthorReplies(t *testing.T) {
	t.Run("selects only chosen self-thread reply and skips conversation endpoint", func(t *testing.T) {
		tr := newXTestTransport()
		root := makeXTweet("100", "alice", "アリス", "元投稿の短い導入です。")
		self0 := makeXTweet("101", "alice", "アリス", "本人続き候補0の雑談メモ")
		self1 := makeXTweet("102", "alice", "アリス", "本人続き候補1の重要な結論データ")
		otherReply := makeXTweet("201", "stranger", "他人", "他者の無関係な返信テキスト")

		tr.tweets["100"] = root
		tr.threads["100"] = []map[string]any{root, self0, self1, otherReply}
		tr.conversations["100"] = []map[string]any{otherReply}

		q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
		s := &xTestAnalyzerSummarizer{
			analyzeFn: func(_ context.Context, rootText, _ string, candidates []content.XReplyCandidate, limit int) (content.XContextSelection, error) {
				if limit != 5 {
					return content.XContextSelection{}, fmt.Errorf("unexpected limit: %d", limit)
				}
				if !strings.Contains(rootText, "元投稿の短い導入です。") {
					return content.XContextSelection{}, fmt.Errorf("rootText missing root post: %q", rootText)
				}
				if len(candidates) != 2 {
					return content.XContextSelection{}, fmt.Errorf("expected 2 same-author candidates, got %d", len(candidates))
				}
				for _, c := range candidates {
					if !c.IsSameAuthor {
						return content.XContextSelection{}, fmt.Errorf("non-author candidate passed: %+v", c)
					}
					if strings.Contains(c.Text, "他者の無関係な返信テキスト") {
						return content.XContextSelection{}, fmt.Errorf("other user's reply leaked: %+v", c)
					}
				}
				return content.XContextSelection{Sufficient: true, SelectedIndices: []int{1}}, nil
			},
		}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		w.process(context.Background(), "article", "lease", summary.Standard, "")

		if q.failure != "" {
			t.Fatalf("unexpected failure: %q", q.failure)
		}
		if tr.hasRequestContaining("/2/conversation/") {
			t.Fatalf("conversation endpoint must not be called; requests=%v", tr.requests)
		}
		if s.analyzeCalls != 1 {
			t.Fatalf("analyzeCalls=%d; want 1", s.analyzeCalls)
		}
		if !strings.Contains(s.body, "本人続き候補1の重要な結論データ") {
			t.Fatalf("selected reply missing from body: %q", s.body)
		}
		if strings.Contains(s.body, "本人続き候補0の雑談メモ") {
			t.Fatalf("unselected reply must not appear in body: %q", s.body)
		}
		if strings.Contains(s.body, "他者の無関係な返信テキスト") {
			t.Fatalf("other user's reply must not appear in body: %q", s.body)
		}
		if !slices.Contains(q.sources, "https://x.com/alice/status/102") {
			t.Fatalf("selected reply URL missing from sources: %v", q.sources)
		}
		if slices.Contains(q.sources, "https://x.com/alice/status/101") {
			t.Fatalf("unselected reply URL must not appear in sources: %v", q.sources)
		}
		if slices.Contains(q.sources, "https://x.com/stranger/status/201") {
			t.Fatalf("other user's reply URL must not appear in sources: %v", q.sources)
		}
	})

	t.Run("calls analyzer when quote exists even without thread replies", func(t *testing.T) {
		tr := newXTestTransport()
		root := makeXTweet("100", "alice", "アリス", "この引用に注目")
		quote := makeXTweet("200", "bob", "ボブ", "引用元の解説文です。")
		root["quote"] = quote
		tr.tweets["100"] = root
		tr.tweets["200"] = quote

		q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
		s := &xTestAnalyzerSummarizer{}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		w.process(context.Background(), "article", "lease", summary.Standard, "")

		if q.failure != "" {
			t.Fatalf("unexpected failure: %q", q.failure)
		}
		if s.analyzeCalls != 1 {
			t.Fatalf("analyzeCalls=%d; want 1 when quote exists", s.analyzeCalls)
		}
		if s.lastLimit != 5 {
			t.Fatalf("limit=%d; want 5", s.lastLimit)
		}
		if len(s.lastCands) != 0 {
			t.Fatalf("expected 0 candidates, got %d", len(s.lastCands))
		}
	})
}

// TestWorkerX_R04_FallbackWhenAnalyzerMissingOrErrors は AnalyzeXContext 未実装・エラー時にフォールバック選別（上限5件・長文優先）で要約が完了することを検証する。
func TestWorkerX_R04_FallbackWhenAnalyzerMissingOrErrors(t *testing.T) {
	setupThread := func() *xTestTransport {
		tr := newXTestTransport()
		root := makeXTweet("100", "alice", "アリス", "スレッド開始ポストです。")
		tr.tweets["100"] = root
		// 6件の本人続き（長さに差をつけて最短の101が上限5件から除外されるようにする）
		tr.threads["100"] = []map[string]any{
			root,
			makeXTweet("101", "alice", "アリス", "短い補足"),
			makeXTweet("102", "alice", "アリス", "CAND102_"+strings.Repeat("あ", 20)),
			makeXTweet("103", "alice", "アリス", "CAND103_"+strings.Repeat("い", 30)),
			makeXTweet("104", "alice", "アリス", "CAND104_"+strings.Repeat("う", 40)),
			makeXTweet("105", "alice", "アリス", "CAND105_"+strings.Repeat("え", 50)),
			makeXTweet("106", "alice", "アリス", "CAND106_"+strings.Repeat("お", 60)),
		}
		return tr
	}

	cases := []struct {
		name      string
		buildSumm func() (summary interface{}, body func() string)
	}{
		{
			name: "analyzer unimplemented",
			buildSumm: func() (interface{}, func() string) {
				s := &xTestSummarizer{}
				return s, func() string { return s.body }
			},
		},
		{
			name: "analyzer returns error",
			buildSumm: func() (interface{}, func() string) {
				s := &xTestAnalyzerSummarizer{
					analyzeFn: func(context.Context, string, string, []content.XReplyCandidate, int) (content.XContextSelection, error) {
						return content.XContextSelection{}, errors.New("gemini unavailable")
					},
				}
				return s, func() string { return s.body }
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := setupThread()
			q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
			rawSumm, getBody := tc.buildSumm()
			w := NewWorker(q, rawSumm.(Summarizer), "test")
			w.fetcher = &http.Client{Transport: tr}

			w.process(context.Background(), "article", "lease", summary.Standard, "")

			if q.failure != "" {
				t.Fatalf("expected fallback success, got failure=%q", q.failure)
			}
			body := getBody()
			for _, marker := range []string{"CAND102_", "CAND103_", "CAND104_", "CAND105_", "CAND106_"} {
				if !strings.Contains(body, marker) {
					t.Fatalf("fallback body missing %q; body=%q", marker, body)
				}
			}
			if strings.Contains(body, "短い補足") {
				t.Fatalf("shortest 6th reply should be excluded by fallback limit 5; body=%q", body)
			}
		})
	}
}

// TestWorkerX_R05_FollowsRootExternalLinksEvenWhenCombinedTextIsLong は結合後本文が1,200文字以上でも元投稿の外部記事リンクを追従することを検証する。
func TestWorkerX_R05_FollowsRootExternalLinksEvenWhenCombinedTextIsLong(t *testing.T) {
	tr := newXTestTransport()
	link1 := "https://example.com/article-one"
	link2 := "https://example.com/article-two"
	root := makeXTweet("100", "alice", "アリス", "詳細はこちらの2記事を参照してください。")
	root["raw_text"] = makeXURLFacets(link1, link2)

	longQuoteText := strings.Repeat("引用ポストの長文解説テキスト。", 110)
	if utf8.RuneCountInString(longQuoteText) < 1500 {
		t.Fatalf("test setup error: quote length=%d", utf8.RuneCountInString(longQuoteText))
	}
	quote := makeXTweet("200", "bob", "ボブ", longQuoteText)
	root["quote"] = quote

	tr.tweets["100"] = root
	tr.tweets["200"] = quote
	tr.externalPages[link1] = makeExternalArticleHTML("外部記事1", "EXT_MARKER_ONE:")
	tr.externalPages[link2] = makeExternalArticleHTML("外部記事2", "EXT_MARKER_TWO:")

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	if q.failure != "" {
		t.Fatalf("unexpected failure: %q", q.failure)
	}
	if !strings.Contains(s.body, "【参考記事】") {
		t.Fatalf("expected 【参考記事】 section in body; len=%d", utf8.RuneCountInString(s.body))
	}
	for _, marker := range []string{"EXT_MARKER_ONE:", "EXT_MARKER_TWO:"} {
		if !strings.Contains(s.body, marker) {
			t.Fatalf("body missing external article marker %q", marker)
		}
	}
	for _, wantURL := range []string{link1, link2} {
		if !slices.Contains(q.sources, wantURL) {
			t.Fatalf("sources missing external link %q; sources=%v", wantURL, q.sources)
		}
	}
}

// TestWorkerX_I01_UsesExistingStageNamesAndStopsOnLeaseError はステージ名が既存名のみでありリース失効エラーで即中断することを検証する。
func TestWorkerX_I01_UsesExistingStageNamesAndStopsOnLeaseError(t *testing.T) {
	setupTransport := func() *xTestTransport {
		tr := newXTestTransport()
		link := "https://example.com/ref"
		root := makeXTweet("100", "alice", "アリス", "引用とリンク付き投稿です。")
		root["raw_text"] = makeXURLFacets(link)
		quote := makeXTweet("200", "bob", "ボブ", "引用本文です。")
		root["quote"] = quote
		tr.tweets["100"] = root
		tr.tweets["200"] = quote
		tr.externalPages[link] = makeExternalArticleHTML("参考", "REF_BODY:")
		return tr
	}

	t.Run("only existing stage names are emitted", func(t *testing.T) {
		tr := setupTransport()
		q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
		s := &xTestAnalyzerSummarizer{}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		w.process(context.Background(), "article", "lease", summary.Standard, "")

		if q.failure != "" {
			t.Fatalf("unexpected failure: %q", q.failure)
		}
		stages := q.stageNames()
		if len(stages) < 2 {
			t.Fatalf("expected at least 2 stage updates, got %v", stages)
		}
		for _, st := range stages {
			if st != "following_links" && st != "summarizing" {
				t.Fatalf("unexpected stage name %q in %v", st, stages)
			}
		}
		if stages[0] != "following_links" {
			t.Fatalf("expected first stage following_links before FetchXContext, got %v", stages)
		}
	})

	t.Run("ErrBusy on first stage stops before HTTP fetch or FinishJob", func(t *testing.T) {
		tr := setupTransport()
		q := &xJobQueue{
			article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1},
			stageErrFn: func(callIndex int, _ string) error {
				if callIndex == 1 {
					return store.ErrBusy
				}
				return nil
			},
		}
		s := &xTestAnalyzerSummarizer{}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		err := w.processAttempt(context.Background(), "article", "lease", summary.Standard, "", false)

		if !errors.Is(err, store.ErrBusy) {
			t.Fatalf("expected ErrBusy, got %v", err)
		}
		if tr.requestCount() != 0 {
			t.Fatalf("expected no HTTP calls after ErrBusy, got %v", tr.requests)
		}
		if s.calls != 0 || s.analyzeCalls != 0 || q.finishCalls != 0 {
			t.Fatalf("processing continued after ErrBusy: summarize=%d analyze=%d finish=%d", s.calls, s.analyzeCalls, q.finishCalls)
		}
	})

	t.Run("ErrBusy on summarizing stage stops before Summarizer or FinishJob", func(t *testing.T) {
		tr := setupTransport()
		q := &xJobQueue{
			article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1},
			stageErrFn: func(_ int, stage string) error {
				if stage == "summarizing" {
					return store.ErrBusy
				}
				return nil
			},
		}
		s := &xTestAnalyzerSummarizer{}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		err := w.processAttempt(context.Background(), "article", "lease", summary.Standard, "", false)

		if !errors.Is(err, store.ErrBusy) {
			t.Fatalf("expected ErrBusy, got %v", err)
		}
		if s.calls != 0 || q.finishCalls != 0 {
			t.Fatalf("processing continued after ErrBusy: summarize=%d finish=%d", s.calls, q.finishCalls)
		}
	})
}

// TestWorkerX_I02_BoundsSummaryInputAndExternalLinkFetches は要約入力が24,000文字以内かつ外部リンク追従が最大3件・12秒タイムアウト以内であることを検証する。
func TestWorkerX_I02_BoundsSummaryInputAndExternalLinkFetches(t *testing.T) {
	tr := newXTestTransport()
	links := []string{
		"https://example.com/link-1",
		"https://example.com/link-2",
		"https://example.com/link-3",
		"https://example.com/link-4",
	}
	root := makeXTweet("100", "alice", "アリス", strings.Repeat("元", 10000))
	root["raw_text"] = makeXURLFacets(links...)
	quote := makeXTweet("200", "bob", "ボブ", strings.Repeat("引", 12000))
	root["quote"] = quote
	self1 := makeXTweet("101", "alice", "アリス", strings.Repeat("続", 10000))

	tr.tweets["100"] = root
	tr.tweets["200"] = quote
	tr.threads["100"] = []map[string]any{root, self1}
	for i, l := range links {
		tr.externalPages[l] = makeExternalArticleHTML(fmt.Sprintf("外部%d", i+1), strings.Repeat("外", 2000))
	}

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{
		analyzeFn: func(_ context.Context, _, _ string, candidates []content.XReplyCandidate, _ int) (content.XContextSelection, error) {
			var idx []int
			for i := range candidates {
				idx = append(idx, i)
			}
			return content.XContextSelection{Sufficient: true, SelectedIndices: idx}, nil
		},
	}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	if q.failure != "" {
		t.Fatalf("unexpected failure: %q", q.failure)
	}
	if runeLen := utf8.RuneCountInString(s.body); runeLen > 24000 {
		t.Fatalf("summarizer body exceeds 24000 runes: got %d", runeLen)
	}
	extURLs := tr.externalRequestURLs()
	if len(extURLs) != 3 {
		t.Fatalf("fetched %d external links; want exactly 3: %v", len(extURLs), extURLs)
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, u := range extURLs {
		d, ok := tr.deadlines[u]
		if !ok || d > 12*time.Second {
			t.Fatalf("external link %q expected deadline <= 12s, got ok=%v remaining=%v", u, ok, d)
		}
	}
}

// TestWorkerX_I03_NonXPathsRemainUnchanged は通常Web記事とYouTubeの既存分岐がX APIを呼ばずに動作することを検証する。
func TestWorkerX_I03_NonXPathsRemainUnchanged(t *testing.T) {
	t.Run("regular web article bypasses FxTwitter", func(t *testing.T) {
		tr := newXTestTransport()
		articleURL := "https://example.com/regular-article"
		tr.externalPages[articleURL] = fmt.Sprintf("<html><head><title>通常の記事タイトル</title></head><body><article><p>%s</p></article></body></html>", strings.Repeat("通常のWeb記事の本文です。", 150))

		q := &xJobQueue{article: store.Article{URL: articleURL, Active: true, Count: 1}}
		s := &xTestAnalyzerSummarizer{}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		w.process(context.Background(), "article", "lease", summary.Standard, "")

		if q.failure != "" {
			t.Fatalf("unexpected failure: %q", q.failure)
		}
		if tr.hasRequestContaining("api.fxtwitter.com") {
			t.Fatalf("regular article must not call FxTwitter: %v", tr.requests)
		}
		if s.analyzeCalls != 0 {
			t.Fatalf("regular article must not call AnalyzeXContext: %d", s.analyzeCalls)
		}
	})

	t.Run("youtube URL bypasses FxTwitter", func(t *testing.T) {
		tr := newXTestTransport()
		q := &xJobQueue{article: store.Article{URL: "https://www.youtube.com/watch?v=dQw4w9WgXcQ", Active: true, Count: 1}}
		s := &xTestVideoSummarizer{}
		w := NewWorker(q, s, "test")
		w.fetcher = &http.Client{Transport: tr}

		w.process(context.Background(), "article", "lease", summary.Standard, "")

		if q.failure != "" {
			t.Fatalf("unexpected failure: %q", q.failure)
		}
		if tr.hasRequestContaining("api.fxtwitter.com") {
			t.Fatalf("youtube URL must not call FxTwitter: %v", tr.requests)
		}
		if s.videoCalls != 1 {
			t.Fatalf("expected SummarizeVideo to be called once, got %d", s.videoCalls)
		}
	})
}

// TestWorkerX_E01_FetchFailureSavesExpectedMessage は元投稿取得が404で失敗した際に従来の失敗文言が保存されることを検証する。
func TestWorkerX_E01_FetchFailureSavesExpectedMessage(t *testing.T) {
	tr := newXTestTransport()
	tr.statusCodes["404"] = http.StatusNotFound

	q := &xJobQueue{article: store.Article{URL: "https://x.com/missing/status/404", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	const want = "Xの投稿を取得できませんでした。公開設定やURLを確認してください。"
	if q.failure != want {
		t.Fatalf("failure=%q; want %q", q.failure, want)
	}
	if s.calls != 0 {
		t.Fatalf("summarizer must not be called on fetch failure; calls=%d", s.calls)
	}
}

// TestWorkerX_E02_AnalyzerErrorLogsWarningAndContinues は AnalyzeXContext がエラーを返した際に警告ログを出しフォールバック選別で要約を続行することを検証する。
func TestWorkerX_E02_AnalyzerErrorLogsWarningAndContinues(t *testing.T) {
	prevLogger := slog.Default()
	handler := &slogCaptureHandler{}
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	tr := newXTestTransport()
	root := makeXTweet("100", "alice", "アリス", "元投稿です。")
	self := makeXTweet("101", "alice", "アリス", "フォールバックで含まれる本人投稿です。")
	tr.tweets["100"] = root
	tr.threads["100"] = []map[string]any{root, self}

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{
		analyzeFn: func(context.Context, string, string, []content.XReplyCandidate, int) (content.XContextSelection, error) {
			return content.XContextSelection{}, errors.New("temporary analyzer outage")
		},
	}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	if q.failure != "" {
		t.Fatalf("expected job to continue with fallback, got failure=%q", q.failure)
	}
	if !handler.hasWarn() {
		t.Fatal("expected WARN log when AnalyzeXContext returns an error")
	}
	if !strings.Contains(s.body, "フォールバックで含まれる本人投稿です。") {
		t.Fatalf("expected fallback reply in body; body=%q", s.body)
	}
}

// TestWorkerX_E03_InsufficientSummarySavesExpectedMessage は関連情報込みでも要約が空 points の場合に情報不足の失敗文言が保存されることを検証する。
func TestWorkerX_E03_InsufficientSummarySavesExpectedMessage(t *testing.T) {
	tr := newXTestTransport()
	root := makeXTweet("100", "alice", "アリス", "短い投稿")
	quote := makeXTweet("200", "bob", "ボブ", "短い引用")
	root["quote"] = quote
	tr.tweets["100"] = root
	tr.tweets["200"] = quote

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{
		xTestSummarizer: xTestSummarizer{
			result: summary.Result{Title: "不十分な要約", Points: nil, TLDR: nil},
		},
	}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(context.Background(), "article", "lease", summary.Standard, "")

	const want = "記事の情報が不足していて要約を作成できませんでした。"
	if q.failure != want {
		t.Fatalf("failure=%q; want %q", q.failure, want)
	}
}

// TestWorkerX_E04_ContextCancellationStopsProcessing はコンテキストキャンセル時に外部リンク追従と要約を中断することを検証する。
func TestWorkerX_E04_ContextCancellationStopsProcessing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tr := newXTestTransport()
	link1 := "https://example.com/ext-1"
	link2 := "https://example.com/ext-2"
	root := makeXTweet("100", "alice", "アリス", "キャンセル検証用ポスト")
	root["raw_text"] = makeXURLFacets(link1, link2)
	tr.tweets["100"] = root
	tr.externalPages[link1] = makeExternalArticleHTML("外部1", "EXT1:")
	tr.externalPages[link2] = makeExternalArticleHTML("外部2", "EXT2:")
	tr.onRequest = func(r *http.Request) (*http.Response, bool, error) {
		if r.URL.String() == link1 {
			cancel()
			return nil, true, ctx.Err()
		}
		return nil, false, nil
	}

	q := &xJobQueue{article: store.Article{URL: "https://x.com/alice/status/100", Active: true, Count: 1}}
	s := &xTestAnalyzerSummarizer{}
	w := NewWorker(q, s, "test")
	w.fetcher = &http.Client{Transport: tr}

	w.process(ctx, "article", "lease", summary.Standard, "")

	const want = "要約処理が中断されました。"
	if q.failure != want {
		t.Fatalf("failure=%q; want %q", q.failure, want)
	}
	if tr.hasRequestContaining(link2) {
		t.Fatalf("second external link must not be fetched after cancel; requests=%v", tr.requests)
	}
	if s.calls != 0 {
		t.Fatalf("summarizer must not be called after cancel; calls=%d", s.calls)
	}
}
