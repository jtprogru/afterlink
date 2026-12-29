//go:build slice

package migrate

import (
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func jobSource(t *testing.T) (*store.Store, source.ArticleID) {
	t.Helper()
	s, err := store.Open(t.Context(), sourceDir(t), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.AddArticle(t.Context(), addr, 1)
	if err != nil {
		t.Fatal(err)
	}
	return s, id
}

const migratedHTML = `<article data-article-id="42"><h1>Обновление</h1><div id="post-content-body"><p>Новые данные</p></div></article>`

func TestJobHistory(t *testing.T) {
	ctx := t.Context()
	s, id := jobSource(t)
	ms := int64(100)
	now := func() time.Time { return time.UnixMilli(ms) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	start := func(mode string, failed int64) store.Job {
		t.Helper()
		ms++
		job, err := s.Enqueue(ctx, id, mode, 0, failed, ms)
		must(err)
		j, err := s.Claim(ctx, now)
		must(err)
		if j.ID != job {
			t.Fatal(j.ID, job)
		}
		return j
	}
	meta := source.Metadata{Title: "Старый заголовок"}
	checkpoint := func(j *store.Job, html string) {
		t.Helper()
		h, err := archive.Put(ctx, s.Dir, id, "html", "auto", []byte(html))
		must(err)
		must(s.Checkpoint(ctx, j, h, meta, now))
	}
	publish := func(j store.Job) {
		t.Helper()
		m, err := archive.Put(ctx, s.Dir, id, "md", "", []byte("# Markdown"))
		must(err)
		must(s.Publish(ctx, j, m, meta, "", now))
	}
	first := start("process", 0)
	checkpoint(&first, migratedHTML)
	must(s.Fail(ctx, first, "Не удалось преобразовать статью в Markdown", false, now))
	publish(start("retry", first.ID))
	publish(start("rebuild", 0))
	must(s.FinishImages(ctx, start("images", 0), "пропуск", now))
	hidden := start("refresh", 0)
	checkpoint(&hidden, migratedHTML)
	p, err := readJobs(ctx, s.DB, s.Dir)
	must(err)
	if p.count != 5 || p.batches != 5 || p.unfinished != 1 || p.htmlOwners[first.HTMLID] != "legacy:1" || p.htmlOwners[hidden.HTMLID] != "legacy:5" {
		t.Fatal(p.count, p.batches, p.unfinished, p.htmlOwners)
	}
	if j := p.jobs[0]; j.checkpoint != 1 || j.expected != 1 || j.failure != "convert" || j.finished == nil || j.md.ID != 0 {
		t.Fatal(j)
	}
	if j := p.jobs[1]; j.htmlSource != "legacy:1" || j.expected != 1 || j.md.ID == 0 || j.html.ID != 0 {
		t.Fatal(j)
	}
	if j := p.jobs[2]; j.expected != 2 || j.operation != "rebuild" || j.htmlSource != "legacy:1" {
		t.Fatal(j)
	}
	if j := p.jobs[3]; j.expected != 3 || j.operation != "images" || j.html.ID != 0 || j.htmlSource != "" {
		t.Fatal(j)
	}
	if j := p.jobs[4]; j.expected != 3 || j.html.ID != hidden.HTMLID || j.finished != nil || !strings.Contains(j.metadata, "Обновление") {
		t.Fatal(j)
	}
}

func TestJobManual(t *testing.T) {
	ctx := t.Context()
	s, id := jobSource(t)
	h, err := archive.Put(ctx, s.Dir, id, "html", "manual", []byte(migratedHTML))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.EnqueueBrowser(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	p, err := readJobs(ctx, s.DB, s.Dir)
	if err != nil || p.count != 1 || p.unfinished != 1 {
		t.Fatal(err)
	}
	j := p.jobs[0]
	h.ID = 1
	if j.expected != 0 || j.operation != "browser" || j.html != h || j.md.ID != 0 || !strings.Contains(j.metadata, "Обновление") {
		t.Fatal(j)
	}
	now := func() time.Time { return time.UnixMilli(2) }
	first, err := s.Claim(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Fail(ctx, first, "Не удалось извлечь текст", false, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, id, "retry", 0, first.ID, 3); err != nil {
		t.Fatal(err)
	}
	p, err = readJobs(ctx, s.DB, s.Dir)
	if err != nil || p.count != 2 || p.unfinished != 1 || p.jobs[1].htmlSource != "legacy:1" || p.jobs[1].expected != 0 || p.jobs[1].html.ID != 0 || p.jobs[0].failure != "extract" {
		t.Fatal("повтор до первой контрольной точки", err)
	}
}

func TestReadGenericJobRedirect(t *testing.T) {
	ctx := t.Context()
	a, err := source.Resolve(genericPost + "?a=1&b=2")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ original, target string }{
		{a.URL, a.URL},
		{a.URL, genericPost + "/?a=1&b=2"},
		{a.URL, genericPost + "?b=2&a=1"},
		{a.URL, "https://elsewhere.example/posts/storage?a=1&b=2"},
		{genericPost, a.URL}, // Подмена URL карточки при неизменных ID и ключе.
	} {
		s, _ := jobSource(t)
		_, err := s.Writer.ExecContext(ctx, `INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at)
			VALUES(?,?,?,?,2,'manual',1,1)`, a.ArticleID(), a.Adapter, a.ExternalKey, tc.original)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Enqueue(ctx, a.ArticleID(), "process", 0, 0, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Writer.ExecContext(ctx, `UPDATE jobs SET state='retry_wait',next_at=100,attempts=1,stage='download',redirect_url=?,redirect_hops=1`, tc.target); err != nil {
			t.Fatal(err)
		}
		p, err := readJobs(ctx, s.DB, s.Dir)
		if tc.original != tc.target {
			if err == nil {
				t.Error("принят переход на другой URL", tc)
			}
		} else if err != nil || p.unfinished != 1 || p.jobs[0].redirect != a.URL || p.jobs[0].hops != 1 {
			t.Error("потерян переход", err)
		}
	}
}

func TestJobScheduleAndRetry(t *testing.T) {
	ctx := t.Context()
	s, id := jobSource(t)
	if err := s.EnableSchedule(ctx, store.Schedule{Period: 2, Cap: 5, Zone: "UTC"}, 1); err != nil {
		t.Fatal(err)
	}
	if reason, err := s.Tick(ctx, 120001); err != nil || reason != "empty" {
		t.Fatal(reason, err)
	}
	if _, err := s.Enqueue(ctx, id, "process", 0, 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Writer.ExecContext(ctx, `UPDATE jobs SET state='retry_wait',next_at=199999,attempts=2,stage='download',
		redirect_url='https://habr.com/ru/companies/acme/articles/42/',redirect_hops=1;
		INSERT INTO http_limits VALUES('habr.com',200000,'rate_limit');`); err != nil {
		t.Fatal(err)
	}
	p, err := readJobs(ctx, s.DB, s.Dir)
	if err != nil || p.unfinished != 1 || p.jobs[0].next != 199999 || p.jobs[0].attempts != 2 || len(p.schedules) != 1 || p.schedules[0].NextAt != 240001 || len(p.runs) != 1 || len(p.limits) != 1 || p.limits[0].until != 200000 {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE jobs SET state='cancelled'`,
		`UPDATE jobs SET state='retry_wait',attempts=9`,
		`UPDATE jobs SET attempts=2,redirect_url='https://habr.com/ru/articles/43/',redirect_hops=1`,
		`UPDATE jobs SET redirect_url=NULL,redirect_hops=0; UPDATE schedules SET zone='private-zone'`,
		`UPDATE schedules SET zone='UTC'; UPDATE timer_runs SET first_seq=1`,
	} {
		if _, err := s.Writer.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
		if _, err := readJobs(ctx, s.DB, s.Dir); err == nil || strings.Contains(err.Error(), "private-zone") || strings.Contains(err.Error(), "habr.com") {
			t.Fatal(query, err)
		}
	}
}
