package web

import (
	"bytes"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const cardImage = "https://habrastorage.org/files/figure.png"
const cardHTML = `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body"><h1>Раздел</h1><p>Первый текст</p><script>hidden()</script><img src="` + cardImage + `" alt="Схема"></div></article>`

func cardPost(path string, cookie *http.Cookie, token, mode, back string, snapshots ...string) *http.Request {
	v := url.Values{"csrf": {token}, "mode": {mode}}
	if back != "" {
		v.Set("return", back)
	}
	for _, value := range snapshots {
		v.Add("snapshot_id", value)
	}
	r := coreRequest("POST", path+"/jobs", strings.NewReader(v.Encode()))
	r.AddCookie(cookie)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func cardUpload(t *testing.T, path string, cookie *http.Cookie, token, raw, back string, snapshots ...string) *http.Request {
	t.Helper()
	fields := url.Values{"csrf": {token}, "snapshot_id": snapshots}
	if back != "" {
		fields.Set("return", back)
	}
	return cardUploadForm(t, path, cookie, raw, fields)
}

func cardUploadForm(t *testing.T, path string, cookie *http.Cookie, raw string, fields url.Values) *http.Request {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for key, values := range fields {
		for _, value := range values {
			if err := m.WriteField(key, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	f, err := m.CreateFormFile("file", "../../PRIVATE.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	r := coreRequest("POST", path+"/html", &b)
	r.AddCookie(cookie)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return r
}

func cardDocument(t *testing.T, addr source.Address, raw string) (source.Metadata, string) {
	t.Helper()
	doc, err := source.Extract(t.Context(), addr, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	m := doc.Meta
	md, err := article.MarkdownDocument(t.Context(), doc.Body, m.Title, addr.URL, m.Complexity, m.Labels)
	if err != nil {
		t.Fatal(err)
	}
	return m, string(md)
}

func TestComplexityHintIsNotMetadata(t *testing.T) {
	t.Setenv("AFTERLINK_DEFAULT_COMPLEXITY", "  Простой  ")
	s, db, path := cardServer(t, cardURL)
	cookie, token, _ := coreSession(t, s)
	raw := strings.ReplaceAll(cardHTML, `<img src="`+cardImage+`" alt="Схема">`, "")
	db.expect(cardWrite{mode: "browser", html: raw}, 2, nil)
	coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
	m, md := cardDocument(t, db.card.Address, raw)
	if m.Complexity != "" {
		t.Fatalf("сложность источника=%q", m.Complexity)
	}
	v := db.savedPair(m.Title, raw, md)
	db.library.Articles = []store.LibraryRow{{ID: db.card.ID, Seq: 1, URL: cardURL, Adapter: db.card.Address.Adapter,
		Metadata: m, Status: "saved", HTMLID: v.HTML.ID, MDID: v.MD.ID}}
	for _, p := range []string{path, path + "/read", path + "/files/md", "/catalog"} {
		body := coreResponse(t, s, coreRequest("GET", p, nil), 200).Body.String()
		if !strings.Contains(body, "Простой (по умолчанию)") {
			t.Errorf("missing default on %s", p)
		}
	}
}

func TestArticleRoutes(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	id := db.card.ID
	cookie, token, _ := coreSession(t, s)
	for _, bad := range []string{"42", string(id)[:63], string(id) + "0", strings.Repeat("z", 64), strings.ToUpper(string(id)), strings.Repeat("0", 64)} {
		p := "/articles/" + bad
		for _, suffix := range []string{"", "/read", "/files/html", "/assets/no", "/snapshots/1/read"} {
			coreResponse(t, s, coreRequest("GET", p+suffix, nil), 404)
		}
		if bad == strings.Repeat("0", 64) {
			db.expect(cardWrite{id: source.ArticleID(bad), mode: "process"}, 0, store.ErrNotFound)
		}
		coreResponse(t, s, cardPost(p, cookie, token, "process", ""), 404)
		coreResponse(t, s, cardUpload(t, p, cookie, token, cardHTML, ""), 404)
	}
	rejected := actionResult(t, s, cardPost(path, cookie, token, "PRIVATE", ""), 422)
	if rejected.Mode != "" || rejected.JobID != 0 {
		t.Fatal("в наблюдение попал непроверенный режим", rejected.Mode, rejected.JobID)
	}
	coreResponse(t, s, cardPost(path, cookie, token, "browser", ""), 422)
	db.expect(cardWrite{mode: "retry"}, 0, store.ErrInvalid)
	coreResponse(t, s, cardPost(path, cookie, token, "retry", ""), 422)
	coreResponse(t, s, cardPost(path, cookie, token, "process", "//other"), 422)
	back := "/catalog?page=2&q=Go"
	for range 2 {
		db.expect(cardWrite{mode: "process"}, 1, nil)
		var obs RequestObservation
		r := cardPost(path, cookie, token, "process", back)
		w := coreResponse(t, s, r.WithContext(WithObservation(r.Context(), &obs)), 303)
		if obs.Mode != "process" || obs.JobID != 1 || obs.Outcome != "queued" {
			t.Fatal("постановка и повтор должны вернуть номер одного задания", obs.Mode, obs.JobID, obs.Outcome)
		}
		if w.Header().Get("Location") != path+"?return="+url.QueryEscape(back) {
			t.Fatal(w.Header().Get("Location"))
		}
	}
	db.expect(cardWrite{mode: "process"}, 0, store.ErrConflict)
	coreResponse(t, s, cardPost(path, cookie, token, "process", ""), 409)
}

func TestBrowserHTML(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	cookie, token, _ := coreSession(t, s)
	coreResponse(t, s, cardUpload(t, path, cookie, "", cardHTML, ""), 403)
	coreResponse(t, s, cardUpload(t, path, cookie, token, cardHTML, "//other"), 422)
	for _, raw := range []string{"", "https://habr.com/ru/articles/42/", strings.Replace(cardHTML, "42", "43", 1), cardHTML + "\xff", "PK\x03\x04" + cardHTML, "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=a\r\n\r\n--a\r\n" + cardHTML} {
		coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 422)
	}
	back := "/catalog?page=2&q=Go"
	raw := cardHTML + strings.Repeat(" ", 20<<20-len(cardHTML))
	coreResponse(t, s, coreRequest("GET", path+"/read", nil), 404)
	db.expect(cardWrite{mode: "browser", html: raw}, 2, nil)
	w := coreResponse(t, s, cardUpload(t, path, cookie, token, raw, back), 303)
	if w.Header().Get("Location") != path+"?snapshot_id=2&return="+url.QueryEscape(back) {
		t.Fatal(w.Header().Get("Location"))
	}
	db.savedPair("Пример", raw, "# Пример")
	coreResponse(t, s, cardUpload(t, path, cookie, token, cardHTML, ""), 409)
	coreResponse(t, s, coreRequest("GET", path+"/read", nil), 200)
}

func TestSnapshotHistoryReader(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	ctx := t.Context()
	get := func(suffix string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path+suffix, nil), status).Body.String()
	}
	id := db.card.ID
	first := db.savedPair("Первая", cardHTML, "# Первая")
	htmlOnly := first
	htmlOnly.ID, htmlOnly.MD = 1, store.Artifact{}
	db.versions[1] = htmlOnly
	db.card.Current, db.card.History = htmlOnly, []store.Snapshot{htmlOnly}
	db.card.Status, db.card.ManualPair = "html", false
	if card := get("", 200); !strings.Contains(card, "Только HTML") || strings.Contains(card, "Скачать Markdown") {
		t.Fatal(card)
	}
	db.card.Current, db.card.History = first, []store.Snapshot{first, htmlOnly}
	db.card.Status, db.card.ManualPair = "saved", true
	db.withImage, db.imageVersion = first.HTML, 2
	asset := "/assets/1." + article.ImageHash(cardImage)
	query := "snapshot_id=2&return=" + url.QueryEscape("/search?q=Go&page=2")
	reader := get("/read?"+query, 200)
	if !strings.Contains(reader, path+asset) || strings.Contains(reader, "hidden()") || strings.Count(reader, "<h1") != 1 || !strings.Contains(reader, "Первый текст") {
		t.Fatal("reader lost local content or rendered unsafe HTML")
	}
	if !strings.Contains(reader, path+"?"+strings.ReplaceAll(query, "&", "&amp;")+"#history") {
		t.Fatal("reader dropped search context or expected snapshot")
	}
	get("/read?snapshot_id=2&snapshot_id=3", 422)
	get("/read?snapshot_id=9223372036854775808", 422)
	get("/read?snapshot_id=999", 404)
	get("/snapshots/1/read?snapshot_id=2", 422)
	t.Run("одна запись на чтение с картинками", func(t *testing.T) {
		var out bytes.Buffer
		observed := logging.WithLogger(ctx, slog.New(slog.NewTextHandler(&out, nil)))
		h := ObserveHTTP(s)
		coreResponse(t, h, coreRequest("GET", path+"/read?"+query, nil).WithContext(observed), 200)
		for range 20 {
			coreResponse(t, h, coreRequest("GET", path+asset, nil).WithContext(observed), 200)
		}
		if bytes.Count(out.Bytes(), []byte{'\n'}) != 1 || !strings.Contains(out.String(), "action=article.read") || !strings.Contains(out.String(), "snapshot_id=2") || strings.Contains(out.String(), string(id)) {
			t.Fatal("на INFO нужен только итог чтения")
		}
	})
	t.Run("archive system error", func(t *testing.T) {
		db.readErr = store.ErrBucket
		db.imageErr = db.readErr
		defer func() { db.readErr, db.imageErr = nil, nil }()
		for _, suffix := range []string{"", "/read", "/files/md", asset} {
			if obs := actionResult(t, s, coreRequest("GET", path+suffix, nil), 503); obs.Reason != "bucket" {
				t.Fatal("неверная причина отказа", obs.Reason)
			}
		}
	})
	if !strings.Contains(get("", 200), "Сохранена") {
		t.Error("system error marked valid files as damaged")
	}
	get("/snapshots/1/files/md", 404)
	second := store.Snapshot{ID: 3, ArticleID: id, Meta: source.Metadata{Title: "Вторая"},
		HTML: db.artifact(3, "html", "manual", strings.Replace(cardHTML, "Первый текст", "Второй текст", 1)),
		MD:   db.artifact(4, "md", "", "# Вторая")}
	db.card.Current, db.card.Meta = second, second.Meta
	db.card.History = []store.Snapshot{second, first, htmlOnly}
	db.imageVersion, db.imageErr = 3, store.ErrNotFound
	get(asset, 404)
	db.imageVersion, db.imageErr = 2, nil
	get("/snapshots/2"+asset, 200)
	get("/read?snapshot_id=2", 409)
	for _, suffix := range []string{"/snapshots/0/read", "/snapshots/4/read", "/snapshots/1/files/img"} {
		get(suffix, 404)
	}
	if got := get("/snapshots/2/read", 200); !strings.Contains(got, "Первая") || !strings.Contains(got, path+"/snapshots/2"+asset) || strings.Contains(got, "Второй текст") {
		t.Fatal(got)
	}
	if got := get("/read", 200); !strings.Contains(got, "Второй текст") || strings.Contains(got, "<img ") {
		t.Fatal(got)
	}
	card := get("?snapshot_id=2", 200)
	for _, text := range []string{"Редакция изменилась", "Только HTML", "Текущая", "Из браузера", "/snapshots/1/read", "/snapshots/2/files/md", "/snapshots/3/read"} {
		if !strings.Contains(card, text) {
			t.Fatal(text, card)
		}
	}
	w := coreResponse(t, s, coreRequest("GET", path+"/snapshots/2/files/html", nil), 200)
	if w.Body.String() != cardHTML || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Content-Disposition") != fmt.Sprintf(`attachment; filename="%s.html"`, id) {
		t.Fatal(w.Header())
	}
	// Подмена описания HTML не должна открывать доступ к изображению.
	forged := first
	forged.ID, forged.HTML.ID, forged.HTML.Key = 99, 99, "bad.key"
	db.versions[99] = forged
	get("/snapshots/99/assets/99."+article.ImageHash(cardImage), 404)
	get("/snapshots/99/files/html", 409)
	get("/snapshots/99/files/md", 200)
	db.imageErr = store.ErrInvalid
	get("/snapshots/2"+asset, 404)
	delete(db.files, first.HTML)
	get("/snapshots/2/read", 409)
	get("/snapshots/2/files/md", 200)
	if !strings.Contains(get("", 200), "Сохранена") {
		t.Error("history changed current status")
	}
	delete(db.files, second.MD)
	if !strings.Contains(get("", 200), "Требует проверки") {
		t.Error("повреждение Markdown не показано")
	}
	get("/read", 200)
	get("/files/md", 409)
}

func TestArticleCardProvenance(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	db.card.Subscriptions = []store.LibrarySubscription{{ID: 1, Name: "Блог <test>"}, {ID: 2, Name: "Журнал"}}
	body := coreResponse(t, s, coreRequest("GET", path+"?return="+url.QueryEscape("/inbox?page=2"), nil), 200).Body.String()
	for _, want := range []string{"Блог &lt;test&gt;", "Журнал", "/catalog?subscription_id=1", "/catalog?subscription_id=2", "Вручную", `href="/inbox?page=2"`, "Нет данных о проверке"} {
		if strings.Count(body, want) != 1 {
			t.Errorf("expected one %q in article", want)
		}
	}
}

func TestArticleCardRetryBehindSourceFailure(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	cookie, token, _ := coreSession(t, s)
	card := func() string { return coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String() }
	db.expect(cardWrite{mode: "browser", html: cardHTML}, 2, nil)
	coreResponse(t, s, cardUpload(t, path, cookie, token, cardHTML, ""), 303)
	db.savedPair("Пример", cardHTML, "# Пример")
	refuse := func(job int64) {
		t.Helper()
		db.expect(cardWrite{mode: "refresh", snapshot: 2}, job, nil)
		coreResponse(t, s, cardPost(path, cookie, token, "refresh", "", "2"), 303)
		db.card.CheckError = "HTTP 403"
		db.card.Latest = store.CardJob{ID: job, Operation: "refresh", State: "failed", Error: "HTTP 403", SourceFailure: true}
	}
	refuse(3)
	body := card()
	if strings.Contains(body, `role="alert"`) || strings.Contains(body, `id="retry"`) || !strings.Contains(body, "Сохранённая копия доступна") || !strings.Contains(body, "HTTP 403") {
		t.Fatal(body)
	}
	db.expect(cardWrite{mode: "images", snapshot: 2}, 4, nil)
	coreResponse(t, s, cardPost(path, cookie, token, "images", "", "2"), 303)
	db.card.RetryID, db.card.RetryStage, db.card.RetryError = 4, "images", "Ошибка иллюстраций"
	refuse(5)
	body = card()
	if strings.Count(body, `role="alert"`) != 1 || !strings.Contains(body, "Ошибка иллюстраций") || !strings.Contains(body, `name="failed_job_id" value="4"`) {
		t.Fatal(body)
	}
	for _, expected := range []int64{5, 4} {
		form := url.Values{"csrf": {token}, "mode": {"retry"}, "snapshot_id": {"2"}, "failed_job_id": {fmt.Sprint(expected)}}
		r := coreRequest("POST", path+"/jobs", strings.NewReader(form.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		want := cardWrite{mode: "retry", snapshot: 2, failed: expected}
		if expected == 5 {
			db.expect(want, 0, store.ErrConflict)
			coreResponse(t, s, r, 409)
		} else {
			db.expect(want, 6, nil)
			coreResponse(t, s, r, 303)
		}
	}
}

func TestArticleSearchSnapshot(t *testing.T) {
	s, db, path := cardServer(t, cardURL)
	cookie, token, _ := coreSession(t, s)
	const raw = `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body">Первая версия</div></article>`
	db.expect(cardWrite{mode: "browser", html: raw}, 2, nil)
	coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
	first := db.savedPair("Пример", raw, "Первая версия")
	selected := fmt.Sprint(first.ID)
	back := "/search?q=Go&page=2"
	query := "?snapshot_id=" + selected + "&return=" + url.QueryEscape(back)
	get := func(suffix string) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path+suffix, nil), 200).Body.String()
	}
	for _, suffix := range []string{"", "/read"} {
		ordinary, search := get(suffix), get(suffix+query)
		for _, kind := range []string{"html", "md"} {
			latest := `href="` + path + "/files/" + kind + `"`
			pinned := `href="` + path + "/snapshots/" + selected + "/files/" + kind + `"`
			want := pinned
			if suffix == "/read" {
				want = latest
			}
			if !strings.Contains(ordinary, want) || strings.Contains(search, latest) || !strings.Contains(search, pinned) {
				t.Errorf("wrong %s download on %s", kind, suffix)
			}
		}
	}
	if strings.Count(get(query), `name="snapshot_id" value="`+selected+`"`) != 2 {
		t.Error("missing job or upload snapshot field")
	}
	job := func(values ...string) *http.Request { return cardPost(path, cookie, token, "images", back, values...) }
	second := strings.Replace(raw, "Первая", "Вторая", 1)
	upload := func(values ...string) *http.Request {
		return cardUpload(t, path, cookie, token, second, back, values...)
	}
	for _, form := range []func(...string) *http.Request{job, upload} {
		for _, bad := range [][]string{nil, {"0"}, {"9223372036854775808"}, {selected, selected}} {
			coreResponse(t, s, form(bad...), 422)
		}
	}
	db.expect(cardWrite{mode: "images", snapshot: first.ID}, 8, nil)
	if w := coreResponse(t, s, job(selected), 303); w.Header().Get("Location") != path+query {
		t.Fatal("redirect lost search snapshot or return")
	}
	db.expect(cardWrite{mode: "browser", snapshot: first.ID, html: second}, 3, nil)
	if w := coreResponse(t, s, upload(selected), 303); w.Header().Get("Location") != path+"?snapshot_id=3&return="+url.QueryEscape(back) {
		t.Fatal("redirect lost published snapshot or return")
	}
	db.card.Current = store.Snapshot{ID: 3, ArticleID: db.card.ID, Meta: first.Meta,
		HTML: db.artifact(3, "html", "manual", second), MD: db.artifact(4, "md", "", "Вторая версия")}
	db.card.History = []store.Snapshot{db.card.Current, first}
	if got := get("/snapshots/" + selected + "/files/html"); got != raw {
		t.Fatal("old download changed")
	}
	if stale := get(query); strings.Contains(stale, `action="`+path+`/`) || !strings.Contains(stale, "Открыть текущую карточку") {
		t.Error("stale card exposes mutation form or no explicit current link")
	}
	db.expect(cardWrite{mode: "images", snapshot: first.ID}, 0, store.ErrConflict)
	coreResponse(t, s, job(selected), 409)
	coreResponse(t, s, upload(selected), 409)

	// Снимок изменился между проверкой файла и публикацией.
	db.expect(cardWrite{mode: "browser", snapshot: 3, html: second}, 0, store.ErrConflict)
	coreResponse(t, s, upload("3"), 409)
}
