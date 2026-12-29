//go:build pgapp && smoke

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

// Только тестовый бинарник: smoke <сценарий> <HTML> <аргументы CLI>.
func TestMain(m *testing.M) {
	if len(os.Args) < 5 || os.Args[1] != "smoke" {
		os.Exit(m.Run())
	}
	s := &smokeCommands{scenario: os.Args[2], fixture: os.Args[3]}
	if os.Args[4] == "serve" || os.Args[4] == "worker" {
		signal.Ignore(syscall.SIGPIPE)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runWith(ctx, os.Args[4:], os.Stdout, os.Stderr, s.execute)
	stop()
	os.Exit(code)
}

type smokeCommands struct {
	commandMock
	scenario, fixture string
	claims            io.Writer
	raw               []byte
}

func (s *smokeCommands) execute(ctx context.Context, o options, policy httpclient.Policy, out, _ io.Writer) (string, error) {
	client := &httpclient.Client{Policy: policy, Now: cliTime}
	run := func(ctx context.Context) error {
		return runConsumers(ctx, consumer{"queue", func(ctx context.Context) error {
			return worker.RunQueue(ctx, s, client)
		}})
	}
	switch o.command {
	case "worker":
		claims := os.NewFile(3, "claims")
		defer func() { _ = claims.Close() }()
		s.claims = claims
		return "", run(ctx)
	case "serve":
		return "", s.serve(ctx, o, client, out, run)
	}
	want := map[string]string{
		"status": "status", "verify": "verify", "schedule-once": "tick:160000", "feeds poll": "due", "work-once": "claim",
		"search status": "index", "search update": "queue update", "search rebuild": "rebuild",
		"export articles": "articles", "export feeds": "feeds:",
	}[o.command]
	if s.scenario == "claimed" && o.command == "work-once" {
		want = "claim source html markdown publish"
		var err error
		s.raw, err = os.ReadFile(s.fixture)
		if err != nil {
			return "", err
		}
	}
	report, err := oneShot(ctx, o, s, client, out)
	if want == "" || strings.Join(s.calls, " ") != want {
		panic(fmt.Sprintf("%s: вызовы %v, ожидались %s", o.command, s.calls, want))
	}
	return report, err
}

func (s *smokeCommands) Tick(ctx context.Context, at int64) (string, error) {
	result, err := s.commandMock.Tick(ctx, at)
	if s.scenario == "early" || s.scenario == "scheduled" {
		return s.scenario, nil
	}
	return result, err
}

func (s *smokeCommands) IndexStatus(context.Context) (string, error) {
	s.calls = append(s.calls, "index")
	if s.scenario == "saved" {
		return "markdown=1 indexed=1 lag=0", nil
	}
	return "markdown=0 indexed=0 lag=0", nil
}

func (s *smokeCommands) RebuildIndex(context.Context) (int, error) {
	s.calls = append(s.calls, "rebuild")
	if s.scenario == "saved" {
		return 1, nil
	}
	return 0, nil
}

func (s *smokeCommands) UpdateIndex(context.Context) (int, error) {
	s.calls = append(s.calls, "update")
	return 0, nil
}

const smokeURL = "https://habr.com/ru/articles/42/"

func (s *smokeCommands) ExportArticles(_ context.Context, w io.Writer) (int, error) {
	s.calls = append(s.calls, "articles")
	if s.scenario != "rebuilt" {
		return 0, nil
	}
	_, err := fmt.Fprintln(w, smokeURL)
	return 1, err
}

func (s *smokeCommands) ExportFeeds(_ context.Context, w io.Writer, format string) (int, int, error) {
	s.calls = append(s.calls, "feeds:"+format)
	_, err := fmt.Fprintln(w, `{"version":2,"feeds":[],"retired":[]}`)
	return 0, 0, err
}

var smokeJob = store.Publication{JobID: 2, Operation: "rebuild", Token: "lease"}

func (s *smokeCommands) ClaimWork(ctx context.Context, now int64) (store.Work, bool, error) {
	_, _, err := s.commandMock.ClaimWork(ctx, now)
	if err != nil {
		return store.Work{}, false, err
	}
	if s.claims != nil {
		_, err = s.claims.Write([]byte{1})
	}
	if s.raw != nil {
		return store.Work{Publication: smokeJob, LocalOnly: true}, true, nil
	}
	return store.Work{}, false, err
}

func (s *smokeCommands) DownloadSource(_ context.Context, j store.Publication) (source.Address, []byte, error) {
	s.calls = append(s.calls, "source")
	if j != smokeJob {
		return source.Address{}, nil, store.ErrLease
	}
	a, err := source.Resolve(smokeURL)
	return a, s.raw, err
}

func (s *smokeCommands) CheckpointHTML(_ context.Context, j store.Publication, raw []byte, meta source.Metadata) (store.Publication, error) {
	s.calls = append(s.calls, "html")
	if j != smokeJob || !bytes.Equal(raw, s.raw) || meta.Title != "Пример" {
		return j, store.ErrInvalid
	}
	return j, nil
}

func (s *smokeCommands) StageMarkdown(_ context.Context, j store.Publication, md []byte, incomplete bool) error {
	s.calls = append(s.calls, "markdown")
	if j != smokeJob || incomplete || !bytes.Contains(md, []byte("свежесть данных")) || !bytes.Contains(md, []byte("const limit = 42")) {
		return store.ErrInvalid
	}
	return nil
}

func (s *smokeCommands) Publish(_ context.Context, j store.Publication) (int64, error) {
	s.calls = append(s.calls, "publish")
	if j != smokeJob {
		return 0, store.ErrLease
	}
	return 2, nil
}
