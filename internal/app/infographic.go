package app

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"my-bookmark/internal/infographic"
	"my-bookmark/internal/store"
)

func infographicStatus(a store.Article) string {
	if a.InfographicStatus == "processing" && !a.InfographicLeaseUntil.After(time.Now()) {
		return "interrupted"
	}
	return a.InfographicStatus
}

func (a *App) generateInfographic(w http.ResponseWriter, r *http.Request) {
	id, ok := a.id(w, r)
	if !ok {
		return
	}
	err := a.db.EnqueueInfographic(r.Context(), session(r).User.ID, id)
	if errors.Is(err, store.ErrRateLimited) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "利用上限です（1分3件・1日50件）。時間をおいて再試行してください。"})
		return
	}
	if errors.Is(err, store.ErrNotReady) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "要約が完成してから図解を作成してください。"})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		a.problem(w, r, 404, "ブックマークが見つかりません。")
		return
	}
	if err != nil && !errors.Is(err, store.ErrBusy) {
		a.fail(w, r, err)
		return
	}
	article, err := a.db.Get(r.Context(), id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, summaryData(article))
}

func (a *App) infographicImage(w http.ResponseWriter, r *http.Request) {
	id, ok := a.id(w, r)
	if !ok {
		return
	}
	article, err := a.db.Get(r.Context(), id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if (article.Infographic == nil && article.InfographicImageKey == "") || article.InfographicStatus != "ready" {
		http.NotFound(w, r)
		return
	}
	if article.InfographicImageKey != "" {
		picture, err := a.db.GetInfographicImage(r.Context(), id, article.InfographicImageKey)
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		w.Header().Set("Content-Type", picture.MIME)
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(picture.Data)
		return
	}
	svg, err := infographic.Render(*article.Infographic)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(svg)
}

func (a *App) infographicLog(w http.ResponseWriter, r *http.Request) {
	id, ok := a.id(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	wantsJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	writeErr := func(status int, msg string) {
		if wantsJSON {
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(msg + "\n"))
	}
	bookmark, err := a.db.Own(r.Context(), session(r).User.ID, id)
	if err != nil {
		writeErr(http.StatusInternalServerError, "ログを取得できませんでした。")
		return
	}
	if bookmark == nil {
		writeErr(http.StatusForbidden, "このログを表示する権限がありません。")
		return
	}
	entry, err := a.db.GetInfographicLog(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(http.StatusNotFound, "このジョブのログは見つかりませんでした。")
		return
	}
	if err != nil {
		writeErr(http.StatusInternalServerError, "ログを取得できませんでした。")
		return
	}
	if len(entry.Lines) == 0 {
		writeErr(http.StatusNotFound, "このジョブのログは見つかりませんでした。")
		return
	}
	if wantsJSON {
		writeJSON(w, http.StatusOK, entry)
		return
	}
	var body strings.Builder
	for _, line := range entry.Lines {
		body.WriteString(line)
		body.WriteByte('\n')
	}
	if entry.Truncated {
		body.WriteString("（100行 / 10KB の上限を超えたため以降を省略しました）\n")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body.String()))
}
