package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"my-bookmark/internal/content"
	"my-bookmark/internal/infographic"
	"my-bookmark/internal/store"
)

type InfographicQueue interface {
	NextInfographic(context.Context) (*store.InfographicJob, string, error)
	Get(context.Context, string) (store.Article, error)
	FinishInfographicImage(context.Context, string, string, *infographic.Image, string) error
}

type InfographicGenerator interface {
	GenerateInfographic(context.Context, string, []string, []string) (infographic.Image, error)
}

type InfographicWorker struct {
	db        InfographicQueue
	generator InfographicGenerator
}

func NewInfographicWorker(db InfographicQueue, generator InfographicGenerator) *InfographicWorker {
	return &InfographicWorker{db: db, generator: generator}
}

func (w *InfographicWorker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		job, lease, err := w.db.NextInfographic(ctx)
		if err != nil {
			slog.Error("infographic queue scan failed", "error", err)
			if !wait(ctx, 2*time.Second) {
				return
			}
			continue
		}
		if job == nil {
			if !wait(ctx, 2*time.Second) {
				return
			}
			continue
		}
		if err := w.process(ctx, job.ArticleID, lease, false); err != nil {
			slog.Error("infographic processing failed", "article", job.ArticleID, "error", err)
		}
	}
}

func (w *InfographicWorker) process(parent context.Context, id, lease string, retryTransient bool) error {
	ctx, cancel := context.WithTimeout(parent, 9*time.Minute)
	defer cancel()
	logBuf := infographic.NewLogBuffer()
	ctx = infographic.WithLogBuffer(ctx, logBuf)
	ctx = generationCostContext(ctx, w.db, id, lease, true)
	infographic.Log(ctx, "job started article=%s retry_transient=%t", id, retryTransient)
	slog.Info("infographic job started", "article", id, "retry_transient", retryTransient)
	article, err := w.db.Get(ctx, id)
	var picture infographic.Image
	if err == nil && len(article.Points) > 0 && w.generator != nil {
		picture, err = w.generator.GenerateInfographic(ctx, article.Title, article.TLDR, article.Points)
		if err == nil {
			infographic.Log(ctx, "validating generated image mime=%s bytes=%d", picture.MIME, len(picture.Data))
			err = picture.Validate()
		}
	} else if err == nil {
		err = store.ErrNotReady
		infographic.Log(ctx, "article not ready for infographic (points=%d)", len(article.Points))
	} else {
		infographic.Log(ctx, "failed to load article: %v", err)
	}
	if retryTransient && (ctx.Err() != nil || content.Retryable(err) || errors.Is(err, context.DeadlineExceeded)) {
		infographic.Log(ctx, "retrying transient error: %v", err)
		slog.Warn("infographic task will retry", "article", id, "error", err)
		w.saveLog(parent, id, logBuf)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	failure := ""
	var result *infographic.Image
	if err != nil {
		infographic.Log(ctx, "job failed: %v", err)
		slog.Error("infographic generation failed", "article", id, "error", err)
		failure = "図解を作成できませんでした。再試行できます。"
	} else {
		infographic.Log(ctx, "job succeeded")
		slog.Info("infographic job succeeded", "article", id, "mime", picture.MIME, "bytes", len(picture.Data))
		result = &picture
	}
	w.saveLog(parent, id, logBuf)
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer finishCancel()
	return w.db.FinishInfographicImage(finishCtx, id, lease, result, failure)
}

func (w *InfographicWorker) saveLog(parent context.Context, id string, buf *infographic.LogBuffer) {
	saver, ok := w.db.(interface {
		SaveInfographicLog(context.Context, infographic.LogEntry) error
	})
	if !ok {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if err := saver.SaveInfographicLog(saveCtx, buf.Snapshot(id)); err != nil {
		slog.Error("infographic log save failed", "article", id, "error", err)
	}
}
