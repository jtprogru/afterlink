//go:build e2e

package e2e

import (
	"context"
	"slices"
	"time"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const processingDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type processingFixture struct {
	last          string
	manual, retry store.Batch
	schedule      *store.Schedule
}

func processingID(n int) source.ArticleID {
	a, err := source.Resolve(articleURL(n))
	if err != nil {
		panic(err)
	}
	return a.ArticleID()
}

func (m *browserLibrary) batchJob(id int64, c *store.ArticleCard) store.BatchJob {
	return store.BatchJob{
		BatchArticle: store.BatchArticle{ArticleID: c.ID, Seq: c.Seq, Title: c.Meta.Title},
		ID:           id, UpdatedAt: m.now.UnixMilli(), Operation: "process", State: "queued",
	}
}

func (m *browserLibrary) Processing(_ context.Context, limit, now int64) (store.Processing, error) {
	f := &m.processing
	p := store.Processing{Counts: map[string]int{}, Schedule: f.schedule}
	v := &p.Preview
	v.Count, v.Fingerprint = int64(len(m.cards)), processingDigest
	if m.kind == "corpus" {
		v.Count, v.Saved = 0, 11
		if m.cards[processingID(371205)] != nil {
			v.Count = 1
		}
		p.Limits = []store.ProcessingLimit{{Key: "habr.com", Reason: "rate_limit", Until: m.now.Add(10 * time.Minute).UnixMilli(), Remaining: 600}}
		p.RateLimited = []string{"habr.com"}
		for n := 1; n <= 22; n++ {
			j := m.batchJob(int64(n), m.cards[processingID(n)])
			b := store.Batch{ID: j.ID, Kind: "single", State: "done", CreatedAt: now, Succeeded: 1}
			j.State = "succeeded"
			if n >= 12 {
				b.Succeeded, b.Failed = 0, 1
				j.State, j.Error = "failed", "HTTP 403"
				if f.retry.ID == 0 || n != 12 && n != 22 {
					a := j.BatchArticle
					a.FailedJobID = j.ID
					v.Retries = append(v.Retries, a)
				}
			}
			b.Jobs = []store.BatchJob{j}
			p.History = append(p.History, b)
		}
		v.Failed = len(v.Retries)
		// В live только добавление 92 меняет ответ истории о загрузке 90.
		if c := m.cards[processingID(90)]; c != nil {
			b := store.Batch{ID: 23, Kind: "single", State: "active", CreatedAt: now}
			j := m.batchJob(23, c)
			j.Operation, j.Title = "browser", ""
			v.Count = 1
			if m.cards[processingID(92)] != nil {
				j.State, j.Title = "succeeded", c.Meta.Title
				b.State, b.Succeeded = "done", 1
				v.Count, v.Saved = 2, 12
			}
			b.Jobs = []store.BatchJob{j}
			p.History = append(p.History, b)
		}
	}
	if f.manual.ID != 0 {
		p.History = append(p.History, f.manual)
		if f.manual.State != "stopped" {
			v.Count -= int64(len(f.manual.Jobs))
		}
	}
	if f.retry.ID != 0 {
		p.History = append(p.History, f.retry)
	}
	slices.Reverse(p.History)
	for _, b := range p.History {
		for _, j := range b.Jobs {
			p.Counts[j.State]++
		}
	}
	if limit > 0 {
		v.Count = min(limit, v.Count)
	}
	v.Requests, v.Busy = v.Count, p.Counts["queued"]
	return p, nil
}

func (m *browserLibrary) unexpectedProcessing(method string, args ...any) error {
	m.t.Helper()
	m.t.Errorf("%s: после %q не ожидался вызов %s%v", m.kind, m.processing.last, method, args)
	return store.ErrInvalid
}

func (m *browserLibrary) StartBatch(_ context.Context, count int64, digest string, now int64) (int64, error) {
	f := &m.processing
	id, first, size := int64(1), 41, 1
	switch m.kind {
	case "large":
		first, size = 1, 500
	case "corpus":
		id, first = 23, 371205
	}
	if count != int64(size) || digest != processingDigest || now != m.now.UnixMilli() || m.cards[processingID(first)] == nil {
		return 0, m.unexpectedProcessing("StartBatch", count, digest, now)
	}
	if f.last == "start in two tabs" {
		f.last = "start"
		return 0, store.ErrConflict
	}
	if f.last != "" {
		return 0, m.unexpectedProcessing("StartBatch", count, digest, now)
	}
	f.last = "start"
	if m.kind == "corpus" || m.kind == "empty" && len(m.cards) == 2 {
		f.last = "start in two tabs"
	}
	f.manual = store.Batch{ID: id, CreatedAt: now, Kind: "manual", State: "active"}
	for i := range size {
		f.manual.Jobs = append(f.manual.Jobs, m.batchJob(id+int64(i), m.cards[processingID(first+i)]))
	}
	return id, nil
}

func (m *browserLibrary) ControlBatch(_ context.Context, id int64, action string, now int64) error {
	f := &m.processing
	if id != f.manual.ID || now != m.now.UnixMilli() {
		return m.unexpectedProcessing("ControlBatch", id, action, now)
	}
	switch {
	case action == "pause" && f.last == "start":
		f.manual.State = "paused"
	case action == "resume" && f.last == "pause" && m.kind != "large":
		f.manual.State = "active"
	case action == "stop" && f.last == "resume":
		f.manual.State, f.manual.Cancelled, f.manual.Jobs[0].State = "stopped", 1, "cancelled"
	default:
		return m.unexpectedProcessing("ControlBatch", id, action, now)
	}
	f.last = action
	return nil
}

func (m *browserLibrary) EnableSchedule(_ context.Context, plan store.Schedule, now int64) error {
	f := &m.processing
	want := store.Schedule{Period: 60, Zone: "Europe/Berlin"}
	id := int64(1)
	switch {
	case f.last == "stop" && m.kind == "empty":
		want.Cap = 10
	case f.last == "stop" && m.kind == "corpus":
		want.Cap = 2
	case f.last == "disable" && m.kind == "corpus":
		id, want.Zone, want.Cap = 2, "UTC", 7
	default:
		return m.unexpectedProcessing("EnableSchedule", plan, now)
	}
	if plan != want || now != m.now.UnixMilli() {
		return m.unexpectedProcessing("EnableSchedule", plan, now)
	}
	plan.ID, plan.NextAt = id, m.now.Add(time.Hour).UnixMilli()
	f.schedule, f.last = &plan, "enable"
	return nil
}

func (m *browserLibrary) DisableSchedule(_ context.Context, id int64) error {
	f := &m.processing
	switch {
	case f.last == "enable" && id == 1 && f.schedule.ID == 2:
		f.last = "stale disable"
		return store.ErrConflict
	case f.last == "enable" && id == 1:
		f.schedule, f.last = nil, "disable"
		return nil
	case f.last == "stale disable" && id == 2:
		f.schedule, f.last = nil, "disable replacement"
		return nil
	default:
		return m.unexpectedProcessing("DisableSchedule", id)
	}
}

func (m *browserLibrary) RetryBatch(_ context.Context, selected map[source.ArticleID]int64, now int64) (int64, error) {
	f := &m.processing
	a, b := processingID(12), processingID(22)
	if m.kind != "corpus" || len(selected) != 2 || selected[a] != 12 || selected[b] != 22 || now != m.now.UnixMilli() {
		return 0, m.unexpectedProcessing("RetryBatch", selected, now)
	}
	switch f.last {
	case "disable replacement":
		f.last = "retry"
		f.retry = store.Batch{ID: 24, CreatedAt: now, Kind: "retry", State: "active", Jobs: []store.BatchJob{
			m.batchJob(24, m.cards[a]), m.batchJob(25, m.cards[b]),
		}}
		return 24, nil
	case "retry":
		f.last = "stale retry"
		return 0, store.ErrConflict
	default:
		return 0, m.unexpectedProcessing("RetryBatch", selected, now)
	}
}
