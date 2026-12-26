//go:build !pgapp

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
	"github.com/jtprogru/afterlink/internal/worker"
)

const (
	localLibrary = true
	buildSuffix  = ""
	usageHeader  = `afterlink <команда> --data-dir /абсолютный/путь`
	workerHelp   = "                         обрабатывать очередь без веб-сервера"
	verifyHelp   = "сверить файлы и отметить повреждённые версии"
)

func execute(ctx context.Context, o options, policy httpclient.Policy, out, diag io.Writer) (report string, err error) {
	if o.command == "init" {
		if err = store.Init(ctx, o.dir); err != nil {
			_, _ = fmt.Fprintln(diag, "не удалось создать библиотеку: нужен новый или пустой приватный каталог без ссылок")
			return "", errReported
		}
		return "Создана пустая библиотека", nil
	}
	readOnly := o.command == "status" || strings.HasPrefix(o.command, "search ") || strings.HasPrefix(o.command, "export ")
	s, err := store.Open(ctx, o.dir, readOnly)
	if err != nil {
		_, _ = fmt.Fprintln(diag, "не удалось открыть библиотеку: проверьте каталог, права и формат")
		return "", errReported
	}
	defer func() {
		if closeErr := s.Close(); closeErr != nil {
			_, _ = fmt.Fprintln(diag, "ошибка закрытия библиотеки")
			if err == nil {
				err = errReported
			}
		}
	}()
	client := &httpclient.Client{Store: s, Policy: policy}
	switch o.command {
	case "serve":
		return "", serve(ctx, o, diag, policy.Timeout, func(host string) (http.Handler, error) { return web.New(s, client, host) }, worker.New(s, client).Run)
	case "status":
		report, err = s.Status(ctx)
		if err == nil {
			state, indexErr := search.Status(ctx, s)
			if indexErr != nil && state == "" {
				state = "Индекс недоступен"
			}
			report += "\n" + state
		}
		return report, err
	case "verify":
		return archive.Verify(ctx, s)
	case "export articles", "export feeds":
		return export(ctx, s, o)
	case "worker":
		return "", worker.New(s, client).Run(ctx)
	case "work-once":
		return worker.New(s, client).Once(ctx)
	case "schedule-once":
		return s.Tick(ctx, o.at.UnixMilli())
	case "feeds poll":
		return "", feeds.PollDue(ctx, s, client, out)
	case "search status":
		return search.Status(ctx, s)
	case "search rebuild":
		return search.Rebuild(ctx, s)
	case "search update":
		return search.Update(ctx, s)
	}
	return "", errors.New("неизвестная команда")
}
