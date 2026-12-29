package integration_test

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const (
	firstURL       = "https://habr.com/ru/articles/41/"
	illustratedJob = "claim source reserve GET:page checkpoint cached reserve GET:image save markdown publish"
)

func (f *flow) habr(text string) string {
	return `<article data-article-id="` + f.card.Address.ExternalKey + `"><h1>Проверка</h1><div id="post-content-body"><p>` + text + `</p><img src="` + f.imageURL + `"></div></article>`
}

func (f *flow) Processing(_ context.Context, limit, now int64) (store.Processing, error) {
	if limit != 0 || now != f.ms {
		f.t.Fatal("неверный запрос обработки", limit, now)
	}
	return f.processing, nil
}
func (f *flow) EnableSchedule(_ context.Context, plan store.Schedule, now int64) error {
	f.take("schedule")
	if plan != (store.Schedule{Period: 1, Zone: "UTC", Cap: 1}) || now != 20000 {
		f.t.Fatal("расписание", plan, now)
	}
	return nil
}
func (*flow) Feeds(context.Context) ([]store.DirectFeed, error) { return nil, nil }

func TestAfterlinkEndToEnd(t *testing.T) {
	f := newFlow(t, firstURL)
	for _, path := range []string{"/healthz", "/catalog", "/processing", "/sources", "/inbox", "/search"} {
		f.get(path, 200)
	}
	f.added = true
	f.expect("add")
	if loc := f.post("/articles", url.Values{"url": {firstURL}}); loc != f.path() {
		t.Fatal(loc)
	}
	f.contains(f.get(f.path(), 200), `name="seq" value="11"`, "Обработать")
	f.expect("queue:process claim source reserve GET:page defer")
	f.job("process")
	f.status = 503
	f.once(true)
	oldToken := f.csrf
	f.open()
	if oldToken == f.csrf {
		t.Fatal("повторное использование CSRF")
	}
	f.ms, f.work.Token = 5900, ""
	f.expect("claim")
	f.once(false)
	f.ms, f.work.Token, f.work.Attempts = 6000, "second-lease", 1
	f.imageURL = "https://habrastorage.org/files/41.gif"
	const phrase = "свежесть показателей"
	f.body, f.status = f.habr(phrase), 200
	f.expect(illustratedJob)
	f.once(true)
	f.show(7, "auto", f.raw, f.markdown, f.meta)
	f.readCopy(phrase)
	f.ms = 20000
	f.expect("schedule")
	f.post("/processing/schedule", url.Values{"period": {"1"}, "zone": {"UTC"}, "cap": {"1"}})
	f.processing.Schedule = &store.Schedule{Period: 1, Zone: "UTC", Cap: 1, NextAt: 80000}
	f.contains(f.get("/processing", 200), "UTC")
	f.throttledFeed()
	fragment := f.findPhrase(phrase)
	f.body = f.habr("Ручная редакция")
	f.expect("upload")
	if loc := f.upload(f.body, 303); loc != f.path()+"?snapshot_id=8" {
		t.Fatal(loc)
	}
	manual, err := source.Extract(f.ctx, f.card.Address, []byte(f.body))
	if err != nil {
		t.Fatal(err)
	}
	md, err := article.MarkdownDocument(f.ctx, manual.Body, manual.Meta.Title, firstURL, manual.Meta.Complexity, manual.Meta.Labels)
	if err != nil {
		t.Fatal(err)
	}
	f.show(8, "manual", []byte(f.body), md, manual.Meta)
	f.upload(f.body, 409)
	f.proof.err = search.ErrChanged
	f.expect("fragment")
	f.get(fragment, 409)
	f.get(f.path()+"/read?snapshot_id=7", 409)
	f.status, f.work.JobID, f.work.Attempts = 403, 32, 0
	f.expect("queue:refresh claim source reserve GET:page fail")
	f.job("refresh")
	f.once(true)
	f.contains(f.get(f.path()+"/read", 200), "Ручная редакция")
	f.contains(f.get(f.path()+"/snapshots/7/read", 200), phrase)
	if f.get(f.path()+"/snapshots/7/files/html", 200) != string(f.raw) {
		t.Fatal("подмена прежнего HTML")
	}
	delete(f.files, f.card.Current.MD)
	f.get(f.path()+"/files/md", 409)
	f.contains(f.get(f.path()+"/snapshots/7/files/md", 200), phrase)
}

func (f *flow) readCopy(phrase string) string {
	f.t.Helper()
	body := f.get(f.path()+"/read", 200)
	f.contains(body, phrase)
	asset := f.attr(body, "img", "src", f.path()+"/assets/", "")
	if strings.Contains(body, f.imageURL) || f.get(asset, 200) != pixel || f.get(f.path()+"/files/html", 200) != string(f.raw) || f.get(f.path()+"/files/md", 200) != string(f.markdown) {
		f.t.Fatal("подмена локальной копии")
	}
	f.contains(string(f.markdown), phrase, f.imageURL)
	return body
}

type searchReply struct {
	query    string
	hit      search.Hit
	evidence search.Evidence
	err      error
}

func (f *flow) Find(_ context.Context, v url.Values) (search.Results, error) {
	if len(v) == 0 {
		return search.Results{Empty: true}, nil
	}
	f.take("find")
	if v.Encode() != f.proof.query {
		f.t.Fatal("подмена условий поиска", v)
	}
	return search.Results{Hits: []search.Hit{f.proof.hit}, Page: 1, Size: 10}, nil
}
func (f *flow) Fragment(_ context.Context, id source.ArticleID, snapshot int64, number int, version string) (search.Evidence, error) {
	f.take("fragment")
	h := f.proof.hit
	if id != h.ID || snapshot != h.SnapshotID || number != h.BlockNo || version != search.MapVersion {
		f.t.Fatal("чужой фрагмент")
	}
	return f.proof.evidence, f.proof.err
}
func (f *flow) findPhrase(phrase string) string {
	f.t.Helper()
	q := `"` + phrase + `"`
	d := store.SearchDocument{ID: f.card.ID, SnapshotID: f.card.Current.ID, Title: f.meta.Title, Site: f.card.Address.Adapter, URL: f.card.Address.URL}
	md := string(f.markdown)
	hit, ok, err := search.VerifyEvidence(f.ctx, q, d, md)
	if err != nil || !ok || hit.BlockNo < 1 {
		f.t.Fatal("нет совпадения в опубликованном Markdown", err)
	}
	_, blocks, err := search.IndexParts(f.ctx, d.Title, md)
	if err != nil || hit.BlockNo > len(blocks) {
		f.t.Fatal("неверный блок", err)
	}
	e, err := search.VerifyFragment(f.ctx, d, md, hit.BlockNo, blocks[hit.BlockNo-1])
	if err != nil {
		f.t.Fatal(err)
	}
	query := url.Values{"q": {q}, "site": {d.Site}}.Encode()
	f.proof = searchReply{query: query, hit: hit, evidence: e}
	f.expect("find fragment")
	body := f.get("/search?"+query, 200)
	f.contains(body, "<mark>"+phrase+"</mark>", f.path()+"/read?snapshot_id=7")
	link := f.attr(body, "a", "href", "/search/"+string(d.ID)+"/7/blocks/", "")
	f.contains(f.get(link, 200), phrase)
	return link
}

func TestInstalledLoggingVolume(t *testing.T) {
	t.Setenv("AFTERLINK_LOG_FORMAT", "json")
	for _, level := range []string{"info", "debug"} {
		t.Run(level, func(t *testing.T) {
			t.Setenv("AFTERLINK_LOG_LEVEL", level)
			var out bytes.Buffer
			logger, _, err := logging.New(&out, "serve", "postgres")
			if err != nil {
				t.Fatal(err)
			}
			var f *flow
			for i := range 10 {
				f = newFlow(t, fmt.Sprintf("https://habr.com/ru/articles/%d/", 41+i))
				f.ctx = logging.WithLogger(t.Context(), logger)
				f.work.BatchID, f.work.JobID = 1, int64(31+i)
				f.imageURL = "https://habrastorage.org/files/private.gif"
				f.body, f.status = f.habr("Скрытый текст"), 200
				f.expect(illustratedJob)
				f.once(true)
			}
			logs := out.String()
			if strings.Count(logs, `"event":"job.claimed"`) != 10 || strings.Count(logs, `"event":"job.finished"`) != 10 || strings.Contains(logs, `"event":"job.stage"`) != (level == "debug") {
				t.Fatal("неверное число событий заданий")
			}
			t.Logf("10 заданий: %d байт", out.Len())
			out.Reset()
			f.show(7, "auto", f.raw, f.markdown, f.meta)
			for range 100 {
				f.contains(f.get(f.path()+"/read", 200), "Скрытый текст")
			}
			t.Logf("100 чтений: %d байт", out.Len())
			for _, secret := range []string{"private-token", "private.gif", "Скрытый текст", f.card.Address.URL} {
				if strings.Contains(logs+out.String(), secret) {
					t.Fatal("утечка в журнале")
				}
			}
			if n := strings.Count(out.String(), `"event":"http.request"`); n != 100 {
				t.Fatal("событий чтения", n)
			}
		})
	}
}
