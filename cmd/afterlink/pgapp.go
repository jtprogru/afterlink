//go:build pgapp

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/pgconfig"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/rustfs"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/internal/worker"
)

const (
	localLibrary = false
	buildSuffix  = " (pgapp)"
	usageHeader  = `afterlink <команда> — PostgreSQL и RustFS (для постоянной пары AFTERLINK_INSTALLATION=compose)`
	workerHelp   = " [--poll-feeds]          очередь и индекс; с флагом — также опрос лент по сроку"
	verifyHelp   = "сверить остановленный архив без записи и удаления"
)

func appConfig(command string) (*pgx.ConnConfig, *rustfs.Client, error) {
	readOnly := command == "status" || command == "search status" || command == "verify" || strings.HasPrefix(command, "export ")
	cfg, bucket, err := pgconfig.Config("afterlink", !readOnly)
	if err == nil && command == "worker" {
		cfg.RuntimeParams["application_name"] = "afterlink-worker"
	}
	return cfg, bucket, err
}

func execute(ctx context.Context, o options, policy httpclient.Policy, out, _ io.Writer) (string, error) {
	cfg, bucket, err := appConfig(o.command)
	if err != nil {
		return "", errSettings
	}
	return executeConfigured(ctx, o, policy, out, cfg, bucket)
}

func executeConfigured(ctx context.Context, o options, policy httpclient.Policy, out io.Writer, cfg *pgx.ConnConfig, bucket *rustfs.Client) (report string, err error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return "", atStage("connect", postgres.ErrDatabase)
	}
	defer func() { err = errors.Join(err, conn.Close(context.Background())) }()
	if o.command == "init" {
		if err := postgres.Init(ctx, conn, bucket); err != nil {
			return "", err
		}
		return "Создана пустая библиотека", nil
	}
	l, err := postgres.Open(ctx, conn, bucket)
	if err != nil {
		return "", atStage("open", err)
	}
	client := &httpclient.Client{Policy: policy}
	switch o.command {
	case "serve":
		key, secret := os.Getenv("AFTERLINK_DELETE_ID"), os.Getenv("AFTERLINK_DELETE_SECRET")
		if key != "" || secret != "" {
			deleter, err := rustfs.New(os.Getenv("AWS_ENDPOINT_URL_S3"), os.Getenv("S3_BUCKET"), key, secret)
			if err != nil {
				return "", errSettings
			}
			if o.resumed, err = l.EnableDeletion(ctx, deleter); err != nil {
				return "", atStage("cleanup", err)
			}
		}
		newApp := web.NewDirect
		if os.Getenv("AFTERLINK_INSTALLATION") == "compose" || os.Getenv("AFTERLINK_UI") == "installed" {
			newApp = web.NewInstalled
		}
		build := func(host string) (http.Handler, error) {
			h, err := newApp(l, client, host, o.worker)
			if err != nil {
				return nil, err
			}
			return sessionHandler(ctx, h, policy.Timeout+30*time.Second), nil
		}
		return "", serve(ctx, o, out, policy.Timeout, build, func(ctx context.Context) error { return background(ctx, cfg, l, client, false) })
	case "worker":
		return "", background(ctx, cfg, l, client, o.pollFeeds)
	}
	return oneShot(ctx, o, l, client, out)
}

type commandStore interface {
	worker.WorkQueue
	feeds.FeedStore
	FeedGate(store.FeedLease) httpclient.Gate
	Status(context.Context) (string, error)
	WalkArchive(context.Context, func(store.Artifact, []byte) error) (postgres.ArchiveStats, error)
	ExportArticles(context.Context, io.Writer) (int, error)
	ExportFeeds(context.Context, io.Writer, string) (int, int, error)
	Tick(context.Context, int64) (string, error)
	IndexStatus(context.Context) (string, error)
	RebuildIndex(context.Context) (int, error)
	QueueMissingIndex(context.Context) (int64, error)
	UpdateIndex(context.Context) (int, error)
}

func oneShot(ctx context.Context, o options, l commandStore, client *httpclient.Client, out io.Writer) (string, error) {
	switch o.command {
	case "status":
		return l.Status(ctx)
	case "verify":
		stats, err := l.WalkArchive(ctx, nil)
		if err != nil {
			return "", err
		}
		if stats.Unreferenced != 0 {
			err = store.ErrConflict
		}
		return fmt.Sprintf("objects=%d bytes=%d reserved=%d unreferenced=%d", stats.Objects, stats.Bytes, stats.NotUploaded, stats.Unreferenced), err
	case "export articles", "export feeds":
		var n, unknown int
		err := store.PublishExport(ctx, o.output, func(w io.Writer) error {
			var err error
			if o.command == "export articles" {
				n, err = l.ExportArticles(ctx, w)
			} else {
				n, unknown, err = l.ExportFeeds(ctx, w, o.format)
			}
			return err
		})
		if err != nil {
			return "", err
		}
		if o.command == "export articles" {
			return fmt.Sprintf("articles=%d", n), nil
		}
		return fmt.Sprintf("feeds=%d unknown=%d", n, unknown), nil
	case "work-once":
		taken, err := worker.WorkOnce(ctx, l, client)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("claimed=%t", taken), nil
	case "schedule-once":
		return l.Tick(ctx, o.at.UnixMilli())
	case "feeds poll":
		return "", feeds.PollDue(ctx, l, client, out)
	case "search status":
		return l.IndexStatus(ctx)
	case "search rebuild":
		n, err := l.RebuildIndex(ctx)
		return fmt.Sprintf("rebuilt=%d", n), err
	case "search update":
		if _, err := l.QueueMissingIndex(ctx); err != nil {
			return "", err
		}
		n, err := l.UpdateIndex(ctx)
		return fmt.Sprintf("delivered=%d", n), err
	}
	return "", store.ErrInvalid
}

// A web session has one pgx.Conn. A browser abort must not invalidate that session.
func sessionHandler(ctx context.Context, h http.Handler, timeout time.Duration) http.Handler {
	slot := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		o := web.ObservationFrom(r.Context())
		request, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		case <-r.Context().Done():
			if o != nil {
				o.Wait, o.Outcome = new(time.Since(start)), "client_cancelled"
			}
			return
		case <-request.Done():
			if o != nil {
				o.Wait, o.Outcome, o.Reason = new(time.Since(start)), "busy", "busy"
			}
			http.Error(w, "Библиотека занята", http.StatusServiceUnavailable)
			return
		}
		if o != nil {
			o.Wait = new(time.Since(start))
			request = web.WithObservation(request, o)
			request = logging.WithLogger(request, logging.From(r.Context()))
		}
		h.ServeHTTP(w, r.WithContext(request))
	})
}

// Очередь и индексатор всегда работают на отдельных сессиях.
func background(ctx context.Context, cfg *pgx.ConnConfig, app *postgres.Library, client *httpclient.Client, pollFeeds bool) (err error) {
	var sessions [2]*postgres.Library
	for i := range sessions {
		conn, e := pgx.ConnectConfig(ctx, cfg)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return atStage("session", postgres.ErrDatabase)
		}
		defer func() { err = errors.Join(err, conn.Close(context.Background())) }()
		sessions[i], err = app.Session(ctx, conn)
		if err != nil {
			return atStage("session", err)
		}
	}
	consumers := []consumer{
		{"queue", func(ctx context.Context) error { return worker.RunQueue(ctx, sessions[0], client) }},
		{"indexer", sessions[1].RunIndexer},
	}
	if pollFeeds {
		// Только у отдельного worker основная сессия не занята HTTP-сервером.
		consumers = append(consumers, consumer{"poller", func(ctx context.Context) error { return feeds.RunPoller(ctx, app, client) }})
	}
	return runConsumers(logging.WithWorkerStats(ctx), consumers...)
}
