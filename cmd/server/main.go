package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"cloud.google.com/go/firestore"
	"golang.org/x/oauth2/google"
	"my-bookmark/internal/app"
	"my-bookmark/internal/content"
	"my-bookmark/internal/iap"
	"my-bookmark/internal/mail"
	"my-bookmark/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func checkChromium(ctx context.Context, cfg app.Config, check func(context.Context) error) error {
	if !cfg.WorkerOnly && (cfg.APIOnly || cfg.TasksQueue != "") {
		return nil
	}
	if err := check(ctx); err != nil {
		return fmt.Errorf("Chromium sandbox startup check failed: %w", err)
	}
	return nil
}

// configureLinking enables account linking when mail and IAP access can be managed.
func configureLinking(ctx context.Context, cfg app.Config, application *app.App) error {
	if cfg.Env == "development" {
		application.SetLinking(mail.Log{}, noAccess{})
		return nil
	}
	if cfg.MailSender == "" || cfg.IAPAudience == "" {
		slog.Warn("account linking disabled: MAIL_SENDER and IAP_AUDIENCE are required")
		return nil
	}
	sender, err := mail.NewGmail(ctx, cfg.MailServiceAccount, cfg.MailSender)
	if err != nil {
		return fmt.Errorf("configure mail: %w", err)
	}
	client, err := google.DefaultClient(ctx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		return err
	}
	grants, err := iap.NewGrants(client, cfg.IAPAudience)
	if err != nil {
		return err
	}
	application.SetLinking(sender, grants)
	return nil
}

// noAccess is used locally, where there is no IAP policy to edit.
type noAccess struct{}

func (noAccess) Grant(context.Context, string) error  { return nil }
func (noAccess) Revoke(context.Context, string) error { return nil }

func run() error {
	cfg, err := app.LoadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := checkChromium(ctx, cfg, content.NewChromeRenderer().Check); err != nil {
		return err
	}
	db, err := firestore.NewClient(context.Background(), cfg.Project)
	if err != nil {
		return err
	}
	defer db.Close()
	tokenSource, err := google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		return err
	}
	gemini := &content.Gemini{TagCandidates: cfg.TagCandidates, Project: cfg.Project, Location: cfg.GeminiLocation, Model: cfg.GeminiModel, Effort: cfg.GeminiEffort, ImageModel: cfg.GeminiImageModel, ImageLocation: cfg.GeminiImageLocation, TokenSource: tokenSource}
	var summarizer app.Summarizer = gemini
	database := store.New(db, cfg.TagCandidates)
	gemini.TagVocabulary = database.TagVocabulary
	worker := app.NewWorker(database, summarizer, cfg.GeminiModel)
	visualWorker := app.NewInfographicWorker(database, gemini)
	var handler http.Handler
	if cfg.WorkerOnly {
		handler = app.TaskHandler(database, worker, visualWorker)
	} else {
		application, err := app.New(cfg, database, summarizer)
		if err != nil {
			return err
		}
		if err := configureLinking(ctx, cfg, application); err != nil {
			return err
		}
		handler = application.Handler()
	}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		if cfg.WorkerOnly || cfg.APIOnly {
			return
		}
		if cfg.TasksQueue != "" {
			publisher := &app.CloudTasks{Queue: cfg.TasksQueue, WorkerURL: cfg.TasksWorkerURL, ServiceAccount: cfg.TasksServiceAccount, TokenSource: tokenSource}
			visualDone := make(chan struct{})
			go func() { defer close(visualDone); app.RunInfographicDispatcher(ctx, database, publisher) }()
			app.RunDispatcher(ctx, database, publisher)
			<-visualDone
		} else {
			visualDone := make(chan struct{})
			go func() { defer close(visualDone); visualWorker.Run(ctx) }()
			worker.Run(ctx)
			<-visualDone
		}
	}()
	writeTimeout := 100 * time.Second
	if cfg.WorkerOnly {
		writeTimeout = 610 * time.Second
	}
	addr := ":" + cfg.Port
	if cfg.Env == "development" {
		addr = "127.0.0.1:" + cfg.Port
	}
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: writeTimeout, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 * 1024}
	done := make(chan error, 1)
	go func() { slog.Info("listening", "address", addr); done <- server.ListenAndServe() }()
	select {
	case err := <-done:
		stop()
		select {
		case <-workerDone:
		case <-time.After(4 * time.Second):
		}
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		select {
		case <-workerDone:
		case <-shutdown.Done():
		}
		return err
	}
}
