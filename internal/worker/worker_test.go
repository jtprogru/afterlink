package worker

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestCheckpointManual(t *testing.T) {
	// В списке без li есть текст для извлечения, но нет содержимого для Markdown.
	raw := strings.NewReplacer("<p>", "<ul>", "</p>", "</ul>").Replace(page)
	q := newPublicationQueue(t)
	q.work.LocalOnly, q.raw = true, []byte(raw)
	q.once(t)
	e := q.finishedEvent(t, "failed", "WARN")
	if e["reason"] != "convert" || q.failure != "convert" || q.failures != 1 || q.check != nil ||
		q.checkpoints != 1 || string(q.html) != raw || q.meta.Title != "Заголовок" || q.requests+q.staged+q.published != 0 {
		t.Fatal("до ошибки преобразования нужно сохранить только HTML", e)
	}
}

func TestBrowserHTMLSourceFailure(t *testing.T) {
	q := newPublicationQueue(t)
	q.send = retryResponse(403, "")
	q.once(t)
	if q.requests != 1 || q.failures != 1 || q.failure != "unavailable" || q.check == nil ||
		*q.check != (store.PageCheck{Message: "HTTP 403", Unavailable: true}) || q.checkpoints+q.staged+q.published != 0 {
		t.Fatal("отказ сайта не должен заменять копию", q.check)
	}
	local := newPublicationQueue(t)
	local.raw = []byte(strings.Replace(illustrated(imageURL), "Заголовок", "Версия Б", 1))
	local.work.LocalOnly = true
	local.once(t)
	if local.checkpoints != 1 || local.staged != 1 || local.published != 1 || local.meta.Title != "Версия Б" ||
		!strings.HasPrefix(string(local.markdown), "# Версия Б\n") || local.requests+local.defers+local.failures+len(local.imageReads) != 0 {
		t.Fatal("локальная обработка не должна проверять сайт", local.log.String())
	}
}

func TestCheckpointDamaged(t *testing.T) {
	q := newPublicationQueue(t)
	q.work.LocalOnly = true
	q.once(t)
	e := q.finishedEvent(t, "failed", "ERROR")
	if e["reason"] != "corrupt" || q.failure != "corrupt" || q.failures != 1 || q.check != nil ||
		q.requests+q.defers+q.checkpoints+q.staged+q.published != 0 {
		t.Fatal("потеря HTML не разрешает GET или публикацию", e)
	}
}

func TestPublicationRollback(t *testing.T) {
	q := newPublicationQueue(t)
	q.raw = []byte(strings.Replace(page, "Заголовок", "Версия Б", 1))
	q.transitionErr = errors.New("сбой публикации: rollback")
	if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, q.transitionErr) {
		t.Fatal("потеряна ошибка публикации", taken, err)
	}
	e := q.finishedEvent(t, "storage_error", "ERROR")
	if e["stage"] != "publish" || e["snapshot_id"] != nil || q.checkpoints != 1 || q.staged != 1 || q.published != 1 || q.defers+q.failures != 0 {
		t.Fatal("ложный итог при ошибке публикации", e)
	}
	next := newPublicationQueue(t)
	next.raw = q.html
	next.work.Token = "new-owner"
	next.once(t)
	if e := next.finishedEvent(t, "published", "INFO"); e["snapshot_id"] != 42.0 || next.published != 1 || next.meta.Title != "Версия Б" || !bytes.Equal(q.markdown, next.markdown) {
		t.Fatal("повтор не опубликовал ту же версию", e)
	}
}

func TestOldOwner(t *testing.T) {
	q := newPublicationQueue(t)
	q.send = func(*http.Request) (*http.Response, error) {
		q.checkpointErr = store.ErrLease
		return reply(200, "text/html", page), nil
	}
	if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, store.ErrLease) {
		t.Fatal("не замечена потеря аренды", taken, err)
	}
	e := q.finishedEvent(t, "lease_lost", "WARN")
	if e["stage"] != "checkpoint" || q.requests != 1 || q.checkpoints != 1 || q.check != nil || q.staged+q.published+q.defers+q.failures != 0 {
		t.Fatal("старый владелец продолжил работу", e)
	}
}

func TestGenericProcessRefreshAndRebuild(t *testing.T) {
	q := newPublicationQueue(t)
	q.pageURL = genericURL
	raw := genericHead + strings.Replace(genericBody, "</div>", `<img src="/diagram.png"><img src="https://cdn.example/a.png"><img src="/diagram.png"></div>`, 1)
	urls := []string{genericURL, "https://notes.example/diagram.png", "https://cdn.example/a.png"}
	q.send = func(r *http.Request) (*http.Response, error) {
		if q.requests > len(urls) || r.URL.String() != urls[q.requests-1] {
			t.Fatal("лишний GET или неверный порядок", r.URL)
		}
		if q.requests == 1 {
			return reply(200, "text/html", raw), nil
		}
		return reply(200, "image/png", png), nil
	}
	q.once(t)
	if q.checkpoints != 1 || string(q.html) != raw || !strings.Contains(string(q.markdown), "Архив проверен") || q.requests != 3 || q.saves != 2 || q.incomplete || q.published != 1 {
		t.Fatal("нет полной копии с двумя иллюстрациями", q.log.String())
	}
	refresh := newPublicationQueue(t)
	refresh.pageURL = genericURL
	refresh.send = func(*http.Request) (*http.Response, error) {
		return reply(200, "text/html", genericHead+`<article class="teaser"><h1>Анонс</h1></article>`), nil
	}
	refresh.once(t)
	if refresh.requests != 1 || refresh.failure != "extract" || refresh.check == nil || *refresh.check != (store.PageCheck{Message: source.ErrNoContent.Error()}) || refresh.checkpoints+refresh.staged+refresh.published != 0 {
		t.Fatal("анонс изменил копию или доступность оригинала", refresh.check)
	}
	rebuild := newPublicationQueue(t)
	rebuild.work.LocalOnly, rebuild.pageURL, rebuild.raw = true, genericURL, q.html
	rebuild.once(t)
	if rebuild.published != 1 || !bytes.Equal(q.markdown, rebuild.markdown) || rebuild.check != nil || rebuild.requests+rebuild.saves+len(rebuild.imageReads) != 0 {
		t.Fatal("пересборка изменила текст или проверила сайт")
	}
}
