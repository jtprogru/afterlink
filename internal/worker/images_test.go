package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const imageURL = "https://habrastorage.org/a.png"
const png = "\x89PNG\r\n\x1a\nimage"

func illustrated(urls ...string) string {
	var tags strings.Builder
	for _, u := range urls {
		fmt.Fprintf(&tags, `<img src="%s" alt="Схема">`, u)
	}
	return strings.Replace(page, "</div>", tags.String()+"</div>", 1)
}

func imageReply(t *testing.T, url string, status int) transport {
	return func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != url {
			t.Fatal("запрошено не то изображение")
		}
		if status == 200 {
			return reply(200, "image/png", png), nil
		}
		return reply(status, "text/html", ""), nil
	}
}

func (q *publicationQueue) checkImageJob(t *testing.T, incomplete bool, requests int, saved string, urls ...string) {
	t.Helper()
	q.once(t)
	if q.requests != requests || len(q.imageReads) != len(urls) {
		t.Fatal("запросов HTTP и проверок кэша:", q.requests, len(q.imageReads))
	}
	for i, url := range urls {
		if q.imageReads[i] != article.ImageHash(url) {
			t.Fatal("неверный порядок проверки кэша", i)
		}
	}
	if saved == "" && q.saves != 0 || saved != "" && (q.saves != 1 || q.saved != article.ImageHash(saved)) {
		t.Fatal("неверная запись изображения", q.saves, q.saved)
	}
	if q.failure != "" || q.deferred != 0 || q.check != nil || q.incomplete != incomplete || q.raw != nil && q.work.Attempts != 0 {
		t.Fatal("обработка картинок изменила проверку оригинала или потеряла предупреждение", q.log.String())
	}
	level := "INFO"
	if incomplete {
		level = "WARN"
	}
	outcome := "published"
	var snapshot any = 42.0
	if q.work.ImagesOnly {
		outcome, snapshot = "images_done", nil
		if !q.finished || q.checkpoints+q.staged+q.published != 0 {
			t.Fatal("дозагрузка изменила текст или не завершилась")
		}
	} else if q.finished || q.checkpoints != 1 || q.staged != 1 || q.published != 1 {
		t.Fatal("ожидалась одна публикация статьи")
	}
	e := q.finishedEvent(t, outcome, level)
	if (e["images_incomplete"] == true) != incomplete || e["snapshot_id"] != snapshot {
		t.Fatal(e)
	}
}

type damagedImageQueue struct{ *publicationQueue }

func (q damagedImageQueue) CachedImage(_ context.Context, _ store.Publication, hash string) (int64, error) {
	q.imageReads = append(q.imageReads, hash)
	return 0, store.ErrInvalid
}

func TestImages(t *testing.T) {
	raw := illustrated(imageURL, "https://example.org/a", imageURL)
	q := newPublicationQueue(t)
	q.send = func(r *http.Request) (*http.Response, error) {
		if q.requests == 1 && r.URL.String() == original {
			return reply(200, "text/html", raw), nil
		}
		if r.URL.String() != imageURL || q.checkpoints != 1 || len(q.imageReads) != 1 || q.staged != 0 {
			t.Fatal("неверный порядок загрузки статьи и изображения")
		}
		return reply(200, "image/png", png), nil
	}
	q.checkImageJob(t, true, 2, imageURL, imageURL)
	if q.work.Attempts != 1 || strings.Count(string(q.markdown), "![Схема]("+imageURL+")") != 2 {
		t.Fatal("дубликат должен остаться в тексте, но не вызывать повторный GET")
	}

	cached := newPublicationQueue(t)
	cached.work.ImagesOnly, cached.raw, cached.cached = true, []byte(raw), q.saved
	cached.checkImageJob(t, true, 0, "", imageURL)

	rebuild := newPublicationQueue(t)
	rebuild.work.LocalOnly, rebuild.raw = true, []byte(raw)
	rebuild.checkImageJob(t, false, 0, "")
	if !bytes.Equal(rebuild.markdown, q.markdown) {
		t.Fatal("пересборка по сохранённому HTML изменила Markdown")
	}

	// Повреждённый объект в установленной библиотеке — ошибка чтения, не промах кэша.
	damaged := damagedImageQueue{newPublicationQueue(t)}
	damaged.work.ImagesOnly, damaged.raw = true, []byte(raw)
	if taken, err := WorkOnce(damaged.ctx, damaged, damaged.client); !taken || !errors.Is(err, store.ErrInvalid) {
		t.Fatal("потеряна ошибка чтения изображения", taken, err)
	}
	if !slices.Equal(damaged.imageReads, []string{q.saved}) || damaged.finished || damaged.failure != "" || damaged.deferred != 0 ||
		damaged.saves+damaged.requests+damaged.checkpoints+damaged.staged+damaged.published != 0 {
		t.Fatal("после повреждения нельзя перезаписывать картинку или завершать задание")
	}
	damaged.finishedEvent(t, "storage_error", "ERROR")

	refill := newPublicationQueue(t)
	refill.work.ImagesOnly, refill.raw = true, []byte(raw)
	refill.send = imageReply(t, imageURL, 200)
	refill.checkImageJob(t, true, 1, imageURL, imageURL)

	next := newPublicationQueue(t)
	next.raw = []byte(illustrated(imageURL))
	next.send = imageReply(t, imageURL, 404)
	next.checkImageJob(t, true, 1, "", imageURL)
}

func TestGenericImagesFromSavedHTML(t *testing.T) {
	const image = "https://cdn.example/diagram.png"
	raw := []byte(genericHead + strings.Replace(genericBody, "</div>", `<img src="`+image+`"></div>`, 1))
	q := newPublicationQueue(t)
	q.pageURL, q.raw, q.work.LocalOnly = genericURL, raw, true
	q.checkImageJob(t, false, 0, "")
	if !strings.Contains(string(q.markdown), image) {
		t.Fatal("ручная копия потеряла ссылку на изображение")
	}
	for _, tc := range []struct {
		status int
		saved  string
	}{{404, ""}, {200, image}} {
		q := newPublicationQueue(t)
		q.pageURL, q.raw, q.work.ImagesOnly = genericURL, raw, true
		q.send = imageReply(t, image, tc.status)
		q.checkImageJob(t, tc.status == 404, 1, tc.saved, image)
	}
}

func TestImages429(t *testing.T) {
	q := newPublicationQueue(t)
	q.raw = []byte(illustrated(imageURL, imageURL+"2"))
	q.send = func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != imageURL || len(q.imageReads) != 2 {
			t.Fatal("ожидался первый GET после проверки обеих картинок")
		}
		r := reply(429, "", "")
		r.Header.Set("Retry-After", "60")
		return r, nil
	}
	q.checkImageJob(t, true, 1, "", imageURL, imageURL+"2")
	if q.extended != 160_000 {
		t.Fatal("неверный срок паузы после 429", q.extended)
	}
	blocked := newPublicationQueue(t)
	blocked.raw, blocked.work.ImagesOnly, blocked.blocked = q.raw, true, q.extended
	blocked.checkImageJob(t, true, 0, "", imageURL, imageURL+"2")
	if events := blocked.events(t, "outbound.request"); len(events) != 1 || events[0]["reason"] != "waiting_gate" || events[0]["sent"] != false {
		t.Fatal("не проверена пауза перед дозагрузкой", events)
	}
}

func TestImagesLimit(t *testing.T) {
	q := newPublicationQueue(t)
	urls := []string{"https://habrastorage.org.evil.test/invalid", "https://habrastorage.org:888/a"}
	for n := range 101 {
		urls = append(urls, fmt.Sprintf("%s%d", imageURL, n))
	}
	q.raw = []byte(illustrated(urls...))
	q.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != fmt.Sprintf("%s%d", imageURL, q.requests-1) {
			t.Fatal("неверный порядок")
		}
		return reply(404, "", ""), nil
	}
	q.checkImageJob(t, true, 100, "", urls[2:102]...)
}

func TestImagesWriteFailure(t *testing.T) {
	q := newPublicationQueue(t)
	q.raw, q.saveErr = []byte(illustrated(imageURL)), store.ErrDatabase
	q.send = imageReply(t, imageURL, 200)
	if taken, err := WorkOnce(q.ctx, q, q.client); !taken || !errors.Is(err, q.saveErr) {
		t.Fatal("ошибка записи скрыта предупреждением", taken, err)
	}
	if q.claims != 1 || q.work.Attempts != 0 || q.requests != 1 || q.checkpoints != 1 || !slices.Equal(q.imageReads, []string{article.ImageHash(imageURL)}) || q.saves != 1 || q.saved != "" {
		t.Fatal("неверная последовательность записи картинки")
	}
	if q.staged+q.published != 0 || q.finished || q.failure != "" || q.deferred != 0 {
		t.Fatal("после ошибки записи продолжена публикация")
	}
	if e := q.finishedEvent(t, "storage_error", "ERROR"); e["stage"] != "images" || e["reason"] != "database" || e["snapshot_id"] != nil {
		t.Fatal(e)
	}
}

func TestImagesLog(t *testing.T) {
	const privateImage = imageURL + "?v=secret"
	raw := []byte(illustrated(imageURL, imageURL, "http://example.org/private", privateImage))
	addr, err := source.Resolve(original)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.Extract(t.Context(), addr, raw)
	if err != nil {
		t.Fatal(err)
	}
	if urls, found, duplicates, skipped := imageSources(doc, addr); !slices.Equal(urls, []string{imageURL, privateImage}) || found != 4 || duplicates != 1 || skipped != 1 {
		t.Fatal("неверный план изображений", found, duplicates, skipped)
	}
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug} {
		t.Run(level.String(), func(t *testing.T) {
			q := newPublicationQueue(t)
			q.ctx = logging.WithLogger(q.ctx, slog.New(slog.NewJSONHandler(&q.log, &slog.HandlerOptions{Level: level})))
			q.raw = raw
			q.send = func(r *http.Request) (*http.Response, error) {
				if q.requests == 1 && r.URL.String() == imageURL {
					return reply(200, "image/png", png), nil
				}
				if q.requests != 2 || r.URL.String() != privateImage || q.saves != 1 {
					t.Fatal("неверный порядок загрузки изображений")
				}
				return reply(404, "", ""), nil
			}
			q.checkImageJob(t, true, 2, imageURL, imageURL, privateImage)
			text := q.log.String()
			if strings.Count(text, `"level":"INFO"`) != 1 || strings.Count(text, `"level":"WARN"`) != 1 {
				t.Error("ожидались захват и предупреждение об итогах")
			}
			for line := range strings.Lines(text) {
				if strings.Count(line, `"component":`) != 1 || strings.Count(line, `"job_id":`) != 1 || strings.Count(line, `"batch_id":`) != 1 {
					t.Fatal("неверный контекст события")
				}
			}
			for _, private := range []string{"https://", "http://", "habr", "private", "secret", "Заголовок", "token", q.work.Token, string(addr.ArticleID()), `"article"`, "article_id", article.ImageHash(imageURL), article.ImageHash(privateImage)} {
				if strings.Contains(text, private) {
					t.Error("раскрыты личные данные")
				}
			}
			outbound := q.events(t, "outbound.request")
			if level == slog.LevelInfo {
				if len(outbound) != 0 || len(q.events(t, "job.stage")) != 0 {
					t.Fatal("подробности обработки попали в INFO")
				}
				return
			}
			if len(outbound) != 2 || outbound[0]["http_status"] != 200.0 || outbound[1]["http_status"] != 404.0 {
				t.Fatal(outbound)
			}
			for _, e := range outbound {
				if e["level"] != "DEBUG" || e["kind"] != "img" || e["sent"] != true {
					t.Fatal(e)
				}
			}
			stages := q.events(t, "job.stage")
			if strings.Count(text, `"downloaded":`) != 1 || len(stages) != 7 || stages[4]["stage"] != "images" || stages[5]["stage"] != "stage_markdown" || stages[6]["stage"] != "publish" {
				t.Fatal("ожидалась одна сводка изображений до записи Markdown и публикации", stages)
			}
			e := stages[4]
			if e["level"] != "DEBUG" || e["cached"] != 0.0 || e["downloaded"] != 1.0 || e["failed"] != 1.0 || e["skipped"] != 1.0 || e["left"] != 0.0 {
				t.Fatal(e)
			}
		})
	}
}
