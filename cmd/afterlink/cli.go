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

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/store"
)

const usage = usageHeader + `
  init                           создать новую пустую библиотеку
  serve [--port 8000] [--worker] локальный интерфейс на 127.0.0.1
  worker` + workerHelp + `
  work-once                      выполнить не более одного задания
  schedule-once [--at RFC3339]   запустить расчёт расписания с записью
  status                         показать состояние без записи
  verify                         ` + verifyHelp + `
  feeds poll                     опросить включённые ленты, для которых пришёл срок
  export articles --output FILE  записать адреса статей в новый файл
  export feeds --output FILE [--format rss|atom]
                                 записать полные адреса лент и подписки в JSON
  search status|rebuild|update   состояние, пересборка или обновление индекса
  --help, --version              без открытия библиотеки`

type options struct {
	command, dir      string
	output, format    string
	port, resumed     int
	worker, pollFeeds bool
	jsonLogs          bool
	at                time.Time
}

// time.Parse also accepts a one-digit hour, a comma and offsets such as +24:00.
var timestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func absolutePath(path string) bool {
	return filepath.IsAbs(path) && path != "/" && filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}

func parse(args []string) (options, error) {
	var o options
	unknown := errors.New("неизвестная команда; см. afterlink --help")
	if len(args) == 0 {
		return o, unknown
	}
	o.command, args = args[0], args[1:]
	if (o.command == "search" || o.command == "feeds" || o.command == "export") && len(args) > 0 {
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
	case "export articles", "export feeds":
		fs.StringVar(&o.output, "output", "", "")
		if o.command == "export feeds" {
			fs.StringVar(&o.format, "format", "", "")
		}
	case "worker":
		if !localLibrary {
			fs.BoolVar(&o.pollFeeds, "poll-feeds", false, "")
		}
	case "init", "status", "verify", "work-once", "feeds poll", "search status", "search update", "search rebuild":
	default:
		return o, unknown
	}
	if localLibrary {
		fs.StringVar(&o.dir, "data-dir", "", "")
	}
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
	if localLibrary && !absolutePath(o.dir) {
		return o, errors.New("укажите --data-dir: абсолютный физический путь к каталогу, не корень диска")
	}
	if strings.HasPrefix(o.command, "export ") && !absolutePath(o.output) {
		return o, errors.New("укажите --output: абсолютный физический путь к новому файлу")
	}
	if seen["format"] && o.format != "rss" && o.format != "atom" {
		return o, errors.New("--format требует rss или atom")
	}
	if o.command == "serve" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || localLibrary && n == 0 {
			return o, errors.New("неверный локальный порт")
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

var errReported = errors.New("ошибка уже выведена")
var errSettings = errors.New("проверьте параметры подключения к PostgreSQL и RustFS")

func run(ctx context.Context, args []string, out, diag io.Writer) int {
	return runWith(ctx, args, out, diag, execute)
}

type executor func(context.Context, options, httpclient.Policy, io.Writer, io.Writer) (string, error)

func runWith(ctx context.Context, args []string, out, diag io.Writer, execute executor) (code int) {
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
			return printResult("afterlink " + version + buildSuffix)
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
	case "serve", "worker", "work-once", "feeds poll", "schedule-once":
		policy, err = httpclient.LoadPolicy()
		if err != nil {
			_, _ = fmt.Fprintln(diag, err)
			return 2
		}
	}
	service := o.command == "serve" || o.command == "worker"
	if service {
		storage := "postgres"
		if localLibrary {
			storage = "sqlite"
		}
		logger, asJSON, err := logging.New(out, o.command, storage)
		if err != nil {
			_, _ = fmt.Fprintln(diag, err)
			return 2
		}
		o.jsonLogs = asJSON
		ctx = logging.WithLogger(ctx, logger)
	}
	started := time.Now()
	report, err := execute(ctx, o, policy, out, diag)
	if service && !errors.Is(err, errSettings) {
		return serviceResult(ctx, o, err, time.Since(started))
	}
	if report != "" {
		code = printResult(report)
	}
	if err != nil {
		switch {
		case errors.Is(err, errReported):
			return 1
		case errors.Is(err, errSettings):
			_, _ = fmt.Fprintln(diag, errSettings)
			return 2
		case errors.Is(err, store.ErrUpgradeRequired):
			_, _ = fmt.Fprintln(diag, store.ErrUpgradeRequired)
		case errors.Is(err, store.ErrBinding):
			_, _ = fmt.Fprintln(diag, store.ErrBinding)
		case errors.Is(err, store.ErrDatabase):
			_, _ = fmt.Fprintln(diag, store.ErrDatabase)
		case errors.Is(err, store.ErrCleanupPending):
			_, _ = fmt.Fprintln(diag, "Удаление файлов не завершено. Проверьте RustFS и права удаления, затем перезапустите сервер.")
		case errors.Is(err, store.ErrBucket):
			_, _ = fmt.Fprintln(diag, store.ErrBucket)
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
