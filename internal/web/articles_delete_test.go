package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type articleDeleteSpy struct {
	Reader
	Intake
	processingStore
	card                   store.ArticleCard
	processing             store.Processing
	enabled, requireSeq    bool
	calls                  int
	id                     source.ArticleID
	seq, snapshot, lastJob int64
	err                    error
}

func (d *articleDeleteSpy) Library(context.Context) (store.Library, error) {
	return store.Library{}, nil
}

func (d *articleDeleteSpy) Card(context.Context, source.ArticleID) (store.ArticleCard, error) {
	return d.card, nil
}

func (d *articleDeleteSpy) ReadArtifact(context.Context, store.Artifact) ([]byte, error) {
	return []byte(cardHTML), nil
}

func (d *articleDeleteSpy) Processing(context.Context, int64, int64) (store.Processing, error) {
	return d.processing, nil
}

func (d *articleDeleteSpy) ArticleTarget(context.Context, source.ArticleID) (source.Address, int64, bool, error) {
	return d.card.Address, d.card.Current.ID, d.card.Busy, nil
}

func (d *articleDeleteSpy) QueueArticle(_ context.Context, _ source.ArticleID, _ string, _, _ int64, seq ...int64) (int64, error) {
	if !d.enabled && !d.requireSeq && len(seq) == 0 {
		return 77, nil
	}
	if len(seq) != 1 || seq[0] != d.card.Seq {
		return 0, store.ErrConflict
	}
	return 77, nil
}

func (d *articleDeleteSpy) QueueRebuild(ctx context.Context, id source.ArticleID, expected int64, seq ...int64) (int64, error) {
	return d.QueueArticle(ctx, id, "rebuild", 0, expected, seq...)
}

func (d *articleDeleteSpy) SaveBrowserHTML(ctx context.Context, id source.ArticleID, expected int64, _ []byte, seq ...int64) (int64, error) {
	_, err := d.QueueArticle(ctx, id, "browser", 0, expected, seq...)
	return 1, err
}

func (d *articleDeleteSpy) RequiresArticleSeq() bool { return d.requireSeq }
func (d *articleDeleteSpy) DeletionEnabled() bool    { return d.enabled }

func (d *articleDeleteSpy) DeleteArticle(_ context.Context, id source.ArticleID, seq, snapshot, lastJob int64) error {
	d.calls++
	d.id, d.seq, d.snapshot, d.lastJob = id, seq, snapshot, lastJob
	return d.err
}

func deleteFixture(t *testing.T, enabled bool) (*Server, *articleDeleteSpy, string) {
	t.Helper()
	addr, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	d := &articleDeleteSpy{enabled: enabled, card: store.ArticleCard{ID: addr.ArticleID(), Address: addr, Seq: 9, Status: "waiting"}}
	s, err := newServer(d, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	s.intake, s.direct, s.processing, s.actions = d, &directFeedSpy{}, d, d
	if _, err := s.routes(); err != nil {
		t.Fatal(err)
	}
	return s, d, "/articles/" + string(d.card.ID)
}

func deleteRequest(path string, cookie *http.Cookie, body string) *http.Request {
	r := coreRequest("POST", path+"/delete", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	return r
}

const deleteFields = "confirm=1&seq=9&snapshot_id=0&last_job_id=0"

func TestDeleteArticlePermissionAndForm(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		s, d, path := deleteFixture(t, enabled)
		cookie, csrf, _ := coreSession(t, s)
		card := func(suffix string) string { return processingGet(t, s, cookie, path+suffix, "", 200).Body.String() }
		body := card("?return=" + url.QueryEscape("/catalog?missing=1"))
		if !enabled {
			if strings.Contains(body, "delete-article") || strings.Contains(body, path+"/delete") || strings.Contains(body, `name="seq"`) {
				t.Fatal("удаление без разрешения")
			}
			coreResponse(t, s, deleteRequest(path, cookie, "csrf="+csrf+"&"+deleteFields), 404)
			continue
		}
		coreResponse(t, s, coreRequest("GET", path+"/delete", nil), 405)
		_, section, ok := strings.Cut(body, `<details id="delete-article"`)
		form, _, _ := strings.Cut(section, `</details>`)
		if !ok || d.calls != 0 {
			t.Fatal("нет секции удаления или просмотр вызвал удаление")
		}
		for _, want := range []string{
			`method="post" action="` + path + `/delete"`, `name="csrf" value="` + csrf + `"`, `name="return" value="/catalog?missing=1"`,
			`name="seq" value="9"`, `name="snapshot_id" value="0"`, `name="last_job_id" value="0"`, `type="checkbox" name="confirm" value="1" required`,
			"сама ссылка", "все версии", "файлы", "изображения", "история заданий", "связанная находка", "резервные копии", "Отменить удаление нельзя",
		} {
			if !strings.Contains(form, want) {
				t.Errorf("в секции удаления нет %q", want)
			}
		}
		d.card.Busy, d.card.Latest.ResumeUpload = true, true
		body = card("")
		if strings.Contains(body, "delete-article") || !strings.Contains(body, `name="seq" value="9"`) {
			t.Fatal("для занятой статьи нужна привязка повтора загрузки без формы удаления")
		}
		d.card.Busy, d.card.Latest.ResumeUpload = false, false
		d.card.Current.ID, d.card.Latest.ID = 7, 12
		d.card.History = []store.Snapshot{{ID: 6}, d.card.Current}
		if strings.Contains(card("?snapshot_id=6"), "delete-article") {
			t.Fatal("показано удаление изменившейся статьи")
		}
		_, section, _ = strings.Cut(card(""), `<details id="delete-article"`)
		if !strings.Contains(section, `name="snapshot_id" value="7"`) || !strings.Contains(section, `name="last_job_id" value="12"`) {
			t.Fatal("нет текущего снимка или последнего задания")
		}
	}
}

func TestArticleActionsAfterReaddition(t *testing.T) {
	for _, state := range []string{"disabled", "enabled", "withoutPermission"} {
		s, d, path := deleteFixture(t, state == "enabled")
		d.requireSeq = state == "withoutPermission"
		cookie, csrf, _ := coreSession(t, s)
		if d.requireSeq {
			body := processingGet(t, s, cookie, path, "", 200).Body.String()
			if strings.Contains(body, "delete-article") || strings.Count(body, `name="seq" value="9"`) != 2 {
				t.Fatal("при снятии прав нужны формы с seq без кнопки удаления")
			}
		}
		d.card.Seq = 10
		post := func(mode string, status int, seq ...string) {
			t.Helper()
			v := url.Values{"csrf": {csrf}, "seq": seq}
			if mode == "browser" {
				obs := actionResult(t, s, cardUploadForm(t, path, cookie, cardHTML, v), status)
				if status == 303 && (obs.Outcome != "published" || obs.SnapshotID != 1 || obs.JobID != 0) {
					t.Fatal("немедленная публикация", obs.Outcome, obs.SnapshotID, obs.JobID)
				}
				return
			}
			v.Set("mode", mode)
			if mode == "retry" {
				v.Set("failed_job_id", "12")
			}
			if mode == "rebuild" || mode == "images" {
				v.Set("snapshot_id", "7")
			}
			r := coreRequest("POST", path+"/jobs", strings.NewReader(v.Encode()))
			r.AddCookie(cookie)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			obs := actionResult(t, s, r, status)
			if status == 303 && (obs.Outcome != "queued" || obs.JobID != 77 || obs.Mode != mode) {
				t.Fatal("постановка задания", obs.Outcome, obs.JobID, obs.Mode)
			}
		}
		for _, mode := range []string{"process", "refresh", "retry", "images", "rebuild", "browser"} {
			if state == "disabled" {
				post(mode, 303)
				post(mode, 422, "9")
				continue
			}
			for _, invalid := range [][]string{nil, {"0"}, {"09"}, {"9", "9"}} {
				post(mode, 422, invalid...)
			}
			post(mode, 409, "9")
			post(mode, 303, "10")
		}
	}
}

func TestDeleteArticlePost(t *testing.T) {
	s, d, path := deleteFixture(t, true)
	cookie, csrf, _ := coreSession(t, s)
	post := func(fields string, status int) string {
		t.Helper()
		var obs RequestObservation
		r := deleteRequest(path, cookie, "csrf="+csrf+"&"+fields)
		w := coreResponse(t, s, r.WithContext(WithObservation(r.Context(), &obs)), status)
		if want := map[int]string{303: "deleted", 503: "cleanup_pending"}[status]; want != "" && obs.Outcome != want {
			t.Fatal("итог удаления", obs.Outcome, want)
		}
		if status == 303 {
			return w.Header().Get("Location")
		}
		return w.Body.String()
	}
	coreResponse(t, s, deleteRequest(path, cookie, deleteFields), 403)
	post(deleteFields+"&csrf="+csrf, 403)
	coreResponse(t, s, deleteRequest("/articles/42", cookie, "csrf="+csrf+"&"+deleteFields), 404)
	for _, field := range strings.Split(deleteFields, "&") {
		post(strings.Replace(deleteFields, field, "", 1), 422)
		post(deleteFields+"&"+field, 422)
	}
	for _, invalid := range []string{"confirm=0", "seq=0", "seq=01", "snapshot_id=-1", "snapshot_id=00", "last_job_id=", "last_job_id=9223372036854775808"} {
		key, _, _ := strings.Cut(invalid, "=")
		v, _ := url.ParseQuery(deleteFields)
		v.Del(key)
		post(v.Encode()+"&"+invalid, 422)
	}
	for _, extra := range []string{"extra=1", "return=//example.org", "return=/catalog&return=/catalog", "return=/catalog?missing=0"} {
		post(deleteFields+"&"+extra, 422)
	}
	if d.calls != 0 {
		t.Fatal("некорректная форма дошла до удаления")
	}
	if got := post(deleteFields, 303); got != "/catalog" || d.calls != 1 || d.id != d.card.ID || d.seq != 9 || d.snapshot != 0 || d.lastJob != 0 {
		t.Fatal("удаление без снимка и заданий", got)
	}
	if got := post(deleteFields+"&return=/processing", 303); got != "/catalog" {
		t.Fatal("возврат после удаления вне каталога", got)
	}
	fields := "confirm=1&seq=9&snapshot_id=7&last_job_id=12"
	if got := post(fields+"&return="+url.QueryEscape("/catalog?page=2&missing=1#articles"), 303); got != "/catalog?missing=1" || d.snapshot != 7 || d.lastJob != 12 {
		t.Fatal("удаление с проверкой версии и возвратом в выборку", got)
	}
	d.err = store.ErrConflict
	post(fields, 409)
	d.err = store.ErrNotFound
	post(fields, 404)
	d.err = fmt.Errorf("PRIVATE: %w", store.ErrCleanupPending)
	body := post(fields, 503)
	if !strings.Contains(body, "Ссылка удалена") || !strings.Contains(body, "удаление файлов не подтверждено") || !strings.Contains(body, "при следующем запуске сервера") || strings.Contains(body, "PRIVATE") {
		t.Fatal("нет пояснения об отложенной очистке или показана внутренняя ошибка")
	}
}

func TestMissingCopyArticle(t *testing.T) {
	s, d, path := deleteFixture(t, true)
	cookie, _, _ := coreSession(t, s)
	back := "/catalog?missing=1&page=2"
	d.card.MissingCopy, d.card.RetryID, d.card.RetryStage = true, 11, "download"
	d.card.Latest = store.CardJob{ID: 12, State: "cancelled"}
	body := processingGet(t, s, cookie, withReturn(path, back), "", 200).Body.String()
	for _, want := range []string{
		"Недоступна без копии", "Ссылка сохранена отдельно", `href="/catalog?missing=1&amp;page=2"`, `name="return" value="/catalog?missing=1&amp;page=2"`,
		`name="failed_job_id" value="11"`, `name="last_job_id" value="12"`, `id="reload"`, `id="upload-html"`, `href="/processing#job-12"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("в карточке нет %q", want)
		}
	}
	if strings.Count(body, `name="seq" value="9"`) != 4 {
		t.Fatal("нужен seq для повтора, обновления, загрузки HTML и удаления")
	}
	if strings.Contains(body, ">Ожидает<") {
		t.Fatal("отложенная ссылка выглядит как ожидающая")
	}
}

func TestMissingCopyProcessing(t *testing.T) {
	s, d, _ := deleteFixture(t, true)
	cookie, _, _ := coreSession(t, s)
	d.processing.Counts = map[string]int{"failed": 1}
	d.processing.History = []store.Batch{{ID: 3, State: "done", Kind: "single", Failed: 1, Jobs: []store.BatchJob{{ID: 11, State: "failed", Error: "HTTP 404"}}}}
	d.processing.Preview = store.BatchPreview{Count: 1, Mixed: true, Missing: 1}
	w := processingGet(t, s, cookie, "/processing", "", 200)
	body := w.Body.String()
	_, retries, _ := strings.Cut(body, `<div id="retries" data-live>`)
	retries, _, _ = strings.Cut(retries, "</div>")
	if !strings.Contains(retries, `href="/catalog?missing=1">Недоступны без копии: 1`) || strings.Contains(retries, `name="retry"`) {
		t.Fatal("нет перехода к отдельной выборке без массовых повторов")
	}
	for _, want := range []string{`id="batch-excluded" data-live`, `id="start-batch"`, `href="/processing?status=failed">Неудачные задания <span>1</span>`, `id="job-11"`, "HTTP 404"} {
		if !strings.Contains(body, want) {
			t.Errorf("в обработке нет %q", want)
		}
	}
	d.processing.Preview.Missing, d.processing.Preview.Failed = 0, 1
	w = processingGet(t, s, cookie, "/processing", w.Header().Get("ETag"), 200)
	if strings.Contains(w.Body.String(), "/catalog?missing=1") || !strings.Contains(w.Body.String(), "с ошибками — 1") {
		t.Fatal("не обновлены исключения")
	}
	processingGet(t, s, cookie, "/processing", w.Header().Get("ETag"), 304)
}
