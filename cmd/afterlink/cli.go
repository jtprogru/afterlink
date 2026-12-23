package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

const usage = `afterlink <команда> --data-dir /абсолютный/путь
  init                           создать новую пустую библиотеку
  serve [--port 8000] [--worker] локальный интерфейс на 127.0.0.1
  work-once                      выполнить не более одного задания
  schedule-once [--at RFC3339]   запустить расчёт расписания с записью
  status                         показать состояние без записи
  verify                         сверить файлы и отметить повреждённые версии
  feeds poll                     опросить включённые ленты, для которых пришёл срок
  search status|rebuild|update   состояние, пересборка или обновление индекса
  --help, --version              без открытия библиотеки`

type options struct {
	command, dir string
	port         int
	worker       bool
	at           time.Time
}

// time.Parse also accepts a one-digit hour, a comma and offsets such as +24:00.
var timestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func parse(args []string) (options, error) {
	var o options
	unknown := errors.New("неизвестная команда; см. afterlink --help")
	if len(args) == 0 {
		return o, unknown
	}
	o.command, args = args[0], args[1:]
	if (o.command == "search" || o.command == "feeds") && len(args) > 0 {
		o.command += " " + args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet(o.command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var at, port string
	switch o.command {
	case "serve":
		fs.BoolVar(&o.worker, "worker", false, "")
		fs.StringVar(&port, "port", "8000", "")
	case "schedule-once":
		fs.StringVar(&at, "at", "", "")
	case "init", "status", "verify", "work-once", "feeds poll", "search status", "search update", "search rebuild":
	default:
		return o, unknown
	}
	fs.StringVar(&o.dir, "data-dir", "", "")
	seen := map[string]bool{}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			if seen[name] {
				return o, errors.New("повтор параметра")
			}
			seen[name] = true
		}
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return o, errors.New("неверные параметры; см. afterlink --help")
	}
	if !filepath.IsAbs(o.dir) || filepath.Clean(o.dir) == "/" || filepath.Clean(o.dir) != o.dir || strings.ContainsRune(o.dir, 0) {
		return o, errors.New("укажите --data-dir: абсолютный физический путь к каталогу, не корень диска")
	}
	if o.command == "serve" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return o, errors.New("порт должен быть в диапазоне 1…65535")
		}
		o.port = int(n)
	}
	if seen["at"] {
		t, err := time.Parse(time.RFC3339, at)
		if err != nil || !timestamp.MatchString(at) {
			return o, errors.New("--at требует RFC3339 со смещением или Z")
		}
		o.at = t
	} else {
		o.at = time.Now()
	}
	return o, nil
}

func run(ctx context.Context, args []string, out, diag io.Writer) (code int) {
	printResult := func(text string) int {
		if _, err := fmt.Fprintln(out, text); err != nil {
			_, _ = fmt.Fprintln(diag, "ошибка вывода результата")
			return 1
		}
		return 0
	}
	if len(args) == 1 {
		switch args[0] {
		case "--version":
			return printResult("afterlink " + version)
		case "--help", "-h":
			return printResult(usage)
		}
	}
	o, err := parse(args)
	if err != nil {
		_, _ = fmt.Fprintln(diag, err)
		return 2
	}
	var policy httpclient.Policy
	switch o.command {
	case "serve", "work-once", "feeds poll", "schedule-once":
		policy, err = httpclient.LoadPolicy()
		if err != nil {
			_, _ = fmt.Fprintln(diag, err)
			return 2
		}
	}
	if o.command == "init" {
		if err = store.Init(ctx, o.dir); err != nil {
			_, _ = fmt.Fprintln(diag, "не удалось создать библиотеку: нужен новый или пустой приватный каталог без ссылок")
			return 1
		}
		return printResult("Создана пустая библиотека")
	}
	readOnly := o.command == "status" || strings.HasPrefix(o.command, "search ")
	s, err := store.Open(ctx, o.dir, readOnly)
	if err != nil {
		_, _ = fmt.Fprintln(diag, "не удалось открыть библиотеку: проверьте каталог, права и формат")
		return 1
	}
	defer func() {
		if err := s.Close(); err != nil {
			_, _ = fmt.Fprintln(diag, "ошибка закрытия библиотеки")
			code = 1
		}
	}()
	client := &httpclient.Client{Store: s, Policy: policy}
	var report string
	switch o.command {
	case "serve":
		err = serve(ctx, s, client, o, diag)
	case "status":
		report, err = s.Status(ctx)
		if err == nil {
			state, indexErr := search.Status(ctx, s)
			if indexErr != nil && state == "" {
				state = "Индекс недоступен"
			}
			report += "\n" + state
		}
	case "verify":
		report, err = archive.Verify(ctx, s)
	case "work-once":
		report, err = worker.New(s, client).Once(ctx)
	case "schedule-once":
		report, err = s.Tick(ctx, o.at.UnixMilli())
	case "feeds poll":
		err = feeds.PollDue(ctx, s, client, out)
	case "search status":
		report, err = search.Status(ctx, s)
	case "search rebuild":
		report, err = search.Rebuild(ctx, s)
	case "search update":
		report, err = search.Update(ctx, s)
	}
	if report != "" {
		code = printResult(report)
	}
	if err != nil {
		switch {
		case store.IsBusy(err):
			_, _ = fmt.Fprintln(diag, "библиотека занята")
		case errors.Is(err, context.Canceled):
			_, _ = fmt.Fprintln(diag, "операция прервана")
		default:
			_, _ = fmt.Fprintln(diag, o.command+": операция не выполнена")
		}
		return 1
	}
	return code
}
