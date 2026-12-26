//go:build slice

package postgres

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

// Читает установку после TestSlice, в том числе остановленные партии старого расписания.
func TestProcessing(t *testing.T) {
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Processing(ctx, -1, fixtureTime); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("отрицательный лимит", err)
	}
	var total, failed, cancelled, succeeded int
	var retry, until int64
	err = conn.QueryRow(ctx, `SELECT count(*),count(failure),count(*) FILTER (WHERE cancelled),
		count(*) FILTER (WHERE finished_at IS NOT NULL AND NOT cancelled AND failure IS NULL),
		min(next_at) FILTER (WHERE next_at>0), (SELECT until FROM public.http_limits WHERE key='habr.com' AND reason='rate_limit')
		FROM public.jobs WHERE NOT superseded`).Scan(&total, &failed, &cancelled, &succeeded, &retry, &until)
	if err != nil {
		t.Fatal(err)
	}
	p, err := l.Processing(ctx, 1, until-1001)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := l.PreviewBatch(ctx, 1)
	if err != nil || !reflect.DeepEqual(p.Preview, preview) || p.Preview.Count != 1 || p.EstimateSeconds < 1 {
		t.Fatal("расчёт партии и оценка по завершённым партиям", err)
	}
	if p.Heartbeat != nil || p.Recent || p.NextRetry == nil || *p.NextRetry != retry || len(p.Running) != p.Counts["running"] {
		t.Fatal("активность и ближайшая попытка")
	}
	limit := store.ProcessingLimit{Key: "habr.com", Reason: "rate_limit", Until: until, Remaining: 2}
	if !slices.Contains(p.Limits, limit) || !slices.Contains(p.RateLimited, limit.Key) {
		t.Fatal("общая пауза HTTP 429")
	}
	for _, key := range []string{"https://feed.example", "feed.example/path", "feed.example?q=secret", "user@feed.example", "127.0.0.1"} {
		if safeLimitKey(key) {
			t.Fatal("для показа лимита допустимо только публичное имя хоста")
		}
	}
	counts := make(map[string]int)
	jobs := 0
	var single, done bool
	for i := range p.History {
		b := &p.History[i]
		if b.Kind == "single" {
			single = true
			if len(b.Jobs) != 1 || b.ID != -b.Jobs[0].ID || b.CreatedAt <= 0 {
				t.Fatal("одиночный запуск", b.ID)
			}
		} else if b.ID <= 0 {
			t.Fatal("номер партии", b.ID)
		} else if b.State == "done" {
			done = true
		}
		for _, j := range b.Jobs {
			if j.ID <= 0 || j.Operation == "" || (j.Error != "") != (j.State == "failed") {
				t.Fatal("история задания", j.ID)
			}
			counts[j.State]++
			jobs++
		}
		if (b.State == "done") != (b.State != "stopped" && b.Finished() == len(b.Jobs)) {
			t.Fatal("итог партии", b.ID)
		}
	}
	if !single || !done || jobs != total || !reflect.DeepEqual(counts, p.Counts) ||
		counts["failed"] != failed || counts["cancelled"] != cancelled || counts["succeeded"] != succeeded {
		t.Fatal("история и счётчики без заменённых резервов", jobs, total, p.Counts)
	}
	if p.Schedule == nil || p.Schedule.NextAt != 700000 || len(p.Runs) != 6 {
		t.Fatal("расписание и история запусков")
	}
	latest, empty, catchup := p.Runs[0], p.Runs[1], p.Runs[2]
	if latest.Reason != "scheduled" || latest.ScheduledAt != 640000 || latest.FirstSeq != p.Schedule.Cursor || latest.LastSeq != latest.FirstSeq ||
		latest.Batch == nil || latest.Batch.Kind != "timer" || latest.Batch.State != "paused" || len(latest.Batch.Jobs) != 1 || latest.Batch.Jobs[0].State != "queued" {
		t.Fatal("последняя партия приостановлена, задание в очереди")
	}
	if empty.Reason != "empty" || empty.Batch != nil || catchup.Reason != "catchup" || catchup.RunAt != 465000 ||
		catchup.Batch == nil || catchup.Batch.State != "stopped" || catchup.Batch.Cancelled != 1 {
		t.Fatal("пустой запуск и остановленная партия предыдущего расписания")
	}
}
