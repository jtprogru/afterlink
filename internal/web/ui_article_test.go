package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

const articleAPI = "/api/ui/v1"

func articleSession(t *testing.T, s *Server) func(*http.Request, int) *httptest.ResponseRecorder {
	t.Helper()
	w := coreResponse(t, s, coreRequest("GET", articleAPI+"/bootstrap", nil), 200)
	var b struct{ CSRF string }
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	c := w.Result().Cookies()[0]
	return func(r *http.Request, status int) *httptest.ResponseRecorder {
		t.Helper()
		r.Header.Del("Cookie")
		r.AddCookie(c)
		r.Header.Set("Origin", "http://"+coreHost)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-CSRF-Token", b.CSRF)
		if r.Method == "POST" && r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		return coreResponse(t, s, r, status)
	}
}

func TestUIArticleHistory(t *testing.T) {
	s, d, path := deleteFixture(t, true)
	call := articleSession(t, s)
	get := func(q string, status int) string {
		t.Helper()
		return call(coreRequest("GET", articleAPI+path+q, nil), status).Body.String()
	}
	for _, q := range []string{"?size=11", "?page=0", "?page=1&page=2", "?snapshot=0", "?other=1"} {
		get(q, 422)
	}
	get("?snapshot=1", 404)
	const base int64 = 9007199254740992
	for _, count := range []int{0, 1, 9, 10, 11, 25} {
		d.card.History = nil
		for i := count; i > 0; i-- {
			d.card.History = append(d.card.History, store.Snapshot{ID: base + int64(i), CreatedAt: 1, HTML: store.Artifact{ID: 12, Key: "PRIVATE", SHA256: "PRIVATE"}})
		}
		if count > 0 {
			d.card.Current = d.card.History[0]
		}
		seen := 0
		for page := 1; ; page++ {
			body := get(fmt.Sprintf("?page=%d&size=10", page), 200)
			var p struct {
				Screen string
				Data   struct {
					Current *struct{ ID string }
					History []struct{ ID string }
					Paging  struct {
						Page, Size, Total int
						HasNext           bool
					}
				}
			}
			if err := json.Unmarshal([]byte(body), &p); err != nil || p.Screen != "article" || strings.Contains(body, "PRIVATE") || p.Data.History == nil {
				t.Fatal(body, err)
			}
			if count > 0 && (p.Data.Current == nil || p.Data.Current.ID != fmt.Sprint(base+int64(count))) {
				t.Fatal(body)
			}
			pg := p.Data.Paging
			if pg.Page != page || pg.Size != 10 || pg.Total != count || len(p.Data.History) != min(count-seen, 10) {
				t.Fatal(body)
			}
			for _, v := range p.Data.History {
				if v.ID != fmt.Sprint(base+int64(count-seen)) {
					t.Fatal(body)
				}
				seen++
			}
			if !pg.HasNext {
				break
			}
		}
		if seen != count {
			t.Fatal(seen, count)
		}
	}
	for _, q := range []string{"?size=10&page=200", "?size=10&snapshot=9007199254740993"} {
		if body := get(q, 200); !strings.Contains(body, `"Page":3`) {
			t.Fatal(body)
		}
	}
	if body := get("?snapshot_id=9007199254740993", 200); !strings.Contains(body, `"Changed":true`) || strings.Contains(body, `"CanDelete":true`) {
		t.Fatal(body)
	}
}

func TestUIArticleUploadAndReader(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	session := articleSession(t, s)
	var obs RequestObservation
	call := func(r *http.Request, status int) *httptest.ResponseRecorder {
		t.Helper()
		obs = RequestObservation{}
		return session(r.WithContext(WithObservation(r.Context(), &obs)), status)
	}
	upload := func(path, raw, version string, status int, code string) {
		t.Helper()
		r := cardUploadForm(t, articleAPI+path, &http.Cookie{Name: "test", Value: "1"}, raw, url.Values{"snapshot_id": {version}})
		w := call(r, status)
		if status == 422 && obs.Reason != code {
			t.Fatal("причина отказа HTML", obs.Reason, code)
		}
		var resp struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Error.Code != code || (status != 200 && resp.Error.Message == "") || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Fatalf("%s: %s (%v)", code, w.Body.String(), err)
		}
	}
	get := func(suffix string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return call(coreRequest("GET", articleAPI+path+suffix, nil), status)
	}
	post := func(fields string, status int) {
		t.Helper()
		call(coreRequest("POST", articleAPI+path+"/jobs", strings.NewReader(fields)), status)
	}
	if body := get("", 200).Body.String(); !strings.Contains(body, "Статья №1") {
		t.Error(body)
	}
	get("/read?extra=1", 422)
	get("/files/html?page=1", 422)
	post("mode=process", 422)
	post("mode=retry&snapshot_id=0", 422)
	raw := strings.Replace(cardHTML, "Первый текст", `Первый текст<a href="#foot">1</a><span id="foot">Сноска</span><img src="https://outside.invalid/" onerror="hidden()"><iframe src="https://outside.invalid/"></iframe>`, 1)
	upload(path, raw, "0", 200, "")
	if obs.JobID == 0 || obs.Mode != "browser" || obs.Outcome != "queued" || obs.SnapshotID != 0 {
		t.Fatal("загрузка HTML в SQLite", obs.JobID, obs.Mode, obs.Outcome, obs.SnapshotID)
	}
	uploadID := obs.JobID
	post("mode=process&snapshot_id=0", 409)
	if obs.JobID != 0 || obs.Mode != "process" || obs.Outcome == "queued" || obs.Reason == "snapshot_changed" {
		t.Fatal("конфликт при постановке", obs.JobID, obs.Mode, obs.Outcome, obs.Reason)
	}
	job, err := db.Claim(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if job.ID != uploadID {
		t.Fatal("номер задания загрузки", uploadID, job.ID)
	}
	h, err := store.ArtifactByID(ctx, db.DB, id, job.HTMLID)
	if err != nil {
		t.Fatal(err)
	}
	meta := source.Metadata{Title: "Первая"}
	if err = db.Checkpoint(ctx, &job, h, meta, nil); err != nil {
		t.Fatal(err)
	}
	img, err := archive.Put(ctx, db.Dir, id, "img", "", []byte("\x89PNG\r\n\x1a\nfixture"))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.BindImage(ctx, job, article.ImageHash(cardImage), img, "image/png", nil); err != nil {
		t.Fatal(err)
	}
	md, err := archive.Put(ctx, db.Dir, id, "md", "", []byte("# Первая"))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Publish(ctx, job, md, meta, "", nil); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ raw, code string }{
		{"\xffPRIVATE", "html_utf8"},
		{"\xff\xfe<\x00", "html_utf8"},
		{"7z\xbc\xaf\x27\x1c", "html_format"},
		{cardHTML + "\xffPRIVATE", "html_utf8"},
		{"PK\x03\x04\xffPRIVATE", "html_format"},
		{"PRIVATE.txt", "html_format"},
		{"<p>PRIVATE</p>", "html_unverified"},
		{strings.Replace(cardHTML, "42", "43", 1), "html_mismatch"},
		{`<article data-article-id="42"><h1>PRIVATE</h1><div id="post-content-body"> </div></article>`, "html_empty"},
		{strings.Repeat("<div>", 150), "html_limit"},
	} {
		upload(path, test.raw, "2", 422, test.code)
	}
	upload(path, strings.Repeat(" ", 20<<20+1), "2", 413, "too_large")
	addr, err := source.Resolve("https://medium.com/abc123456789")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := db.AddArticle(ctx, addr, 3)
	if err != nil {
		t.Fatal(err)
	}
	upload("/articles/"+string(other), `<link rel="canonical" href="`+addr.URL+`"><article class="paywall">PRIVATE</article>`, "0", 422, "html_restricted")
	for _, mode := range []string{"process", "refresh", "images", "rebuild", "retry&failed_job_id=1"} {
		post("mode="+mode+"&snapshot_id=0", 409)
	}
	var count int
	if err = db.DB.QueryRow(`SELECT count(*) FROM jobs`).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	get("/read?snapshot_id=1", 409)
	if obs.Reason != "snapshot_changed" || obs.Outcome == "served" {
		t.Fatal("смена редакции", obs.Reason, obs.Outcome)
	}
	get("/files/PRIVATE", 404)
	if obs.Format != "" {
		t.Fatal("непроверенный формат", obs.Format)
	}
	get("/snapshots/1/read?snapshot_id=2", 422)
	get("/snapshots/1/files/md", 404)
	for _, test := range []struct{ suffix, version string }{{"/snapshots/1/read", "1"}, {"/read", "2"}, {"/read?snapshot_id=2", "2"}} {
		body := get(test.suffix, 200).Body.Bytes()
		if uiID(obs.SnapshotID) != test.version || obs.Format != "html" || obs.Outcome != "served" {
			t.Fatal("чтение", obs.SnapshotID, obs.Format, obs.Outcome)
		}
		var v struct {
			Screen string
			Data   struct {
				Content string
				Version struct{ ID string }
			}
		}
		if err = json.Unmarshal(body, &v); err != nil || v.Screen != "reader" || v.Data.Version.ID != test.version {
			t.Fatal(string(body), err)
		}
		asset := articleAPI + path + "/snapshots/" + test.version + "/assets/1." + article.ImageHash(cardImage)
		for _, want := range []string{asset, "Первый текст", "missing-image", `href="#section-foot"`, `id="section-foot"`} {
			if !strings.Contains(v.Data.Content, want) {
				t.Fatal(want, v.Data.Content)
			}
		}
		for _, bad := range []string{"outside.invalid", "hidden()", "iframe", "<script", "onerror", cardImage, h.Key} {
			if strings.Contains(v.Data.Content, bad) {
				t.Fatal(bad, v.Data.Content)
			}
		}
		if w := call(coreRequest("GET", asset, nil), 200); w.Header().Get("Content-Type") != "image/png" {
			t.Fatal(w.Header())
		}
		if uiID(obs.SnapshotID) != test.version || obs.Format != "img" || obs.Outcome != "served" {
			t.Fatal("изображение", obs.SnapshotID, obs.Format, obs.Outcome)
		}
	}
	for fmt, want := range map[string]string{"html": raw, "md": "# Первая"} {
		w := get("/snapshots/2/files/"+fmt, 200)
		if obs.SnapshotID != 2 || obs.Format != fmt || obs.Outcome != "served" {
			t.Fatal("файл", obs.SnapshotID, obs.Format, obs.Outcome)
		}
		if w.Body.String() != want || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") || w.Header().Get("Content-Type") != "application/octet-stream" {
			t.Fatal(w.Header())
		}
	}
	post("mode=refresh&snapshot_id=2", 200)
	j, err := db.Claim(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RecordCheck(ctx, j, "HTTP 403", true, nil); err != nil {
		t.Fatal(err)
	}
	if err = db.Fail(ctx, j, "HTTP 403", true, nil); err != nil {
		t.Fatal(err)
	}
	if body := get("", 200).Body.String(); !strings.Contains(body, "HTTP 403") || !strings.Contains(body, `"SourceOnly":true`) {
		t.Fatal(body)
	}
	get("/read?snapshot_id=2", 200)
	for _, mode := range []string{"images", "rebuild"} {
		post("mode="+mode+"&snapshot_id=2", 200)
		active, err := db.Claim(ctx, nil)
		if err != nil || active.Operation != mode || active.HTMLID != h.ID {
			t.Fatalf("%s: %v %v", mode, active, err)
		}
		if err = db.Fail(ctx, active, "Ошибка обработки", false, nil); err != nil {
			t.Fatal(err)
		}
		post("mode=retry&snapshot_id=2&failed_job_id=1", 409)
		post("mode=retry&snapshot_id=2&failed_job_id="+uiID(active.ID), 200)
		retry, err := db.Claim(ctx, nil)
		if err != nil || retry.Operation != mode || retry.HTMLID != h.ID {
			t.Fatalf("повтор %s: %v %v", mode, retry, err)
		}
		if err = db.Fail(ctx, retry, "Ошибка повтора", false, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Remove(filepath.Join(db.Dir, h.Key)); err != nil {
		t.Fatal(err)
	}
	get("/read", 409)
	get("/files/html", 409)
	if obs.Reason != "artifact_damaged" || obs.SnapshotID != 2 || obs.Outcome == "served" {
		t.Fatal("повреждение файла", obs.Reason, obs.SnapshotID, obs.Outcome)
	}
	if body := get("", 200).Body.String(); !strings.Contains(body, `"BadHTML":true`) {
		t.Fatal(body)
	}
	if c, err := db.Card(ctx, id); err != nil || c.Status != "saved" || c.Current.ID != 2 {
		t.Fatal("GET изменил запись", c.Status, err)
	}
}

func TestUIArticleSeqAndPermissions(t *testing.T) {
	disabled, spy, path := deleteFixture(t, false)
	articleSession(t, disabled)(coreRequest("POST", articleAPI+path+"/delete", strings.NewReader(deleteFields)), 404)
	if spy.calls != 0 {
		t.Fatal("удаление без прав")
	}
	readOnly, err := NewReadOnly(spy, coreHost)
	if err != nil {
		t.Fatal(err)
	}
	read := articleSession(t, readOnly.(*Server))
	for _, op := range []string{"jobs", "html", "delete"} {
		read(coreRequest("POST", articleAPI+path+"/"+op, nil), 403)
	}
	s, d, path := deleteFixture(t, true)
	d.card.Seq = 10
	call := articleSession(t, s)
	for _, mode := range []string{"process", "refresh", "images", "rebuild", "retry&failed_job_id=1"} {
		post := func(suffix string, status int) {
			t.Helper()
			call(coreRequest("POST", articleAPI+path+"/jobs", strings.NewReader("snapshot_id=0&mode="+mode+suffix)), status)
		}
		post("", 422)
		post("&seq=9", 409)
	}
	fields := url.Values{"seq": {"9"}, "snapshot_id": {"0"}}
	call(cardUploadForm(t, articleAPI+path, &http.Cookie{Name: "test", Value: "1"}, cardHTML, fields), 409)
}

func TestUIArticleDelete(t *testing.T) {
	s, d, path := deleteFixture(t, true)
	call := articleSession(t, s)
	post := func(fields string, status int) string {
		t.Helper()
		return call(coreRequest("POST", articleAPI+path+"/delete", strings.NewReader(fields)), status).Body.String()
	}
	for _, bad := range []string{"confirm=0", "seq=0", "snapshot_id=-1", "last_job_id=-1"} {
		v, _ := url.ParseQuery(deleteFields)
		k, val, _ := strings.Cut(bad, "=")
		v.Set(k, val)
		post(v.Encode(), 422)
	}
	if d.calls != 0 {
		t.Fatal("удаление без подтверждения")
	}
	d.err = store.ErrConflict
	post(deleteFields, 409)
	d.err = fmt.Errorf("PRIVATE: %w", store.ErrCleanupPending)
	if body := post(deleteFields, 503); !strings.Contains(body, "cleanup_pending") || strings.Contains(body, "PRIVATE") {
		t.Fatal(body)
	}
	d.err = nil
	if body := post(deleteFields, 200); !strings.Contains(body, `"target":"/catalog"`) || d.seq != 9 || d.snapshot != 0 || d.lastJob != 0 {
		t.Fatal(body)
	}
}

func TestUIArticleLongHistory(t *testing.T) {
	s, db, id, path := cardFixture(t)
	ctx := t.Context()
	raw := `<article data-article-id="42"><h1>Пример</h1><div id="post-content-body">Первая версия</div></article>`
	h, err := archive.Put(ctx, db.Dir, id, "html", "manual", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.EnqueueBrowser(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = worker.New(db, s.client).Once(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Writer.Exec(`WITH RECURSIVE seq(n) AS (SELECT 3 UNION ALL SELECT n+1 FROM seq WHERE n<5000)
 INSERT INTO snapshots(id,article_id,html_id,md_id,created_at,job_id,metadata)
 SELECT n,article_id,html_id,md_id,created_at,job_id,metadata FROM snapshots,seq WHERE id=2;
 UPDATE articles SET current_snapshot_id=5000`); err != nil {
		t.Fatal(err)
	}
	call := articleSession(t, s)
	start := time.Now()
	w := call(coreRequest("GET", articleAPI+path+"?snapshot=1", nil), 200)
	t.Logf("5000 версий, переход по якорю к первой: %d байт за %s", w.Body.Len(), time.Since(start))
	var p struct {
		Data struct {
			Current uiArticleVersion
			History []uiArticleVersion
			Paging  uiPage
		}
	}
	if err = json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	d := p.Data
	if d.Paging.Total == nil || *d.Paging.Total != 5000 || d.Paging.Page != 200 || d.Current.ID != "5000" || len(d.History) != 25 || d.History[24].ID != "1" {
		t.Fatal("неверная страница истории")
	}
}

func TestGenericBrowserHTMLAndCard(t *testing.T) {
	s, db := coreServer(t)
	ctx := t.Context()
	tr := &sourceTransport{}
	s.client.Transport = tr
	a, err := source.Resolve("https://notes.example/posts/storage")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := db.AddArticle(ctx, a, 1)
	if err != nil {
		t.Fatal(err)
	}
	path := "/articles/" + string(id)
	call := articleSession(t, s)
	cookie, token, _ := coreSession(t, s)
	const head = `<link rel="canonical" href="/posts/storage">`
	const login = `<form><input type="password">PRIVATE</form>`
	post := `<article><h1>PRIVATE</h1><div itemprop="articleBody">` + strings.Repeat(`<p>`+strings.Repeat("Абзац статьи. ", 10)+`</p>`, 2) + `</div></article>`
	for _, tc := range []struct{ raw, code string }{
		{head + post + post, "html_empty"},
		{head + `<meta property="og:type" content="article"><script type="application/ld+json">{"@type":"NewsArticle","url":"/posts/storage","isAccessibleForFree":true}</script>
			<article class="newsletter-post"><div class="post-header"><h1 class="post-title">PRIVATE</h1><h1 class="post-title">Ещё</h1></div>
			<div class="dt-post-body"><div class="available-content"><div class="body markup">Текст</div></div></div></article>`, "html_empty"},
		{login, "html_unverified"},
		{head + `<meta property="og:url" content="/other?id=PRIVATE">` + login, "html_mismatch"},
		{head + `<main>Включите JavaScript PRIVATE</main>`, "html_empty"},
		{head + login, "html_restricted"},
	} {
		r := cardUploadForm(t, articleAPI+path, cookie, tc.raw, url.Values{"snapshot_id": {"0"}})
		w := call(r, 422)
		var resp struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Error.Code != tc.code || resp.Error.Message == "" || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Fatal(tc.code, w.Body, err)
		}
		if strings.Contains(tc.raw, "newsletter-post") && !strings.Contains(resp.Error.Message, "однозначно определить заголовок") {
			t.Error("не объяснён отказ при нескольких заголовках", resp.Error.Message)
		}
		if tc.raw == head+post+post && !strings.Contains(resp.Error.Message, "однозначно") {
			t.Error("не объяснён отказ при нескольких статьях", resp.Error.Message)
		}
		body := coreResponse(t, s, cardUpload(t, path, cookie, token, tc.raw, ""), 422).Body.String()
		if !strings.Contains(body, resp.Error.Message) || strings.Contains(body, "PRIVATE") {
			t.Errorf("форма не объясняет отказ %s", tc.code)
		}
	}
	var n int
	if err := db.DB.QueryRow(`SELECT (SELECT count(*) FROM jobs)+(SELECT count(*) FROM artifacts)`).Scan(&n); err != nil || n != 0 {
		t.Fatal("запись до проверки HTML", n, err)
	}
	raw := head + `<article><h1>Проверка</h1><div itemprop="articleBody">` + strings.Repeat(`<p>`+strings.Repeat("Абзац статьи. ", 10)+`</p>`, 2) + `<p>Конец статьи</p><img src="https://habrastorage.org/test.png"><script>PRIVATE</script></div></article>`
	coreResponse(t, s, cardUpload(t, path, cookie, token, raw, ""), 303)
	if _, err := worker.New(db, s.client).Once(ctx); err != nil {
		t.Fatal(err)
	}
	card, err := db.Card(ctx, id)
	if err != nil || !card.ManualPair || card.CheckedAt != nil {
		t.Fatal("неверное происхождение копии", err)
	}
	coreResponse(t, s, cardPost(path, cookie, token, "refresh", ""), 303)
	j, err := db.Claim(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	reason := source.ErrMismatchedID.Error()
	if err := db.FailDownload(ctx, j, reason, false, false, nil); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", articleAPI} {
		get := func(suffix string) string {
			r := coreRequest("GET", prefix+path+suffix, nil)
			if prefix == "" {
				return coreResponse(t, s, r, 200).Body.String()
			}
			return call(r, 200).Body.String()
		}
		if body := get(""); !strings.Contains(body, reason) || !strings.Contains(body, a.URL) {
			t.Error("в карточке нет причины или оригинала", prefix)
		}
		if body := get("/read"); !strings.Contains(body, "Конец статьи") || strings.Contains(body, "PRIVATE") || strings.Contains(body, "habrastorage.org") {
			t.Error("неверная копия", prefix)
		}
		if get("/files/html") != raw || !strings.Contains(get("/files/md"), "Конец статьи") {
			t.Error("потеряны файлы", prefix)
		}
	}
	if tr.calls != 0 {
		t.Fatal("запрос сети при загрузке из файла или чтении")
	}
}
