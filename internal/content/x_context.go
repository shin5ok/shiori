package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const (
	defaultMaxQuoteDepth      = 3
	defaultMaxParentDepth     = 5
	defaultMaxThreadPosts     = 20
	defaultMaxReplyCandidates = 30
	maxXContextLinks          = 5
	maxXContextResponseBytes  = 2 * 1024 * 1024
	maxXContextDocumentRunes  = 24000
	xArticleHeadingPrefix     = "【X記事】"
)

// XPostItem は 1 件の X 投稿（元投稿・親投稿・引用投稿・続き返信・補足返信）を表す。
type XPostItem struct {
	ID            string
	URL           string
	AuthorName    string
	AuthorHandle  string
	CreatedAt     string
	Text          string
	Kind          string
	Depth         int
	ReplyToID     string
	ReplyToHandle string
	Links         []Link
}

// XContextOptions は関連投稿収集時の各種上限と取得方針を表す。
type XContextOptions struct {
	MaxQuoteDepth       int
	MaxParentDepth      int
	MaxThreadPosts      int
	MaxReplyCandidates  int
	IncludeConversation bool
}

// XPostContext は収集済みの関連投稿群と外部リンク候補を保持する。
type XPostContext struct {
	Root            XPostItem
	Quotes          []XPostItem
	Parents         []XPostItem
	SelfThread      []XPostItem
	ReplyCandidates []XPostItem
	Links           []Link
}

type fxExtTweet struct {
	URL              string `json:"url"`
	ID               string `json:"id"`
	Text             string `json:"text"`
	CreatedAt        string `json:"created_at"`
	ReplyingTo       string `json:"replying_to"`
	ReplyingToStatus string `json:"replying_to_status"`
	Author           struct {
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
	Quote *fxExtTweet `json:"quote"`
}

type fxExtStatusResponse struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Tweet   *fxExtTweet `json:"tweet"`
	Status  *fxExtTweet `json:"status"`
}

type fxExtThreadResponse struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Tweet   *fxExtTweet  `json:"tweet"`
	Status  *fxExtTweet  `json:"status"`
	Thread  []fxExtTweet `json:"thread"`
	Replies []fxExtTweet `json:"replies"`
}

type quoteQueueEntry struct {
	tweet *fxExtTweet
	depth int
}

// FetchXContext は FxTwitter API から元投稿と関連投稿（引用・親投稿・本人スレッド・返信候補）を上限付きで安全に収集する。
func FetchXContext(ctx context.Context, client *http.Client, raw string, opts XContextOptions) (XPostContext, error) {
	if client == nil {
		return XPostContext{}, errors.New("HTTP client is required")
	}
	screenName, id, ok := XStatusURL(raw)
	if !ok {
		return XPostContext{}, errors.New("not an X status URL")
	}
	normalized, err := NormalizeURL(raw)
	if err != nil {
		return XPostContext{}, err
	}
	opts = normalizeXContextOptions(opts)

	rootTweet, err := fetchXExtStatus(ctx, client, screenName, id)
	if err != nil {
		return XPostContext{}, err
	}
	rootID := id
	if allDigits(rootTweet.ID) {
		rootID = rootTweet.ID
	}
	rootItem := toXPostItem(rootTweet, rootID, normalized, "root", 0)
	if strings.TrimSpace(rootItem.Text) == "" {
		return XPostContext{}, errors.New("X post has no text content")
	}

	result := XPostContext{Root: rootItem}
	visited := map[string]bool{rootID: true}
	if id != rootID {
		visited[id] = true
	}

	// 引用チェーンと引用内の返信元を幅優先で上限深さまで収集する。
	result.Quotes = collectQuoteChain(ctx, client, rootTweet, opts.MaxQuoteDepth, visited)

	// 元投稿が返信の場合、replying_to_status を上方向に辿って古い順に並べる。
	result.Parents = collectParentChain(ctx, client, rootTweet, opts.MaxParentDepth, visited)

	// 投稿者本人の続きスレッドを /2/thread/{id} から収集する（取得不可でも継続）。
	if ctx.Err() == nil {
		result.SelfThread = collectSelfThread(ctx, client, rootItem, opts.MaxThreadPosts, visited)
	}

	// 呼び出し元が会話取得を要求した場合のみ /2/conversation/{id} から返信候補を収集する。
	if opts.IncludeConversation && ctx.Err() == nil {
		result.ReplyCandidates = collectReplyCandidates(ctx, client, rootID, opts.MaxReplyCandidates, visited)
	}

	result.Links = mergeExternalLinks(
		result.Root.Links,
		itemsLinks(result.Quotes),
		itemsLinks(result.Parents),
		itemsLinks(result.SelfThread),
	)
	return result, nil
}

// BuildXDocument は収集済みの関連投稿と選別済み返信を役割見出し付きの Document に結合する。
func BuildXDocument(ctxData XPostContext, selectedReplies []XPostItem) Document {
	canonicalURL := ctxData.Root.URL
	if norm, err := NormalizeURL(canonicalURL); err == nil {
		canonicalURL = norm
	}

	var sections []string
	if len(ctxData.Parents) > 0 {
		sections = append(sections, formatSection("【返信元】", ctxData.Parents))
	}
	sections = append(sections, formatSection("【元投稿】", []XPostItem{ctxData.Root}))
	if len(ctxData.Quotes) > 0 {
		sections = append(sections, formatSection("【引用ポスト】", ctxData.Quotes))
	}
	if len(ctxData.SelfThread) > 0 {
		sections = append(sections, formatSection("【投稿者の続き】", ctxData.SelfThread))
	}

	dedupedReplies := filterUniqueReplies(ctxData, selectedReplies)
	if len(dedupedReplies) > 0 {
		sections = append(sections, formatSection("【関連返信】", dedupedReplies))
	}

	contentText := strings.TrimSpace(strings.Join(sections, "\n\n"))
	title := selectXDocumentTitle(ctxData)
	links := mergeExternalLinks(
		ctxData.Links,
		ctxData.Root.Links,
		itemsLinks(ctxData.Quotes),
		itemsLinks(ctxData.Parents),
		itemsLinks(ctxData.SelfThread),
		itemsLinks(dedupedReplies),
	)

	return Document{
		URL:         canonicalURL,
		Title:       truncate(title, 240),
		Text:        truncate(contentText, maxXContextDocumentRunes),
		Links:       links,
		ContentType: "text/plain; charset=utf-8",
	}
}

// XContextSourceURLs は文書へ実際に採用した投稿 URL を元投稿先頭・重複排除で返す。
func XContextSourceURLs(ctxData XPostContext, selectedReplies []XPostItem) []string {
	var out []string
	seenURL := map[string]bool{}
	seenID := map[string]bool{}

	add := func(item XPostItem) {
		if item.ID != "" && seenID[item.ID] {
			return
		}
		rawURL := strings.TrimSpace(item.URL)
		if rawURL == "" {
			return
		}
		norm := rawURL
		if n, err := NormalizeURL(rawURL); err == nil {
			norm = n
		}
		if seenURL[norm] {
			return
		}
		seenURL[norm] = true
		if item.ID != "" {
			seenID[item.ID] = true
		}
		out = append(out, norm)
	}

	add(ctxData.Root)
	for _, item := range ctxData.Parents {
		add(item)
	}
	for _, item := range ctxData.Quotes {
		add(item)
	}
	for _, item := range ctxData.SelfThread {
		add(item)
	}
	for _, item := range selectedReplies {
		add(item)
	}
	return out
}

func normalizeXContextOptions(opts XContextOptions) XContextOptions {
	if opts.MaxQuoteDepth <= 0 {
		opts.MaxQuoteDepth = defaultMaxQuoteDepth
	}
	if opts.MaxParentDepth <= 0 {
		opts.MaxParentDepth = defaultMaxParentDepth
	}
	if opts.MaxThreadPosts <= 0 {
		opts.MaxThreadPosts = defaultMaxThreadPosts
	}
	if opts.MaxReplyCandidates <= 0 {
		opts.MaxReplyCandidates = defaultMaxReplyCandidates
	}
	return opts
}

func collectQuoteChain(ctx context.Context, client *http.Client, root *fxExtTweet, maxDepth int, visited map[string]bool) []XPostItem {
	if root == nil || root.Quote == nil || maxDepth <= 0 {
		return nil
	}
	queue := []quoteQueueEntry{{tweet: root.Quote, depth: 1}}
	var quotes []XPostItem

	for len(queue) > 0 && ctx.Err() == nil {
		entry := queue[0]
		queue = queue[1:]
		if entry.depth > maxDepth || entry.tweet == nil {
			continue
		}

		q := entry.tweet
		qid := strings.TrimSpace(q.ID)
		if !allDigits(qid) || visited[qid] {
			continue
		}
		visited[qid] = true

		// 本文・記事が省略された引用スタブのみ個別ステータス API で再取得する。
		if strings.TrimSpace(extractExtTweetText(q)) == "" {
			fetched, err := fetchXExtStatus(ctx, client, q.Author.ScreenName, qid)
			if err != nil {
				continue
			}
			q = fetched
		}

		item := toXPostItem(q, qid, fallbackXStatusURL(q.Author.ScreenName, qid), "quote", entry.depth)
		if strings.TrimSpace(item.Text) != "" {
			quotes = append(quotes, item)
		}

		if entry.depth < maxDepth {
			if q.Quote != nil {
				queue = append(queue, quoteQueueEntry{tweet: q.Quote, depth: entry.depth + 1})
			}
			// 引用投稿が返信だった場合も深さ上限内で返信元を辿れるようにする。
			replyID := strings.TrimSpace(q.ReplyingToStatus)
			if allDigits(replyID) && !visited[replyID] {
				parent, err := fetchXExtStatus(ctx, client, q.ReplyingTo, replyID)
				if err == nil {
					queue = append(queue, quoteQueueEntry{tweet: parent, depth: entry.depth + 1})
				}
			}
		}
	}
	return quotes
}

func collectParentChain(ctx context.Context, client *http.Client, root *fxExtTweet, maxDepth int, visited map[string]bool) []XPostItem {
	if root == nil || maxDepth <= 0 {
		return nil
	}
	replyID := strings.TrimSpace(root.ReplyingToStatus)
	replyHandle := strings.TrimSpace(root.ReplyingTo)
	var parents []XPostItem

	for len(parents) < maxDepth && replyID != "" && ctx.Err() == nil {
		if !allDigits(replyID) || visited[replyID] {
			break
		}
		visited[replyID] = true

		tw, err := fetchXExtStatus(ctx, client, replyHandle, replyID)
		if err != nil {
			break
		}
		item := toXPostItem(tw, replyID, fallbackXStatusURL(replyHandle, replyID), "parent", len(parents)+1)
		if strings.TrimSpace(item.Text) != "" {
			parents = append(parents, item)
		}
		replyID = strings.TrimSpace(tw.ReplyingToStatus)
		replyHandle = strings.TrimSpace(tw.ReplyingTo)
	}

	// 上方向に辿った順序を古い順（祖父母 → 親）に反転する。
	for i, j := 0, len(parents)-1; i < j; i, j = i+1, j-1 {
		parents[i], parents[j] = parents[j], parents[i]
	}
	return parents
}

func collectSelfThread(ctx context.Context, client *http.Client, root XPostItem, maxPosts int, visited map[string]bool) []XPostItem {
	if maxPosts <= 0 || !allDigits(root.ID) || strings.TrimSpace(root.AuthorHandle) == "" {
		return nil
	}
	endpoint := strings.TrimRight(xAPIBase, "/") + "/2/thread/" + url.PathEscape(root.ID)
	data, err := fetchXContextJSON(ctx, client, endpoint)
	if err != nil {
		return nil
	}
	var payload fxExtThreadResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil
	}
	if payload.Code != 200 {
		return nil
	}

	rootHandle := strings.TrimSpace(root.AuthorHandle)
	var thread []XPostItem
	for i := range payload.Thread {
		if len(thread) >= maxPosts {
			break
		}
		tw := &payload.Thread[i]
		twID := strings.TrimSpace(tw.ID)
		if !allDigits(twID) || visited[twID] {
			continue
		}
		handle := strings.TrimPrefix(strings.TrimSpace(tw.Author.ScreenName), "@")
		if !strings.EqualFold(handle, rootHandle) {
			continue
		}
		visited[twID] = true
		item := toXPostItem(tw, twID, fallbackXStatusURL(handle, twID), "self_thread", 0)
		if strings.TrimSpace(item.Text) != "" {
			thread = append(thread, item)
		}
	}
	return thread
}

func collectReplyCandidates(ctx context.Context, client *http.Client, rootID string, maxCandidates int, visited map[string]bool) []XPostItem {
	if maxCandidates <= 0 || !allDigits(rootID) {
		return nil
	}
	endpoint := strings.TrimRight(xAPIBase, "/") + "/2/conversation/" + url.PathEscape(rootID)
	data, err := fetchXContextJSON(ctx, client, endpoint)
	if err != nil {
		return nil
	}
	var payload fxExtThreadResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil
	}
	if payload.Code != 200 {
		return nil
	}

	var candidates []XPostItem
	for i := range payload.Replies {
		if len(candidates) >= maxCandidates {
			break
		}
		tw := &payload.Replies[i]
		twID := strings.TrimSpace(tw.ID)
		if !allDigits(twID) || visited[twID] {
			continue
		}
		visited[twID] = true
		item := toXPostItem(tw, twID, fallbackXStatusURL(tw.Author.ScreenName, twID), "reply", 0)
		if strings.TrimSpace(item.Text) != "" {
			candidates = append(candidates, item)
		}
	}
	return candidates
}

func fetchXExtStatus(ctx context.Context, client *http.Client, screenName, id string) (*fxExtTweet, error) {
	if !allDigits(id) {
		return nil, errors.New("invalid X status ID")
	}
	handle := sanitizeXHandle(screenName)
	endpoint := strings.TrimRight(xAPIBase, "/")
	if handle == "" {
		endpoint += "/i/status/" + url.PathEscape(id)
	} else {
		endpoint += "/" + url.PathEscape(handle) + "/status/" + url.PathEscape(id)
	}
	data, err := fetchXContextJSON(ctx, client, endpoint)
	if err != nil {
		return nil, err
	}
	var payload fxExtStatusResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("decode X post response: %w", err)
	}
	if payload.Code != 200 {
		return nil, fmt.Errorf("X post unavailable (code %d)", payload.Code)
	}
	tw := payload.Tweet
	if tw == nil {
		tw = payload.Status
	}
	if tw == nil {
		return nil, fmt.Errorf("X post unavailable (code %d)", payload.Code)
	}
	return tw, nil
}

func fetchXContextJSON(ctx context.Context, client *http.Client, endpoint string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ShioriBookmark/1.0 (article summary)")
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("X post API returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxXContextResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxXContextResponseBytes {
		return nil, errors.New("X post response too large")
	}
	return data, nil
}

func toXPostItem(tw *fxExtTweet, id, fallbackURL, kind string, depth int) XPostItem {
	itemURL := fallbackURL
	if strings.TrimSpace(tw.URL) != "" {
		if norm, err := NormalizeURL(tw.URL); err == nil {
			itemURL = norm
		}
	} else if norm, err := NormalizeURL(fallbackURL); err == nil {
		itemURL = norm
	}

	replyToID := ""
	if trimmed := strings.TrimSpace(tw.ReplyingToStatus); allDigits(trimmed) {
		replyToID = trimmed
	}

	return XPostItem{
		ID:            id,
		URL:           itemURL,
		AuthorName:    strings.TrimSpace(tw.Author.Name),
		AuthorHandle:  strings.TrimPrefix(strings.TrimSpace(tw.Author.ScreenName), "@"),
		CreatedAt:     strings.TrimSpace(tw.CreatedAt),
		Text:          extractExtTweetText(tw),
		Kind:          kind,
		Depth:         depth,
		ReplyToID:     replyToID,
		ReplyToHandle: strings.TrimPrefix(strings.TrimSpace(tw.ReplyingTo), "@"),
		Links:         extractExtTweetLinks(tw),
	}
}

func extractExtTweetText(tw *fxExtTweet) string {
	var body strings.Builder
	if text := strings.TrimSpace(tw.Text); text != "" {
		body.WriteString(text)
	}
	if tw.Article != nil {
		if at := strings.TrimSpace(tw.Article.Title); at != "" {
			if body.Len() > 0 {
				body.WriteString("\n\n")
			}
			fmt.Fprintf(&body, "%s%s", xArticleHeadingPrefix, at)
		}
		var blocks []string
		if tw.Article.Content != nil {
			for _, b := range tw.Article.Content.Blocks {
				if line := strings.TrimSpace(b.Text); line != "" {
					blocks = append(blocks, line)
				}
			}
		}
		if len(blocks) > 0 {
			if body.Len() > 0 {
				body.WriteString("\n\n")
			}
			body.WriteString(strings.Join(blocks, "\n\n"))
		} else if p := strings.TrimSpace(tw.Article.PreviewText); p != "" {
			if body.Len() > 0 {
				body.WriteString("\n\n")
			}
			body.WriteString(p)
		}
	}
	return strings.TrimSpace(body.String())
}

func extractExtTweetLinks(tw *fxExtTweet) []Link {
	if tw == nil || tw.RawText == nil {
		return nil
	}
	var links []Link
	seen := map[string]bool{}
	for _, f := range tw.RawText.Facets {
		if f.Type != "url" || strings.TrimSpace(f.Replacement) == "" {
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
		if len(links) >= maxXContextLinks {
			break
		}
	}
	return links
}

func itemsLinks(items []XPostItem) []Link {
	var all []Link
	for _, it := range items {
		all = append(all, it.Links...)
	}
	return all
}

func mergeExternalLinks(groups ...[]Link) []Link {
	var out []Link
	seen := map[string]bool{}
	for _, group := range groups {
		for _, l := range group {
			if len(out) >= maxXContextLinks {
				return out
			}
			raw := strings.TrimSpace(l.URL)
			if raw == "" {
				continue
			}
			norm, err := NormalizeURL(raw)
			if err != nil || seen[norm] {
				continue
			}
			if _, _, isX := XStatusURL(norm); isX {
				continue
			}
			seen[norm] = true
			l.URL = norm
			out = append(out, l)
		}
	}
	return out
}

func filterUniqueReplies(ctxData XPostContext, replies []XPostItem) []XPostItem {
	seen := map[string]bool{}
	mark := func(item XPostItem) {
		if item.ID != "" {
			seen[item.ID] = true
		}
	}
	mark(ctxData.Root)
	for _, it := range ctxData.Parents {
		mark(it)
	}
	for _, it := range ctxData.Quotes {
		mark(it)
	}
	for _, it := range ctxData.SelfThread {
		mark(it)
	}

	var out []XPostItem
	for _, r := range replies {
		if strings.TrimSpace(r.Text) == "" {
			continue
		}
		if r.ID != "" {
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
		}
		out = append(out, r)
	}
	return out
}

func formatSection(heading string, items []XPostItem) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		formatted := formatXPostItem(it)
		if formatted != "" {
			parts = append(parts, formatted)
		}
	}
	if len(parts) == 0 {
		return heading
	}
	return heading + "\n" + strings.Join(parts, "\n\n")
}

func formatXPostItem(item XPostItem) string {
	var b strings.Builder
	if author := formatXAuthor(item.AuthorName, item.AuthorHandle); author != "" {
		fmt.Fprintf(&b, "投稿者: %s\n", author)
	}
	if item.CreatedAt != "" {
		fmt.Fprintf(&b, "投稿日時: %s\n", item.CreatedAt)
	}
	if text := strings.TrimSpace(item.Text); text != "" {
		b.WriteString(text)
	}
	return strings.TrimSpace(b.String())
}

func selectXDocumentTitle(ctxData XPostContext) string {
	if title := extractXArticleTitle(ctxData.Root.Text); title != "" {
		return title
	}
	quotes := make([]XPostItem, len(ctxData.Quotes))
	copy(quotes, ctxData.Quotes)
	sort.SliceStable(quotes, func(i, j int) bool {
		return quotes[i].Depth < quotes[j].Depth
	})
	for _, q := range quotes {
		if title := extractXArticleTitle(q.Text); title != "" {
			return title
		}
	}
	if author := formatXAuthor(ctxData.Root.AuthorName, ctxData.Root.AuthorHandle); author != "" {
		return author + "のポスト"
	}
	return "Xのポスト"
}

func extractXArticleTitle(text string) string {
	idx := strings.Index(text, xArticleHeadingPrefix)
	if idx < 0 {
		return ""
	}
	rest := text[idx+len(xArticleHeadingPrefix):]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	return strings.TrimSpace(rest)
}

func sanitizeXHandle(raw string) string {
	h := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if h == "" {
		return ""
	}
	for _, r := range h {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isLetter && !isDigit && r != '_' {
			return ""
		}
	}
	return h
}

func fallbackXStatusURL(screenName, id string) string {
	handle := sanitizeXHandle(screenName)
	if handle == "" {
		return "https://x.com/i/status/" + id
	}
	return fmt.Sprintf("https://x.com/%s/status/%s", handle, id)
}
