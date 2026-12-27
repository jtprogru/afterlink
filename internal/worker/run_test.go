package worker

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/logging"
)

func (f *fixture) observe(ctx context.Context) context.Context {
	return logging.WithLogger(ctx, slog.New(slog.NewJSONHandler(&f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func (f *fixture) events(event string) []map[string]any {
	f.Helper()
	var events []map[string]any
	for line := range strings.Lines(f.logs.String()) {
		for _, private := range []string{"notes.example", "habr.com", "utm_source", "PRIVATE", "rollback", "сбой публикации", string(f.id), `"article"`, `"article_id"`, `"token"`} {
			if strings.Contains(line, private) {
				f.Fatal("утечка в журнале очереди")
			}
		}
		var e map[string]any
		f.check(json.Unmarshal([]byte(line), &e))
		if strings.Count(line, `"component":`) != 1 || strings.Count(line, `"job_id":`) > 1 || e["event"] == nil {
			f.Fatal("неверные ключи события")
		}
		if e["event"] == "job.stage" {
			switch e["stage"] {
			case "load", "fetch", "extract", "checkpoint", "convert", "images", "stage_markdown", "publish":
			default:
				f.Fatal("неизвестный этап обработки")
			}
		}
		if e["event"] == event {
			events = append(events, e)
		}
	}
	return events
}

func (f *fixture) finished(outcome, level string) map[string]any {
	f.Helper()
	claims, ends := f.events("job.claimed"), f.events("job.finished")
	if len(claims) != 1 || len(ends) != 1 {
		f.Fatal("ожидался один захват и один итог")
	}
	e := ends[0]
	if e["job_id"] == nil || e["job_id"] != claims[0]["job_id"] || e["batch_id"] == nil || e["batch_id"] != claims[0]["batch_id"] {
		f.Fatal("итог не связан с захватом")
	}
	if e["outcome"] != outcome || e["level"] != level || e["component"] != "queue" || e["duration_ms"] == nil ||
		(outcome == "published") != (e["snapshot_id"] != nil) || (outcome == "retry_wait" || outcome == "waiting_gate") != (e["next_at"] != nil) {
		f.Fatalf("неверный итог, ожидался %s (%s)", outcome, level)
	}
	return e
}

func TestRunIdleLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setupURL(t, genericURL)
		f.client.Now = time.Now
		id := f.enqueue("process")
		until := time.Now().Add(4 * time.Minute).UnixMilli()
		_, err := f.Writer.Exec(`INSERT INTO http_limits VALUES('notes.example',?,'rate_limit')`, until)
		f.check(err)

		ctx, cancel := context.WithTimeout(f.observe(t.Context()), 120*time.Second+time.Millisecond)
		defer cancel()
		f.check(New(f.Store, f.client).Run(ctx))
		if f.job(id, "retry_wait", 0) != until || len(f.calls) != 0 {
			t.Fatal("пауза не сохранена")
		}
		e := f.finished("waiting_gate", "INFO")
		if e["attempts_used"] != 0.0 || e["next_at"] != deadline(until) {
			t.Fatal("неверный срок паузы")
		}
		idle := f.events("queue.idle")
		if len(idle) != 3 {
			t.Fatalf("ожидалась сводка раз в минуту, получено %d", len(idle))
		}
		for _, e := range idle {
			if e["groups"] != 1.0 || e["jobs"] != 1.0 || e["next_at"] != deadline(until) || e["level"] != "INFO" {
				t.Fatal("потеряна сводка простоя")
			}
		}
	})
}

func TestStoppedBatchLog(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.send = func(*http.Request) (*http.Response, error) {
		f.check(f.ControlBatch(t.Context(), f.number(`SELECT batch_id FROM jobs`), "stop", f.ms))
		return reply(503, "", ""), nil
	}

	_, err := New(f.Store, f.client).Once(f.observe(t.Context()))
	f.check(err)
	f.job(id, "cancelled", 1)
	f.finished("cancelled", "INFO")
}

func TestNotifyFailureLog(t *testing.T) {
	f := setup(t)
	f.check(os.WriteFile(filepath.Join(f.dir, "search.sqlite3"), nil, 0600))
	f.browser(page)

	_, err := New(f.Store, f.client).Once(f.observe(t.Context()))
	f.check(err)
	e := f.finished("published", "INFO")
	warnings := f.events("index.failed")
	if e["snapshot_id"] != float64(f.current().ID) || len(warnings) != 1 || warnings[0]["component"] != "indexer" || warnings[0]["level"] != "WARN" {
		t.Fatal("ошибка индекса смешана с публикацией")
	}
}
