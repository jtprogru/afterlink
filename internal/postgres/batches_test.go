//go:build slice

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

func testBatches(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	now := time.Date(2035, 9, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for _, key := range []string{"99201", "99202", "99203", "99204", "99205"} {
		queueArticle(t, ctx, l, key)
	}
	preview := func(limit int64) store.BatchPreview {
		t.Helper()
		p, err := l.PreviewBatch(ctx, limit)
		if err != nil || p.Count < 1 || p.Count != int64(len(p.Waiting)) || p.Busy == 0 || p.Saved == 0 || p.Failed == 0 {
			t.Fatal("расчёт партии", p.Count, err)
		}
		return p
	}
	p := preview(0)
	late := queueArticle(t, ctx, second, "99206")
	batch, err := l.StartBatch(ctx, p.Count, p.Fingerprint, now)
	if err != nil || batch == 0 {
		t.Fatal("новая статья инвалидировала расчёт", err)
	}
	if q := preview(0); q.Count != 1 || q.Waiting[0].ArticleID != late.ArticleID() {
		t.Fatal("состав расширился")
	}
	if _, err := second.StartBatch(ctx, p.Count, p.Fingerprint, now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("принят устаревший расчёт", err)
	}
	control := func(action string) {
		t.Helper()
		if err := second.ControlBatch(ctx, batch, action, now); err != nil {
			t.Fatal(action, err)
		}
	}
	claim := func(want bool) Job {
		t.Helper()
		w, ok, err := l.ClaimWork(ctx, now)
		if err != nil || ok != want {
			t.Fatal("захват", ok, err)
		}
		return w.Publication
	}
	control("pause")
	catalog, err := l.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range catalog.Articles {
		if row.ID == p.Waiting[0].ArticleID && row.Active != "paused" {
			t.Error("в каталоге нет паузы", row.Active)
		}
	}
	claim(false)
	control("resume")
	first := claim(true)
	if err := l.DeferDownload(ctx, first, now+1000, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	lost := claim(true)
	control("pause")
	expire := func(j Job) {
		t.Helper()
		if _, err := l.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, j.Operation); err != nil {
			t.Fatal(err)
		}
	}
	expire(lost)
	claim(false)
	if _, err := second.Reclaim(ctx, lost.Operation); !errors.Is(err, store.ErrLease) {
		t.Fatal("обход паузы", err)
	}
	control("resume")
	if j := claim(true); j.Operation != lost.Operation || j.Token == lost.Token {
		t.Fatal("не возобновлена работа")
	} else {
		lost = j
	}
	running, finishing := claim(true), claim(true)
	control("stop")
	if err := l.ControlBatch(ctx, batch, "resume", now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("возобновлена остановленная партия", err)
	}
	if err := l.FailDownload(ctx, finishing, "http", nil); err != nil {
		t.Fatal("начатая работа может завершиться", err)
	}
	if err := l.DeferDownload(ctx, running, now+1000, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	expire(lost)
	now += 1000
	claim(false)
	var cancelled, failed, total int64
	err = l.conn.QueryRow(ctx, `SELECT count(*) FILTER(WHERE cancelled),count(failure),count(*) FROM jobs WHERE batch_id=$1`, batch).Scan(&cancelled, &failed, &total)
	if err != nil || total != p.Count || cancelled != total-1 || failed != 1 {
		t.Fatal("итог остановки", cancelled, failed, total, err)
	}
	c, err := l.Card(ctx, p.Waiting[0].ArticleID)
	if err != nil || c.Latest.State != "cancelled" || c.Busy || c.Error != "" {
		t.Fatal("отменённое задание в карточке", c.Latest.State, err)
	}
	p = preview(1)
	type result struct {
		id  int64
		err error
	}
	results := make(chan result, 2)
	for _, s := range []*Library{l, second} {
		go func() { id, err := s.StartBatch(ctx, 1, p.Fingerprint, now); results <- result{id, err} }()
	}
	x, y := <-results, <-results
	if x.err != nil {
		x, y = y, x
	}
	if x.id == 0 || x.err != nil || !errors.Is(y.err, store.ErrConflict) {
		t.Fatal("двойное подтверждение", x.err, y.err)
	}
	if err := second.FailDownload(ctx, claim(true), "http", nil); err != nil {
		t.Fatal(err)
	}
	if err := l.ControlBatch(ctx, x.id, "pause", now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("пауза завершённой партии", err)
	}
}
