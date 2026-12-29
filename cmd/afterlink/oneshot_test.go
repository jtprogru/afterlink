//go:build pgapp

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/store"
)

func cliTime() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }

type commandMock struct {
	commandStore
	calls                   []string
	unsafeFeed              bool
	queueErr, exportErr     error
	exportData              string
	feedCount, unreferenced int
}

func (s *commandMock) invoke(t *testing.T, code int, wantCalls string, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	s.calls = nil
	exec := func(ctx context.Context, o options, policy httpclient.Policy, out, _ io.Writer) (string, error) {
		client := &httpclient.Client{Policy: policy, Now: cliTime}
		return oneShot(ctx, o, s, client, out)
	}
	got := runWith(t.Context(), args, &out, &diag, exec)
	if got != code || strings.Join(s.calls, " ") != wantCalls || (code == 0) != (diag.Len() == 0) || strings.Contains(out.String()+diag.String(), "секрет") {
		t.Fatalf("%s: код %d, вызовы %v, stdout=%q stderr=%q", args[0], got, s.calls, out.String(), diag.String())
	}
	if args[0] == "feeds" && code == 1 && diag.String() != "feeds poll: операция не выполнена\n" {
		t.Fatal(diag.String())
	}
	return out.String()
}

func (s *commandMock) Status(context.Context) (string, error) {
	s.calls = append(s.calls, "status")
	return "articles=0 snapshots=0 jobs=0", nil
}

func (s *commandMock) WalkArchive(_ context.Context, visit func(store.Artifact, []byte) error) (postgres.ArchiveStats, error) {
	if visit != nil {
		return postgres.ArchiveStats{}, store.ErrInvalid
	}
	s.calls = append(s.calls, "verify")
	return postgres.ArchiveStats{Unreferenced: s.unreferenced}, nil
}

func (s *commandMock) ClaimWork(_ context.Context, now int64) (store.Work, bool, error) {
	s.calls = append(s.calls, "claim")
	if now != cliTime().UnixMilli() {
		return store.Work{}, false, store.ErrInvalid
	}
	return store.Work{}, false, nil
}

func (s *commandMock) Tick(_ context.Context, now int64) (string, error) {
	s.calls = append(s.calls, fmt.Sprintf("tick:%d", now))
	return "disabled", nil
}

func (s *commandMock) IndexStatus(context.Context) (string, error) {
	s.calls = append(s.calls, "index")
	return "lag=0", nil
}

func (s *commandMock) RebuildIndex(context.Context) (int, error) {
	s.calls = append(s.calls, "rebuild")
	return 5, nil
}

func (s *commandMock) QueueMissingIndex(context.Context) (int64, error) {
	s.calls = append(s.calls, "queue")
	return 7, s.queueErr
}

func (s *commandMock) UpdateIndex(context.Context) (int, error) {
	s.calls = append(s.calls, "update")
	return 3, nil
}

func (s *commandMock) DueFeeds(_ context.Context, now int64) ([]int64, error) {
	s.calls = append(s.calls, "due")
	if now != cliTime().UnixMilli() {
		return nil, store.ErrInvalid
	}
	if s.unsafeFeed {
		return []int64{7}, nil
	}
	return nil, nil
}

func (s *commandMock) ClaimFeed(_ context.Context, id, revision int64, clock func() time.Time, _ time.Duration, _ int) (store.FeedLease, error) {
	s.calls = append(s.calls, "feed")
	if id != 7 || revision != 0 || !clock().Equal(cliTime()) {
		return store.FeedLease{}, store.ErrInvalid
	}
	return store.FeedLease{ID: id, URL: "invalid-секрет", Token: "lease"}, nil
}

func (s *commandMock) FailFeed(_ context.Context, f store.FeedLease, _ func() time.Time, reason string, blocked bool, retry int64, attempts int) (int64, error) {
	s.calls = append(s.calls, "block")
	if f.ID != 7 || f.Token != "lease" || reason != "небезопасный адрес или соединение" || !blocked || retry != 0 || attempts != 0 {
		return 0, store.ErrInvalid
	}
	return 0, nil
}

func TestOneShotLogging(t *testing.T) {
	t.Setenv("AFTERLINK_LOG_FORMAT", "json")
	t.Setenv("AFTERLINK_LOG_LEVEL", "debug")
	for _, tc := range []struct{ args, calls, want string }{
		{"work-once", "claim", "claimed=false"}, {"search rebuild", "rebuild", "rebuilt=5"},
		{"search update", "queue update", "delivered=3"}, {"search status", "index", "lag=0"},
		{"feeds poll", "due", "Лент: 0; ошибок: 0"},
	} {
		s := &commandMock{}
		if got := s.invoke(t, 0, tc.calls, strings.Fields(tc.args)...); got != tc.want+"\n" {
			t.Fatal(tc.args, got)
		}
	}
	s := &commandMock{unsafeFeed: true, queueErr: errors.New("секрет")}
	if got := s.invoke(t, 1, "due feed block", "feeds", "poll"); got != "Лента 7: небезопасный адрес или соединение; заблокировано до ручной проверки\nЛент: 1; ошибок: 1\n" {
		t.Fatal(got)
	}
	if got := s.invoke(t, 1, "queue", "search", "update"); got != "" {
		t.Fatal(got)
	}
}

func TestCleanInstallEmpty(t *testing.T) {
	s := &commandMock{}
	if got := s.invoke(t, 0, "status", "status"); got != "articles=0 snapshots=0 jobs=0\n" {
		t.Fatal(got)
	}
	if got := s.invoke(t, 0, "verify", "verify"); got != "objects=0 bytes=0 reserved=0 unreferenced=0\n" {
		t.Fatal(got)
	}
	s.unreferenced = 1
	if got := s.invoke(t, 1, "verify", "verify"); got != "objects=0 bytes=0 reserved=0 unreferenced=1\n" {
		t.Fatal(got)
	}
	if got := s.invoke(t, 0, fmt.Sprintf("tick:%d", cliTime().UnixMilli()), "schedule-once", "--at", "2026-12-29T13:00:00+03:00"); got != "disabled\n" {
		t.Fatal(got)
	}
	t.Setenv("AFTERLINK_HTTP_MAX_ATTEMPTS", "0")
	s.invoke(t, 2, "", "work-once")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if report, err := oneShot(ctx, options{command: "work-once"}, s, &httpclient.Client{}, io.Discard); !errors.Is(err, context.Canceled) || report != "" || len(s.calls) != 0 {
		t.Fatal(report, err, s.calls)
	}
}

func TestBindBeforeWorker(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	t.Setenv("AFTERLINK_LOG_FORMAT", "json")
	var out, diag bytes.Buffer
	exec := func(ctx context.Context, o options, policy httpclient.Policy, out, _ io.Writer) (string, error) {
		if !o.worker || o.command != "serve" {
			t.Fatal(o)
		}
		return "", serve(ctx, o, out, policy.Timeout, nil, nil)
	}
	args := []string{"serve", "--worker", "--port", fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)}
	if code := runWith(t.Context(), args, &out, &diag, exec); code != 1 || diag.Len() != 0 || !strings.Contains(out.String(), `"stage":"listen"`) || strings.Count(out.String(), "\n") != 1 {
		t.Fatal(code, out.String(), diag.String())
	}
}
