package integration_test

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/worker"
)

const pixel = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"

func (f *flow) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "GET" || r.Header.Get("Referer") != "" {
		f.t.Fatal("неверный запрос издателю")
	}
	status, body, mime := f.status, f.body, "text/html"
	switch r.URL.String() {
	case f.card.Address.URL:
		f.take("GET:page")
	case f.imageURL:
		f.take("GET:image")
		status, body, mime = 200, pixel, "image/gif"
	case f.feed.URL:
		f.take("GET:feed")
		if r.Header.Get("If-None-Match") != f.feed.ETag {
			f.t.Fatal("неверный ETag")
		}
		mime = "application/xml"
	default:
		f.t.Fatal("неожиданный внешний запрос", r.URL.Host)
	}
	h := http.Header{"Content-Type": {mime}}
	if status == 429 {
		h.Set("Retry-After", "60")
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
}

func (f *flow) once(want bool) {
	f.t.Helper()
	got, err := worker.WorkOnce(f.ctx, f, f.client)
	if err != nil || got != want {
		f.t.Fatal("захват задания", got, err)
	}
	f.done()
}
func (f *flow) ClaimWork(_ context.Context, now int64) (store.Work, bool, error) {
	f.take("claim")
	if now != f.ms {
		f.t.Fatal("неверное время захвата", now)
	}
	return f.work, f.work.Token != "", nil
}
func (f *flow) owner(j store.Publication) {
	f.t.Helper()
	if j != f.work.Publication || j.Token == "" {
		f.t.Fatal("чужая аренда")
	}
}
func (f *flow) DownloadSource(_ context.Context, j store.Publication) (source.Address, []byte, error) {
	f.take("source")
	f.owner(j)
	if f.work.LocalOnly {
		return f.card.Address, f.raw, nil
	}
	return f.card.Address, nil, nil
}
func (f *flow) ImageSource(_ context.Context, j store.Publication) (source.Address, []byte, error) {
	f.take("images")
	f.owner(j)
	return f.card.Address, f.raw, nil
}
func (f *flow) PageGate(j store.Publication, attempt int) httpclient.Gate {
	f.owner(j)
	if attempt != f.work.Attempts+1 {
		f.t.Fatal("неверный номер попытки", attempt)
	}
	return f
}
func (f *flow) HTTPGate(j store.Publication) httpclient.Gate {
	f.owner(j)
	return f
}
func (f *flow) Reserve(_ context.Context, groups []string, now func() int64, spacing int64) (int64, error) {
	f.take("reserve")
	want := []string{f.card.Address.Adapter}
	if f.feed.ID != 0 {
		want = []string{f.feed.Host, f.card.Address.Adapter}
		slices.Sort(want)
		want = slices.Compact(want)
	}
	if now() != f.ms || spacing != 4200 || !slices.Equal(groups, want) {
		f.t.Fatal("допуск HTTP", groups, now(), spacing)
	}
	return 0, nil
}
func (f *flow) Extend(_ context.Context, groups []string, until int64) error {
	f.take("extend")
	if !slices.Equal(groups, []string{"habr.com"}) || until != f.ms+60000 {
		f.t.Fatal("общая пауза", groups, until)
	}
	return nil
}
func (f *flow) DeferDownload(_ context.Context, j store.Publication, until int64, redirect string, hops int, check *store.PageCheck) (bool, error) {
	f.take("defer")
	f.owner(j)
	if until != 6000 || redirect != "" || hops != 0 || check == nil || check.Message != "HTTP 503" {
		f.t.Fatal("неверный повтор", until, check)
	}
	return false, nil
}
func (f *flow) FailDownload(_ context.Context, j store.Publication, reason string, check *store.PageCheck) error {
	f.take("fail")
	f.owner(j)
	if reason != "unavailable" || check == nil || !check.Unavailable || check.Message != "HTTP 403" {
		f.t.Fatal("отказ сайта", reason, check)
	}
	return nil
}
func (f *flow) CheckpointHTML(_ context.Context, j store.Publication, raw []byte, meta source.Metadata) (store.Publication, error) {
	f.take("checkpoint")
	f.owner(j)
	if string(raw) != f.body || meta.Title == "" {
		f.t.Fatal("неверный HTML", meta.Title)
	}
	f.raw, f.meta = raw, meta
	return j, nil
}
func (f *flow) CachedImage(_ context.Context, j store.Publication, hash string) (int64, error) {
	f.take("cached")
	f.owner(j)
	if hash != article.ImageHash(f.imageURL) {
		f.t.Fatal("чужое изображение")
	}
	return int64(len(f.image)), nil
}
func (f *flow) SaveImage(_ context.Context, j store.Publication, hash string, data []byte, mime string) error {
	f.take("save")
	f.owner(j)
	if hash != article.ImageHash(f.imageURL) || string(data) != pixel || mime != "image/gif" {
		f.t.Fatal("подмена GIF")
	}
	f.image, f.mime = data, mime
	return nil
}
func (f *flow) FinishImages(_ context.Context, j store.Publication, incomplete bool) error {
	f.take("finish")
	f.owner(j)
	if incomplete {
		f.t.Fatal("изображения не загружены")
	}
	return nil
}
func (f *flow) StageMarkdown(_ context.Context, j store.Publication, md []byte, incomplete bool) error {
	f.take("markdown")
	f.owner(j)
	if incomplete || len(md) == 0 {
		f.t.Fatal("неполная копия")
	}
	f.markdown = md
	return nil
}
func (f *flow) Publish(_ context.Context, j store.Publication) (int64, error) {
	f.take("publish")
	f.owner(j)
	if f.work.LocalOnly {
		return 9, nil
	}
	return 7, nil
}
