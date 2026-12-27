package worker

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/logging"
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

func TestImages(t *testing.T) {
	f := setup(t)
	id := f.enqueue("process")
	f.send = func(r *http.Request) (*http.Response, error) {
		f.ms += 4200
		switch r.URL.String() {
		case original:
			return reply(200, "text/html", illustrated(imageURL, "https://example.org/a", imageURL)), nil
		case imageURL:
			return reply(200, "image/png", png), nil
		default:
			t.Fatal("недопустимый хост")
			return nil, nil
		}
	}
	f.once()
	f.job(id, "succeeded", 1)
	if len(f.calls) != 2 || f.number(`SELECT count(*) FROM images`) != 1 {
		t.Fatal("неверный план изображений")
	}
	a := f.current()
	j := store.Job{ArticleID: f.id, HTMLID: a.HTML.ID}
	img, mime, err := store.JobImage(t.Context(), f.DB, j, article.ImageHash(imageURL))
	f.check(err)
	if mime != "image/png" {
		t.Fatal(mime)
	}
	send := f.send
	f.send = nil
	id = f.enqueue("images")
	_, err = New(f.Store, f.client).Once(f.observe(t.Context()))
	f.check(err)
	f.job(id, "succeeded", 0)
	f.finished("images_done", "WARN")
	if f.current().ID != a.ID {
		t.Fatal("дозагрузка изменила текст")
	}
	f.check(os.WriteFile(filepath.Join(f.dir, img.Key), []byte("!"), 0600))
	id = f.enqueue("rebuild")
	f.once()
	f.job(id, "succeeded", 0)
	b := f.current()
	if a.HTML != b.HTML || a.MD == b.MD {
		t.Fatal("пересборка не переиспользовала HTML")
	}
	f.send = send
	id = f.enqueue("images")
	f.once()
	f.job(id, "succeeded", 0)
	fixed, _, err := store.JobImage(t.Context(), f.DB, j, article.ImageHash(imageURL))
	f.check(err)
	if fixed.ID == img.ID || f.current().ID != b.ID || len(f.calls) != 3 {
		t.Fatal("не починено новым файлом")
	}
	f.send = func(*http.Request) (*http.Response, error) { return reply(404, "", ""), nil }
	f.browser(illustrated(imageURL))
	f.once()
	if len(f.calls) != 4 || f.number(`SELECT count(*) FROM images WHERE html_id=(SELECT html_id FROM library)`) != 0 {
		t.Fatal("иллюстрация от старой версии")
	}
}

func TestGenericImagesFromSavedHTML(t *testing.T) {
	f := setupURL(t, genericURL)
	const image = "https://cdn.example/diagram.png"
	f.browser(genericHead + strings.Replace(genericBody, "</div>", `<img src="`+image+`"></div>`, 1))
	f.once()
	before := f.current()
	if len(f.calls) != 0 {
		t.Fatal("ручной файл не должен сам инициировать внешний запрос")
	}
	f.send = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != image {
			t.Fatal("при дозагрузке разрешена только картинка")
		}
		if len(f.calls) == 1 {
			return reply(404, "text/html", ""), nil
		}
		return reply(200, "image/png", png), nil
	}
	for i := 1; i <= 2; i++ {
		f.ms += 7000
		id := f.enqueue("images")
		f.once()
		f.job(id, "succeeded", 0)
		if len(f.calls) != i || f.current().ID != before.ID || f.number(`SELECT count(*) FROM jobs WHERE warning IS NOT NULL`) != 1 || f.number(`SELECT count(*) FROM images`) != int64(i-1) {
			t.Fatal("дозагрузка потеряла предупреждение, изменила текст или не сохранила файл", i)
		}
	}
}

func TestImages429(t *testing.T) {
	f := setup(t)
	id := f.browser(illustrated(imageURL, imageURL+"2"))
	f.send = func(*http.Request) (*http.Response, error) {
		r := reply(429, "", "")
		r.Header.Set("Retry-After", "60")
		return r, nil
	}
	f.once()
	f.job(id, "succeeded", 0)
	if len(f.calls) != 1 || f.number(`SELECT warning IS NOT NULL AND source_failure=0 FROM jobs`) != 1 || f.number(`SELECT until FROM http_limits`) != 160000 || f.number(`SELECT status='saved' AND checked_at IS NULL FROM library`) != 1 {
		t.Fatal("429 потерял статью или ограничение")
	}
	f.send = nil
	id = f.enqueue("images")
	f.once()
	f.job(id, "succeeded", 0)
}

func TestImagesLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		f.client.Now = time.Now
		urls := []string{"https://habrastorage.org.evil.test/invalid", "https://habrastorage.org:888/a"}
		for n := range 101 {
			urls = append(urls, fmt.Sprintf("%s%d", imageURL, n))
		}
		id := f.browser(illustrated(urls...))
		f.send = func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != fmt.Sprintf("%s%d", imageURL, len(f.calls)-1) {
				t.Fatal("неверный порядок")
			}
			return reply(404, "", ""), nil
		}
		f.once()
		f.job(id, "succeeded", 0)
		if len(f.calls) != 100 {
			t.Fatalf("изображений: %d", len(f.calls))
		}
	})
}

func TestImagesWriteFailure(t *testing.T) {
	f := setup(t)
	id := f.browser(illustrated(imageURL))
	_, err := f.Writer.Exec(`CREATE TEMP TRIGGER fail_binding BEFORE INSERT ON images BEGIN SELECT RAISE(ABORT,'сбой записи'); END`)
	f.check(err)
	f.send = func(*http.Request) (*http.Response, error) { return reply(200, "image/png", png), nil }
	if _, err = New(f.Store, f.client).Once(t.Context()); err == nil {
		t.Fatal("ошибка записи скрыта предупреждением")
	}
	f.job(id, "running", 0)
	if f.current().MD.ID != 0 || f.number(`SELECT count(*) FROM artifacts WHERE kind='img'`) != 0 {
		t.Fatal("частичная запись")
	}
}

func TestImagesLog(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug} {
		t.Run(level.String(), func(t *testing.T) {
			f := setup(t)
			var logs strings.Builder
			ctx := logging.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: level})))
			id := f.browser(illustrated(imageURL, imageURL, "http://example.org/private", imageURL+"?v=secret"))
			f.send = func(*http.Request) (*http.Response, error) {
				f.ms += 4200
				if len(f.calls) == 1 {
					return reply(200, "image/png", png), nil
				}
				return reply(404, "", ""), nil
			}
			result, err := New(f.Store, f.client).Once(ctx)
			f.check(err)
			if !strings.Contains(result, "Не все изображения скачаны") {
				t.Fatal("потеряно предупреждение в отчёте")
			}
			f.job(id, "succeeded", 0)
			text := logs.String()
			for _, key := range []string{"found=4", "duplicates=1", "skipped=1", "cached=0", "downloaded=1", "failed=1", "left=0", "images_incomplete=true", "outcome=published", fmt.Sprintf("snapshot_id=%d", f.current().ID)} {
				if !strings.Contains(text, key) {
					t.Error("нет поля", key)
				}
			}
			if strings.Count(text, "level=INFO") != 2 || strings.Count(text, "level=WARN") != 1 || strings.Count(text, "downloaded=") != 1 || strings.Count(text, "event=job.finished") != 1 {
				t.Error("ожидались захват, одна сводка и предупреждение об итогах")
			}
			for line := range strings.Lines(text) {
				if strings.Count(line, "component=") != 1 || strings.Count(line, "job_id=") != 1 || strings.Count(line, "batch_id=") != 1 || strings.Contains(line, "image_no=") && !strings.Contains(line, "level=DEBUG") {
					t.Fatal("неверный контекст или уровень события")
				}
			}
			if n := strings.Count(text, "image_no="); level == slog.LevelInfo && n != 0 || level == slog.LevelDebug && n != 2 {
				t.Error("неверное число сообщений о прогрессе", n)
			}
			for _, private := range []string{"https://", "habr", "private", "secret", "Заголовок", "token=", f.dir, string(f.id), "article=", "article_id=", article.ImageHash(imageURL)} {
				if strings.Contains(text, private) {
					t.Error("раскрыты личные данные")
				}
			}
		})
	}
}
