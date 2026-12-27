package worker

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (f *fixture) browser(raw string) int64 {
	f.Helper()
	ctx := f.Context()
	h, err := archive.Put(ctx, f.dir, f.id, "html", "manual", []byte(raw))
	f.check(err)
	var job int64
	f.check(f.Write(ctx, func(tx *sql.Tx) error {
		aid, err := store.InsertArtifact(ctx, tx, h)
		if err != nil {
			return err
		}
		job, err = store.EnqueueTx(ctx, tx, f.id, "browser", aid, 0, f.ms)
		return err
	}))
	return job
}

func badMarkdown(context.Context, *source.Document, string) ([]byte, error) {
	return nil, errors.New("сбой")
}

func TestCheckpointManual(t *testing.T) {
	f := setup(t)
	id := f.browser(page)
	w := New(f.Store, f.client)
	w.convert = badMarkdown
	_, err := w.Once(f.observe(t.Context()))
	f.check(err)
	f.job(id, "failed", 0)
	if e := f.finished("failed", "WARN"); e["reason"] != "convert" {
		t.Fatal("потерян отказ конвертации")
	}
	a := f.current()
	if a.HTML.HTMLOrigin != "manual" || a.MD.ID != 0 || f.number(`SELECT count(*) FROM library WHERE status='html' AND checked_at IS NULL AND has_error=1`) != 1 {
		t.Fatal("потерян исходный HTML")
	}
	f.restart()
	id = f.enqueue("retry")
	f.once()
	f.job(id, "succeeded", 0)
	b := f.current()
	if a.HTML != b.HTML || a.ID == b.ID || b.MD.ID == 0 {
		t.Fatal("нет пары после повтора")
	}
}

func TestBrowserHTMLSourceFailure(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.send = func(*http.Request) (*http.Response, error) { return reply(403, "", ""), nil }
	f.once()
	f.job(id, "failed", 1)
	f.ms = 105000
	f.browser(page)
	f.once()
	a := f.current()
	f.enqueue("images")
	f.once()
	f.enqueue("refresh")
	f.once()
	if f.number(`SELECT count(*) FROM library WHERE status='saved' AND html_origin='manual' AND unavailable_since=100000 AND checked_at=105000 AND has_error=0 AND retry_id=0`) != 1 {
		t.Fatal("отказ сайта повредил ручную копию")
	}
	f.ms = 110000
	forbidden := f.send
	f.send = func(*http.Request) (*http.Response, error) {
		return reply(200, "text/html", strings.ReplaceAll(page, "Заголовок", "Версия Б")), nil
	}
	id = f.enqueue("refresh")
	w := New(f.Store, f.client)
	w.convert = badMarkdown
	_, err := w.Once(t.Context())
	f.check(err)
	f.job(id, "failed", 1)
	if f.current().ID != a.ID || f.number(`SELECT check_error IS NULL AND unavailable_since IS NULL FROM articles`) != 1 {
		t.Fatal("ошибка конвертации заменила пару или потеряла проверку")
	}
	f.ms = 115000
	f.send = forbidden
	f.enqueue("refresh")
	f.once()
	if f.number(`SELECT retry_id FROM library`) != id {
		t.Fatal("потерян повтор конвертации")
	}
	f.send = nil
	id = f.enqueue("retry")
	f.once()
	f.job(id, "succeeded", 0)
	b := f.current()
	if b.Meta.Title != "Версия Б" || b.HTML.HTMLOrigin != "auto" || f.number(`SELECT checked_at=115000 AND unavailable_since=115000 AND retry_id=0 FROM library`) != 1 {
		t.Fatal("повтор изменил сведения сайта")
	}
}

func TestCheckpointDamaged(t *testing.T) {
	f := setup(t)
	f.browser(page)
	f.once()
	a := f.current()
	id := f.enqueue("rebuild")
	f.check(os.WriteFile(filepath.Join(f.dir, a.HTML.Key), []byte("!"), 0600))
	_, err := New(f.Store, f.client).Once(f.observe(t.Context()))
	f.check(err)
	f.job(id, "failed", 0)
	if e := f.finished("failed", "ERROR"); e["reason"] != "corrupt" {
		t.Fatal("не отмечена порча в журнале")
	}
	if f.number(`SELECT status='check' FROM articles`) != 1 {
		t.Fatal("не отмечена порча")
	}
}

func TestPublicationRollback(t *testing.T) {
	f := setup(t)
	f.browser(page)
	f.once()
	a := f.current()
	id := f.browser(strings.ReplaceAll(page, "Заголовок", "Версия Б"))
	_, err := f.Writer.Exec(`CREATE TRIGGER fail_switch BEFORE UPDATE OF current_snapshot_id ON articles BEGIN SELECT RAISE(ABORT,'сбой публикации'); END`)
	f.check(err)

	if _, err = New(f.Store, f.client).Once(f.observe(t.Context())); err == nil {
		t.Fatal("ошибка публикации не остановила обработчик")
	}
	f.finished("storage_error", "ERROR")
	f.job(id, "running", 0)
	if f.current().ID != a.ID || f.number(`SELECT count(*) FROM snapshots`) != 2 {
		t.Fatal("частичная публикация")
	}
	_, err = f.Writer.Exec(`DROP TRIGGER fail_switch`)
	f.check(err)
	f.ms += 60_000
	f.restart()
	f.once()
	f.job(id, "succeeded", 0)
	if f.current().Meta.Title != "Версия Б" {
		t.Fatal("нет новой версии")
	}
}

func TestOldOwner(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	other, err := store.Open(t.Context(), f.dir, false)
	f.check(err)
	t.Cleanup(func() { f.check(other.Close()) })
	f.send = func(*http.Request) (*http.Response, error) {
		f.ms += 60000
		j, err := other.Claim(t.Context(), f.client.Now)
		f.check(err)
		if j.ID != id {
			t.Fatal("не перехвачено")
		}
		return reply(200, "text/html", page), nil
	}

	_, err = New(f.Store, f.client).Once(f.observe(t.Context()))
	f.check(err)
	f.finished("lease_lost", "WARN")
	f.job(id, "running", 1)
	if f.number(`SELECT checked_at IS NULL AND current_snapshot_id IS NULL FROM articles`) != 1 {
		t.Fatal("старый владелец изменил статью")
	}
}

func TestRunShutdown(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	a, err := source.Resolve("https://habr.com/ru/articles/43/")
	f.check(err)
	other, _, err := f.AddArticle(t.Context(), a, f.ms)
	f.check(err)
	next, err := f.Enqueue(t.Context(), other, "process", 0, 0, f.ms)
	f.check(err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.send = func(r *http.Request) (*http.Response, error) {
		cancel()
		return reply(200, "text/html", page), r.Context().Err()
	}
	f.check(New(f.Store, f.client).Run(ctx))
	f.job(id, "succeeded", 1)
	f.job(next, "queued", 0)
}

func TestRedirect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		f.client.Now = time.Now
		start := time.Now()
		id := f.enqueue("process")
		f.client.Policy.MinDelay = 8 * time.Second
		f.client.Policy.MaxDelay = 8 * time.Second
		f.client.Policy.MaxAttempts = 1
		f.send = func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == original {
				resp := reply(302, "", "")
				resp.Header.Set("Location", "/en/articles/42/?key=secret")
				return resp, nil
			}
			if r.URL.String() != "https://habr.com/en/articles/42/" || time.Since(start) != 8*time.Second {
				t.Fatal("неверный переход")
			}
			return reply(200, "text/html", page), nil
		}
		f.once()
		f.job(id, "succeeded", 1)
		if len(f.calls) != 2 {
			t.Fatal("неверное число запросов")
		}
	})
}

func TestRedirectAcrossRestart(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.client.Policy.MaxAttempts = 1
	f.send = func(r *http.Request) (*http.Response, error) {
		_, err := f.Writer.Exec(`UPDATE http_limits SET until=?,reason='rate_limit'`, f.ms+60000)
		f.check(err)
		resp := reply(307, "", "")
		resp.Header.Set("Location", "/en/articles/42/?key=secret")
		return resp, nil
	}
	for hops := 1; hops <= 3; hops++ {
		f.once()
		if f.job(id, "retry_wait", 1) != f.ms+60000 || f.number(`SELECT redirect_hops FROM jobs WHERE redirect_url='https://habr.com/en/articles/42/'`) != int64(hops) {
			t.Fatal("потерян переход")
		}
		f.ms += 60000
		f.restart()
	}
	f.once()
	f.job(id, "failed", 1)
	if len(f.calls) != 4 || f.number(`SELECT redirect_hops FROM jobs`) != 0 {
		t.Fatal("превышен лимит переходов")
	}
}

func TestRedirectRejected(t *testing.T) {
	for _, loc := range []string{"", "/ru/articles/43/", "/../ru/articles/42/", "/%2e/ru/articles/42/", "/./ru/articles/42/", "https://habr.com:443/ru/articles/42/", "http://habr.com/ru/articles/42/", "https://127.0.0.1/ru/articles/42/"} {
		t.Run(loc, func(t *testing.T) {
			f := setup(t)
			id := f.enqueue("process")
			f.send = func(r *http.Request) (*http.Response, error) {
				resp := reply(302, "", "")
				resp.Header.Set("Location", loc)
				return resp, nil
			}
			f.once()
			f.job(id, "failed", 1)
			if len(f.calls) != 1 || f.number(`SELECT source_failure FROM jobs`) != 0 || f.number(`SELECT check_error IS NOT NULL AND unavailable_since IS NULL FROM articles`) != 1 {
				t.Fatal("недопустимый переход")
			}
		})
	}
}

func TestRenewDuringGET(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		f.client.Now = time.Now
		id := f.enqueue("process")
		f.send = func(*http.Request) (*http.Response, error) {
			<-time.After(11 * time.Second)
			want := time.Now().Add(-time.Second).UnixMilli()
			if f.number(`SELECT heartbeat_at FROM worker_status`) != want || f.number(`SELECT lease_until FROM jobs`) != want+60000 {
				t.Fatal("нет сигнала и продления во время GET")
			}
			return reply(200, "text/html", page), nil
		}
		f.once()
		f.job(id, "succeeded", 1)
	})
}

func TestRunShutdownTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		id := f.enqueue("process")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.send = func(r *http.Request) (*http.Response, error) {
			start := time.Now()
			cancel()
			<-r.Context().Done()
			if time.Since(start) != 5*time.Second {
				t.Error("неверный срок остановки")
			}
			return nil, r.Context().Err()
		}

		f.check(New(f.Store, f.client).Run(f.observe(ctx)))
		f.finished("interrupted", "INFO")
		f.job(id, "running", 1)
		if f.number(`SELECT checked_at IS NULL FROM articles`) != 1 {
			t.Fatal("ложный отказ источника")
		}
	})
}

func TestRedirectInterruptedReservation(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.client.Policy.MaxAttempts = 1
	f.send = func(*http.Request) (*http.Response, error) {
		_, err := f.Writer.Exec(`UPDATE http_limits SET until=160000,reason='rate_limit'`)
		f.check(err)
		r := reply(301, "", "")
		r.Header.Set("Location", "/en/articles/42/")
		return r, nil
	}
	f.once()
	f.job(id, "retry_wait", 1)
	f.ms = 160000
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.send = func(r *http.Request) (*http.Response, error) { cancel(); return nil, r.Context().Err() }
	_, err := New(f.Store, f.client).Once(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.restart()
	f.send = nil
	f.ms += 60000
	f.once()
	f.job(id, "failed", 1)
}

func TestPublicationSearch(t *testing.T) {
	f := setup(t)
	_, err := search.Rebuild(t.Context(), f.Store)
	f.check(err)
	id := f.browser(strings.ReplaceAll(page, "Тело публикации", "firstedition"))
	f.once()
	f.job(id, "succeeded", 0)
	first := f.current()
	find := func(q string) []search.Hit {
		t.Helper()
		r, err := search.Find(t.Context(), f.Store, url.Values{"q": {q}})
		f.check(err)
		return r.Hits
	}
	if hits := find("firstedition"); len(hits) != 1 || hits[0].SnapshotID != first.ID {
		t.Fatal("индекс не получил публикацию")
	}
	f.browser(strings.ReplaceAll(page, "Тело публикации", "secondedition"))
	w := New(f.Store, f.client)
	w.convert = badMarkdown
	_, err = w.Once(t.Context())
	f.check(err)
	if len(find("secondedition")) != 0 || len(find("firstedition")) != 1 {
		t.Fatal("неудачная конвертация сменила редакцию в индексе")
	}
	f.enqueue("retry")
	f.once()
	if len(find("secondedition")) != 1 || len(find("firstedition")) != 0 {
		t.Fatal("повтор не заменил текст в индексе")
	}
}

func TestGenericProcessRefreshAndRebuild(t *testing.T) {
	f := setupURL(t, genericURL)
	_, err := search.Rebuild(t.Context(), f.Store)
	f.check(err)
	raw := genericHead + strings.Replace(genericBody, "</div>", `<img src="/diagram.png"><img src="https://cdn.example/a.png"><img src="/diagram.png"></div>`, 1)
	f.send = func(r *http.Request) (*http.Response, error) {
		f.ms += 7000
		if r.URL.String() == "https://notes.example/diagram.png" || r.URL.String() == "https://cdn.example/a.png" {
			return reply(200, "image/png", png), nil
		}
		if r.URL.String() != genericURL {
			t.Fatal("лишний GET", r.URL)
		}
		return reply(200, "text/html", raw), nil
	}
	id := f.enqueue("process")
	f.once()
	f.job(id, "succeeded", 1)
	first := f.current()
	md, err := archive.ReadVerified(t.Context(), f.dir, first.MD)
	f.check(err)
	if first.HTML.HTMLOrigin != "auto" || !strings.Contains(string(md), "Архив проверен") || len(f.calls) != 3 || f.number(`SELECT count(*) FROM images`) != 2 || f.number(`SELECT count(*) FROM jobs WHERE warning IS NOT NULL`) != 0 {
		t.Fatal("нет полной копии с двумя иллюстрациями")
	}
	f.ms += 60_000
	raw = genericHead + `<article class="teaser"><h1>Анонс</h1></article>`
	id = f.enqueue("refresh")
	f.once()
	f.job(id, "failed", 1)
	f.restart()
	card, err := f.Card(t.Context(), f.id)
	f.check(err)
	if card.Address.URL != genericURL || card.CheckError != source.ErrNoContent.Error() || card.UnavailableSince != nil || card.Current.ID != first.ID || len(f.calls) != 4 {
		t.Fatal("анонс изменил копию или доступность оригинала", card.CheckError)
	}
	hits, err := search.Find(t.Context(), f.Store, url.Values{"q": {"Архив проверен"}})
	f.check(err)
	if len(hits.Hits) != 1 || hits.Hits[0].SnapshotID != first.ID {
		t.Fatal("не найден конец статьи")
	}
	f.send = nil
	id = f.enqueue("rebuild")
	f.once()
	f.job(id, "succeeded", 0)
	card, err = f.Card(t.Context(), f.id)
	f.check(err)
	if card.Current.HTML != first.HTML || card.Current.MD.SHA256 != first.MD.SHA256 || card.CheckError != source.ErrNoContent.Error() {
		t.Fatal("пересборка изменила текст или проверку оригинала")
	}
}
