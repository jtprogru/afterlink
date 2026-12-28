//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func articleURL(n int) string { return fmt.Sprintf("https://habr.com/ru/articles/%d/", n) }

const imageURL = "https://habrastorage.org/files/scheme.png"
const feedURL = "https://long-feed-host-for-responsive-layout-in-both-themes.example/rss/?fl=ru"

// Один сценарий на процесс. Как и закреплённую сессию установки, его
// использует только один обработчик за раз.
type browserLibrary struct {
	web.AppStore
	t          *testing.T
	kind       string
	now        time.Time
	post       string
	cards      map[source.ArticleID]*store.ArticleCard
	files      map[store.Artifact][]byte
	processing processingFixture
	discovery  discoveryFixture
}

func TestSyntheticLibrary(t *testing.T) {
	for kind, count := range map[string]int{"empty": 0, "corpus": 22, "large": 5000} {
		t.Run(kind, func(t *testing.T) {
			m := newBrowserLibrary(t, kind)
			l, err := m.Library(t.Context())
			check(t, err)
			if len(l.Articles) != count {
				t.Fatal(len(l.Articles))
			}
			for i, row := range l.Articles {
				if row.URL != articleURL(count-i) || row.Active != "" {
					t.Fatal("нарушен порядок или есть активное задание", i)
				}
			}
			if kind == "corpus" {
				if len(m.files) != 22 || !l.Articles[0].HasError || l.Articles[21].MDID == 0 {
					t.Fatal("нужны ошибки и читаемые копии")
				}
			}
		})
	}
}

func newBrowserLibrary(t *testing.T, kind string) *browserLibrary {
	t.Helper()
	m := &browserLibrary{t: t, kind: kind, now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
		cards: make(map[source.ArticleID]*store.ArticleCard), files: make(map[store.Artifact][]byte)}
	var count int
	switch kind {
	case "empty":
	case "corpus":
		count = 22
	case "large":
		count = 5000
	default:
		t.Fatal("неизвестный набор", kind)
	}
	for n := 1; n <= count; n++ {
		a, err := source.Resolve(articleURL(n))
		check(t, err)
		c := m.add(a)
		switch {
		case kind == "large":
			c.Meta = source.Metadata{Title: fmt.Sprintf("Материал %d", n), Author: fmt.Sprintf("Группа %d", n%10)}
		case n <= 11:
			v, err := m.pair(t.Context(), c, 2*c.Seq, "auto", []byte(articleHTML(n)))
			check(t, err)
			html := v
			html.ID--
			html.MD = store.Artifact{}
			c.History = []store.Snapshot{html}
			c.Latest = store.CardJob{ID: c.Seq, Operation: "process", State: "succeeded", Stage: "done", Attempts: 1}
			setCurrent(c, v)
			if n == 1 {
				c.Subscriptions = []store.LibrarySubscription{{ID: 1, Name: "Инфраструктура"}}
			}
		default:
			at := m.now.Add(-time.Hour).UnixMilli()
			c.UnavailableSince, c.CheckError = &at, "HTTP 403"
			c.RetryID, c.RetryStage = c.Seq, "download"
			c.Latest = store.CardJob{ID: c.Seq, Operation: "process", State: "failed", Stage: "download", Error: c.CheckError, Attempts: 1}
		}
	}
	return m
}

func (m *browserLibrary) add(a source.Address) *store.ArticleCard {
	c := &store.ArticleCard{ID: a.ArticleID(), Seq: int64(len(m.cards) + 1), Address: a, Origin: "manual", Status: "waiting"}
	m.cards[c.ID] = c
	return c
}

func (*browserLibrary) Health(context.Context) error { return nil }
func (*browserLibrary) RequiresArticleSeq() bool     { return true }

// Даже в интерактивном демо не разрешаем поиск ленты или опрос издателя.
func (*browserLibrary) DiscoveryGate(string) httpclient.Gate { return offlineGate{} }

type offlineGate struct{}

func (offlineGate) Reserve(context.Context, []string, func() int64, int64) (int64, error) {
	return 0, store.ErrInvalid
}
func (offlineGate) Extend(context.Context, []string, int64) error { return store.ErrInvalid }

func (*browserLibrary) ClaimFeed(context.Context, int64, int64, func() time.Time, time.Duration, int) (store.FeedLease, error) {
	return store.FeedLease{}, store.ErrInvalid
}

func (m *browserLibrary) Library(context.Context) (store.Library, error) {
	l := store.Library{Articles: make([]store.LibraryRow, len(m.cards))}
	for _, c := range m.cards {
		r := store.LibraryRow{ID: c.ID, Seq: c.Seq, URL: c.Address.URL, Adapter: c.Address.Adapter, Metadata: c.Meta,
			Origin: c.Origin, Status: c.Status, Subscriptions: c.Subscriptions, HTMLID: c.Current.HTML.ID, MDID: c.Current.MD.ID,
			Manual: c.ManualPair, Unavailable: c.UnavailableSince != nil, HasError: c.RetryID != 0}
		if c.Busy {
			r.Active = c.Latest.State
		}
		if c.Seq == 1 {
			l.Subscriptions = c.Subscriptions
		}
		l.Articles[int64(len(m.cards))-c.Seq] = r
	}
	return l, nil
}

func (m *browserLibrary) AddArticles(_ context.Context, addresses []source.Address, now int64) ([]store.ArticleAddition, error) {
	// Одна запись на POST, включая пакет из spa-site-filter.
	form := m.post == "/articles" && len(addresses) == 1
	batch := m.post == "/api/v1/articles" && len(addresses) == 101
	if !form && !batch || now != m.now.UnixMilli() {
		m.t.Error("неожиданный AddArticles", m.post, len(addresses), now)
		return nil, store.ErrInvalid
	}
	m.post = ""
	result := make([]store.ArticleAddition, len(addresses))
	for i, a := range addresses {
		id := a.ArticleID()
		result[i] = store.ArticleAddition{ID: id, Inserted: m.cards[id] == nil}
		if result[i].Inserted {
			m.add(a)
		}
	}
	return result, nil
}

func (m *browserLibrary) Card(_ context.Context, id source.ArticleID) (store.ArticleCard, error) {
	if c := m.cards[id]; c != nil {
		return *c, nil
	}
	return store.ArticleCard{}, store.ErrNotFound
}

func (m *browserLibrary) ArticleTarget(ctx context.Context, id source.ArticleID) (source.Address, int64, bool, error) {
	c, err := m.Card(ctx, id)
	return c.Address, c.Current.ID, c.Busy, err
}

func (m *browserLibrary) Snapshot(ctx context.Context, id source.ArticleID, version int64) (store.Snapshot, error) {
	c, err := m.Card(ctx, id)
	if err != nil {
		return store.Snapshot{}, err
	}
	for _, v := range c.History {
		if version == 0 || v.ID == version {
			return v, nil
		}
	}
	return store.Snapshot{}, store.ErrNotFound
}

func (m *browserLibrary) ReadArtifact(_ context.Context, a store.Artifact) ([]byte, error) {
	if raw, ok := m.files[a]; ok {
		return raw, nil
	}
	return nil, fs.ErrNotExist
}

func (m *browserLibrary) ImageHashes(_ context.Context, h store.Artifact) (map[string]bool, error) {
	return map[string]bool{article.ImageHash(imageURL): h.ID == 1 && h.HTMLOrigin == "auto"}, nil
}

func (m *browserLibrary) ReadImage(ctx context.Context, id source.ArticleID, version int64, hash string) ([]byte, string, error) {
	v, err := m.Snapshot(ctx, id, version)
	if err != nil || v.HTML.ID != 1 || v.HTML.HTMLOrigin != "auto" || hash != article.ImageHash(imageURL) {
		return nil, "", store.ErrNotFound
	}
	data, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	return data, "image/png", err
}

func (m *browserLibrary) pair(ctx context.Context, c *store.ArticleCard, version int64, origin string, raw []byte) (store.Snapshot, error) {
	var v store.Snapshot
	doc, err := source.Extract(ctx, c.Address, raw)
	if err != nil {
		return v, err
	}
	md, err := article.Markdown(ctx, doc.Body)
	if err != nil {
		return v, err
	}
	v = store.Snapshot{ID: version, ArticleID: c.ID, Meta: doc.Meta, CreatedAt: m.now.UnixMilli()}
	v.HTML, err = archive.Describe(c.ID, "html", origin, raw)
	if err != nil {
		return v, err
	}
	v.MD, err = archive.Describe(c.ID, "md", "", md)
	if err != nil {
		return v, err
	}
	v.HTML.ID, v.MD.ID = int64(len(m.files)+1), int64(len(m.files)+2)
	m.files[v.HTML], m.files[v.MD] = raw, md
	return v, nil
}

func setCurrent(c *store.ArticleCard, v store.Snapshot) {
	c.History = append([]store.Snapshot{v}, c.History...)
	c.Current, c.Meta, c.Status = v, v.Meta, "saved"
	c.ManualPair = v.HTML.HTMLOrigin == "manual"
}

func (m *browserLibrary) target(action string, id source.ArticleID, expected int64, seq []int64) *store.ArticleCard {
	c := m.cards[id]
	if m.post != "/articles/"+string(id)+"/"+action || c == nil || len(seq) != 1 || seq[0] != c.Seq || c.Current.ID != expected || c.Busy {
		m.t.Error("неожиданная запись в карточку", action, id, expected, seq)
		return nil
	}
	m.post = ""
	return c
}

func (m *browserLibrary) SaveBrowserHTML(ctx context.Context, id source.ArticleID, expected int64, raw []byte, seq ...int64) (int64, error) {
	c := m.target("html", id, expected, seq)
	if c == nil {
		return 0, store.ErrConflict
	}
	v, err := m.pair(ctx, c, expected+1, "manual", raw)
	if err != nil {
		return 0, err
	}
	setCurrent(c, v)
	c.RetryID, c.RetryStage = 0, ""
	c.Latest = store.CardJob{ID: 23, Operation: "browser", State: "succeeded", Stage: "done"}
	return v.ID, nil
}

func (m *browserLibrary) QueueArticle(_ context.Context, id source.ArticleID, mode string, failed, expected int64, seq ...int64) (int64, error) {
	c := m.target("jobs", id, expected, seq)
	if c == nil || mode != "process" || failed != 0 || expected != 0 || m.kind != "corpus" || c.Seq != 23 {
		m.t.Error("неожиданный QueueArticle", id, mode, failed, expected)
		return 0, store.ErrInvalid
	}
	c.Latest = store.CardJob{ID: 23, Operation: mode, State: "queued", Stage: "queued"}
	c.Busy = true
	return c.Latest.ID, nil
}

func (m *browserLibrary) QueueRebuild(_ context.Context, id source.ArticleID, expected int64, seq ...int64) (int64, error) {
	c := m.target("jobs", id, expected, seq)
	if c == nil || expected == 0 {
		return 0, store.ErrConflict
	}
	if m.kind == "empty" {
		// В ручном сценарии обработчик уже закончил пересборку к следующему GET.
		v := c.Current
		v.ID++
		setCurrent(c, v)
	} else {
		c.Latest = store.CardJob{ID: 23, Operation: "rebuild", State: "queued", Stage: "queued"}
		c.Busy = true
	}
	return 23, nil
}

func articleHTML(n int) string {
	extra := ""
	if n == 1 {
		extra = `<p>CI/CD error_budget</p><pre><code>` + strings.Repeat("print(42)", 45) + `</code></pre>
<table><tr>` + strings.Repeat(`<td>1234567890</td>`, 48) + `</tr></table>
<img src="` + imageURL + `" alt="Схема" srcset="https://outside.invalid/x">
<iframe src="https://outside.invalid/"></iframe><script>fetch('https://outside.invalid/')</script>`
	} else {
		extra = `<p>CI CD error budget</p>`
	}
	return fmt.Sprintf(`<article data-article-id="%d"><h1>Проверка API %02d %s %s</h1>
<a class="tm-user-info__username">%s</a><a class="tm-hubs-list__link">C++ &amp; Go</a>
<time datetime="2020-05-01T10:00:00Z"></time><div id="post-content-body">
<h2>Проверка результата</h2><p onclick="alert(1)">Синтетическая публикация: свежесть данных.</p>%s
</div></article>`, n, n, strings.Repeat("Заголовок", 16), strings.Repeat("Technical", 16), strings.Repeat("Автор", 30), extra)
}
