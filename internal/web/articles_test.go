package web

import (
	"bytes"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

const cardImage = "https://habrastorage.org/files/figure.png"
const cardHTML = `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body"><h1>Раздел</h1><p>Первый текст</p><script>hidden()</script><img src="` + cardImage + `" alt="Схема"></div></article>`

func cardFixture(t *testing.T) (*Server, *store.Store, source.ArticleID, string) {
	t.Helper()
	s, db := coreServer(t)
	a, err := source.Resolve("https://habr.com/ru/articles/42/")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := db.AddArticle(t.Context(), a, 1)
	if err != nil {
		t.Fatal(err)
	}
	return s, db, id, "/articles/" + string(id)
}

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

func TestComplexityHintIsNotMetadata(t *testing.T) {
	t.Setenv("AFTERLINK_DEFAULT_COMPLEXITY", "  Простой  ")
	s, db, _, path := cardFixture(t)
	cookie, token, _ := coreSession(t, s)
	raw := strings.ReplaceAll(cardHTML, `<img src="`+cardImage+`" alt="Схема">`, "")
	coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
	if _, err := worker.New(db, s.client).Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "/read", path + "/files/md", "/catalog"} {
		body := coreResponse(t, s, coreRequest("GET", p, nil), 200).Body.String()
		if !strings.Contains(body, "Простой (по умолчанию)") {
			t.Errorf("missing default on %s", p)
		}
	}
	var actual string
	if err := db.DB.QueryRow(`SELECT complexity FROM articles`).Scan(&actual); err != nil || actual != "" {
		t.Fatalf("actual complexity=%q: %v", actual, err)
	}
}

func TestArticleRoutes(t *testing.T) {
	s, db, id, path := cardFixture(t)
	cookie, token, _ := coreSession(t, s)
	for _, bad := range []string{"42", string(id)[:63], string(id) + "0", strings.Repeat("z", 64), strings.ToUpper(string(id)), strings.Repeat("0", 64)} {
		p := "/articles/" + bad
		for _, suffix := range []string{"", "/read", "/files/html", "/assets/no", "/snapshots/1/read"} {
			coreResponse(t, s, coreRequest("GET", p+suffix, nil), 404)
		}
		coreResponse(t, s, cardPost(p, cookie, token, "process", ""), 404)
		coreResponse(t, s, cardUpload(t, p, cookie, token, cardHTML, ""), 404)
	}
	rejected := actionResult(t, s, cardPost(path, cookie, token, "PRIVATE", ""), 422)
	if rejected.Mode != "" || rejected.JobID != 0 {
		t.Fatal("в наблюдение попал непроверенный режим", rejected.Mode, rejected.JobID)
	}
	coreResponse(t, s, cardPost(path, cookie, token, "browser", ""), 422)
	coreResponse(t, s, cardPost(path, cookie, token, "retry", ""), 409)
	coreResponse(t, s, cardPost(path, cookie, token, "process", "//other"), 422)
	var jobs int
	if err := db.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatal(jobs, err)
	}
	back := "/catalog?page=2&q=Go"
	for range 2 {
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
	if err := db.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatal(jobs, err)
	}
}

func TestBrowserHTML(t *testing.T) {
	s, db, id, path := cardFixture(t)
	cookie, token, _ := coreSession(t, s)
	coreResponse(t, s, cardUpload(t, path, cookie, "", cardHTML, ""), 403)
	coreResponse(t, s, cardUpload(t, path, cookie, token, cardHTML, "//other"), 422)
	for _, raw := range []string{"", "https://habr.com/ru/articles/42/", strings.Replace(cardHTML, "42", "43", 1), cardHTML + "\xff", "PK\x03\x04" + cardHTML, "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=a\r\n\r\n--a\r\n" + cardHTML} {
		coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 422)
	}
	back := "/catalog?page=2&q=Go"
	raw := cardHTML + strings.Repeat(" ", 20<<20-len(cardHTML))
	w := coreResponse(t, s, cardUpload(t, path, cookie, token, raw, back), 303)
	if w.Header().Get("Location") != path+"?return="+url.QueryEscape(back) {
		t.Fatal(w.Header().Get("Location"))
	}
	coreResponse(t, s, cardUpload(t, path, cookie, token, cardHTML, ""), 409)
	coreResponse(t, s, coreRequest("GET", path+"/read", nil), 404)
	var origin, op string
	var count, size, attempts int
	if err := db.DB.QueryRow(`SELECT count(*),h.size,h.html_origin,j.operation,j.attempts FROM artifacts h JOIN jobs j ON h.id=j.html_id JOIN articles a ON a.id=j.article_id WHERE a.id=? AND a.current_snapshot_id IS NULL AND a.checked_at IS NULL`, id).Scan(&count, &size, &origin, &op, &attempts); err != nil || count != 1 || size != len(raw) || origin != "manual" || op != "browser" || attempts != 0 {
		t.Fatal(count, size, origin, op, attempts, err)
	}
}

func TestSnapshotHistoryReader(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	get := func(suffix string, status int) string {
		t.Helper()
		return coreResponse(t, s, coreRequest("GET", path+suffix, nil), status).Body.String()
	}
	put := func(kind, origin, raw string) store.Artifact {
		t.Helper()
		a, err := archive.Put(ctx, db.Dir, id, kind, origin, []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	h := put("html", "manual", cardHTML)
	img := put("img", "", "\x89PNG\r\n\x1a\nfixture")
	md := put("md", "", "# Первая")
	publish := func(h, md store.Artifact, title string, first bool) {
		t.Helper()
		if err := db.EnqueueBrowser(ctx, h, 1); err != nil {
			t.Fatal(err)
		}
		job, err := db.Claim(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		h.ID = job.HTMLID
		meta := source.Metadata{Title: title}
		if err = db.Checkpoint(ctx, &job, h, meta, nil); err != nil {
			t.Fatal(err)
		}
		if first {
			if err = db.BindImage(ctx, job, article.ImageHash(cardImage), img, "image/png", nil); err != nil {
				t.Fatal(err)
			}
			if card := get("", 200); !strings.Contains(card, "Только HTML") || strings.Contains(card, "Скачать Markdown") {
				t.Fatal(card)
			}
		}
		if err = db.Publish(ctx, job, md, meta, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	publish(h, md, "Первая", true)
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
		dir := db.Dir
		defer func() { db.Dir = dir }()
		db.Dir = filepath.Join(dir, strings.Repeat("x", 5000)) // ENAMETOOLONG, not a damaged object.
		for _, suffix := range []string{"", "/read", "/files/md", asset} {
			coreResponse(t, s, coreRequest("GET", path+suffix, nil), 500)
		}
	})
	if !strings.Contains(get("", 200), "Сохранена") {
		t.Error("system error marked valid files as damaged")
	}
	get("/snapshots/1/files/md", 404)
	newHTML := put("html", "manual", strings.Replace(cardHTML, "Первый текст", "Второй текст", 1))
	newMD := put("md", "", "# Вторая")
	publish(newHTML, newMD, "Вторая", false)
	get(asset, 404)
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
	// A forged HTML descriptor must not unlock an otherwise valid image binding.
	if _, err := db.Writer.Exec(`INSERT INTO artifacts(id,article_id,kind,key,size,sha256,html_origin)
		SELECT 99,article_id,kind,'bad.key',size,sha256,html_origin FROM artifacts WHERE id=1;
		INSERT INTO images SELECT article_id,99,url_hash,img_id,mime FROM images WHERE html_id=1;
		INSERT INTO snapshots(id,article_id,html_id,md_id,created_at,job_id,metadata)
		SELECT 99,article_id,99,md_id,created_at,job_id,metadata FROM snapshots WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	get("/snapshots/99/assets/99."+article.ImageHash(cardImage), 404)
	get("/snapshots/99/files/html", 409)
	get("/snapshots/99/files/md", 200)
	corrupt := func(a store.Artifact) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(db.Dir, a.Key), []byte("CORRUPT"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	corrupt(img)
	get("/snapshots/2"+asset, 404)
	corrupt(h)
	get("/snapshots/2/read", 409)
	get("/snapshots/2/files/md", 200)
	if !strings.Contains(get("", 200), "Сохранена") {
		t.Error("history changed current status")
	}
	corrupt(newMD)
	if !strings.Contains(get("", 200), "Требует проверки") {
		t.Error("corruption not recorded")
	}
	get("/read", 200)
	get("/files/md", 409)

}

func TestArticleCardProvenance(t *testing.T) {
	s, db, _, path := cardFixture(t)
	_, err := db.Writer.Exec(`INSERT INTO sources(name,home_url) VALUES ('Блог <test>','https://habr.com/'),('Журнал','https://habr.com/');
		INSERT INTO feeds(url) VALUES('https://habr.com/rss/');
		INSERT INTO subscriptions(source_id,feed_id,state) VALUES(1,1,'retired'),(2,1,'active');
		INSERT INTO feed_keys VALUES(1,'a','digest'),(1,'b','digest');
		INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at,article_id) SELECT 'article:'||id,url,1,1,id FROM articles;
		INSERT INTO discovery_origins VALUES(1,1,1,'a',1,1),(1,1,1,'b',1,1),(1,2,1,'b',1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	body := coreResponse(t, s, coreRequest("GET", path+"?return="+url.QueryEscape("/inbox?page=2"), nil), 200).Body.String()
	for _, want := range []string{"Блог &lt;test&gt;", "Журнал", "/catalog?subscription_id=1", "/catalog?subscription_id=2", "Вручную", `href="/inbox?page=2"`, "Нет данных о проверке"} {
		if strings.Count(body, want) != 1 {
			t.Errorf("expected one %q in article", want)
		}
	}
}

func TestArticleCardRetryBehindSourceFailure(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	cookie, token, _ := coreSession(t, s)
	card := func() string { return coreResponse(t, s, coreRequest("GET", path, nil), 200).Body.String() }
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	claim := func() store.Job {
		t.Helper()
		j, err := db.Claim(ctx, nil)
		check(err)
		return j
	}
	coreResponse(t, s, cardUpload(t, path, cookie, token, cardHTML, ""), 303)
	j := claim()
	h, err := store.ArtifactByID(ctx, db.DB, id, j.HTMLID)
	check(err)
	meta := source.Metadata{Title: "Пример"}
	check(db.Checkpoint(ctx, &j, h, meta, nil))
	md, err := archive.Put(ctx, db.Dir, id, "md", "", []byte("# Пример"))
	check(err)
	check(db.Publish(ctx, j, md, meta, "", nil))
	refuse := func() {
		t.Helper()
		coreResponse(t, s, cardPost(path, cookie, token, "refresh", ""), 303)
		j := claim()
		check(db.RecordCheck(ctx, j, "HTTP 403", true, nil))
		check(db.Fail(ctx, j, "HTTP 403", true, nil))
	}
	refuse()
	body := card()
	if strings.Contains(body, `role="alert"`) || strings.Contains(body, `id="retry"`) || !strings.Contains(body, "Сохранённая копия доступна") || !strings.Contains(body, "HTTP 403") {
		t.Fatal(body)
	}
	coreResponse(t, s, cardPost(path, cookie, token, "images", ""), 303)
	images := claim()
	check(db.Stage(ctx, images, "images", nil))
	check(db.Fail(ctx, images, "Ошибка иллюстраций", false, nil))
	refuse()
	body = card()
	if strings.Count(body, `role="alert"`) != 1 || !strings.Contains(body, "Ошибка иллюстраций") || !strings.Contains(body, fmt.Sprintf(`name="failed_job_id" value="%d"`, images.ID)) {
		t.Fatal(body)
	}
	for _, expected := range []int64{images.ID + 1, images.ID} {
		form := url.Values{"csrf": {token}, "mode": {"retry"}, "failed_job_id": {fmt.Sprint(expected)}}
		r := coreRequest("POST", path+"/jobs", strings.NewReader(form.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		status := 303
		if expected != images.ID {
			status = 409
		}
		coreResponse(t, s, r, status)
	}
	if got := claim(); got.Operation != "images" || got.HTMLID != h.ID {
		t.Fatal("wrong retry target")
	}
}

func TestArticleSearchSnapshot(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	cookie, token, _ := coreSession(t, s)
	const raw = `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body">Первая версия</div></article>`
	coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
	work := func() {
		t.Helper()
		if _, err := worker.New(db, s.client).Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	work()
	v, err := store.GetSnapshot(ctx, db.DB, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	selected := fmt.Sprint(v.ID)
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
			if !strings.Contains(ordinary, latest) || strings.Contains(search, latest) || !strings.Contains(search, pinned) {
				t.Errorf("wrong %s download on %s", kind, suffix)
			}
		}
	}
	if strings.Count(get(query), `name="snapshot_id" value="`+selected+`"`) != 2 {
		t.Error("missing job or upload snapshot field")
	}
	job := func(values ...string) *http.Request { return cardPost(path, cookie, token, "images", back, values...) }
	upload := func(values ...string) *http.Request {
		return cardUpload(t, path, cookie, token, strings.Replace(raw, "Первая", "Вторая", 1), back, values...)
	}
	for _, form := range []func(...string) *http.Request{job, upload} {
		for _, bad := range [][]string{nil, {"0"}, {"9223372036854775808"}, {selected, selected}} {
			coreResponse(t, s, form(bad...), 422)
		}
		w := coreResponse(t, s, form(selected), 303)
		if w.Header().Get("Location") != path+query {
			t.Fatal("redirect lost search snapshot or return")
		}
		work()
	}
	if got := get("/snapshots/" + selected + "/files/html"); got != raw {
		t.Fatal("old download changed")
	}
	if stale := get(query); strings.Contains(stale, `action="`+path+`/`) || !strings.Contains(stale, "Открыть текущую карточку") {
		t.Error("stale card exposes mutation form or no explicit current link")
	}
	for _, form := range []func(...string) *http.Request{job, upload} {
		coreResponse(t, s, form(selected), 409)
	}
	var total int
	if err := db.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&total); err != nil || total != 3 {
		t.Fatal("stale post enqueued work", total, err)
	}

	// Publish a new revision between upload validation and the enqueue transaction.
	current, err := store.GetSnapshot(ctx, db.DB, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time {
		if _, err := db.Enqueue(ctx, id, "rebuild", 0, 0, 1); err != nil {
			t.Fatal(err)
		}
		work()
		return time.Now()
	}
	coreResponse(t, s, upload(fmt.Sprint(current.ID)), 409)
	if err := db.DB.QueryRow(`SELECT count(*) FROM artifacts WHERE kind='html'`).Scan(&total); err != nil || total != 2 {
		t.Fatal("racing upload stored a descriptor", total, err)
	}
}
