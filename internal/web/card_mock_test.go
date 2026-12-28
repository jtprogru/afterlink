package web

import (
	"context"
	"io/fs"
	"testing"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const cardURL = "https://habr.com/ru/articles/42/"

type cardWrite struct {
	id               source.ArticleID
	mode, html       string
	failed, snapshot int64
}

type cardMock struct {
	emptyApp
	t                 *testing.T
	card              store.ArticleCard
	library           store.Library
	versions          map[int64]store.Snapshot
	files             map[store.Artifact]string
	withImage         store.Artifact
	imageVersion      int64
	imageErr, readErr error
	want              *cardWrite
	result            int64
	err               error
}

func cardServer(t *testing.T, rawURL string) (*Server, *cardMock, string) {
	t.Helper()
	m := newCardMock(t, rawURL)
	return mockServer(t, m), m, "/articles/" + string(m.card.ID)
}

func newCardMock(t *testing.T, rawURL string) *cardMock {
	t.Helper()
	a, err := source.Resolve(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	m := &cardMock{t: t, card: store.ArticleCard{ID: a.ArticleID(), Address: a, Seq: 1, Origin: "manual", Status: "waiting"},
		versions: make(map[int64]store.Snapshot), files: make(map[store.Artifact]string)}
	t.Cleanup(func() {
		if m.want != nil {
			t.Error("пропущена запись", m.want.mode)
		}
	})
	return m
}

func (m *cardMock) artifact(id int64, kind, origin, data string) store.Artifact {
	m.t.Helper()
	a, err := archive.Describe(m.card.ID, kind, origin, []byte(data))
	if err != nil {
		m.t.Fatal(err)
	}
	a.ID = id
	m.files[a] = data
	return a
}

func (m *cardMock) savedPair(title, raw, md string) store.Snapshot {
	m.t.Helper()
	v := store.Snapshot{ID: 2, ArticleID: m.card.ID, Meta: source.Metadata{Title: title},
		HTML: m.artifact(1, "html", "manual", raw), MD: m.artifact(2, "md", "", md)}
	m.card.Current, m.card.Meta, m.card.Status, m.card.ManualPair = v, v.Meta, "saved", true
	m.card.History, m.versions[v.ID] = []store.Snapshot{v}, v
	return v
}

func (m *cardMock) Library(context.Context) (store.Library, error) { return m.library, nil }

func (m *cardMock) Card(_ context.Context, id source.ArticleID) (store.ArticleCard, error) {
	if id != m.card.ID {
		return store.ArticleCard{}, store.ErrNotFound
	}
	return m.card, nil
}

func (m *cardMock) ArticleTarget(ctx context.Context, id source.ArticleID) (source.Address, int64, bool, error) {
	c, err := m.Card(ctx, id)
	return c.Address, c.Current.ID, c.Busy, err
}

func (m *cardMock) Snapshot(_ context.Context, id source.ArticleID, version int64) (store.Snapshot, error) {
	v := m.versions[version]
	if version == 0 {
		v = m.card.Current
	}
	if id != m.card.ID || v.ID == 0 {
		return store.Snapshot{}, store.ErrNotFound
	}
	return v, nil
}

func (m *cardMock) ReadArtifact(_ context.Context, a store.Artifact) ([]byte, error) {
	data, ok := m.files[a]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return []byte(data), m.readErr
}

func (m *cardMock) ImageHashes(_ context.Context, h store.Artifact) (map[string]bool, error) {
	return map[string]bool{article.ImageHash(cardImage): h == m.withImage}, nil
}

func (m *cardMock) ReadImage(_ context.Context, id source.ArticleID, version int64, hash string) ([]byte, string, error) {
	if id != m.card.ID || version != m.imageVersion || hash != article.ImageHash(cardImage) {
		m.t.Fatal("неожиданное чтение изображения", id, version, hash)
	}
	return []byte("\x89PNG\r\n\x1a\nfixture"), "image/png", m.imageErr
}

func (m *cardMock) expect(w cardWrite, result int64, err error) {
	m.t.Helper()
	if m.want != nil {
		m.t.Fatal("пропущена запись", m.want.mode)
	}
	if w.id == "" {
		w.id = m.card.ID
	}
	m.want, m.result, m.err = &w, result, err
}

func (m *cardMock) write(got cardWrite, seq []int64) (int64, error) {
	if m.want == nil || got != *m.want || len(seq) != 0 {
		m.t.Fatal("неожиданная запись", got.mode, got.id, got.failed, got.snapshot, len(got.html), seq)
	}
	m.want = nil
	return m.result, m.err
}

func (m *cardMock) QueueArticle(_ context.Context, id source.ArticleID, mode string, failed, snapshot int64, seq ...int64) (int64, error) {
	if mode == "rebuild" {
		m.t.Fatal("ожидался QueueRebuild")
	}
	return m.write(cardWrite{id: id, mode: mode, failed: failed, snapshot: snapshot}, seq)
}

func (m *cardMock) QueueRebuild(_ context.Context, id source.ArticleID, snapshot int64, seq ...int64) (int64, error) {
	return m.write(cardWrite{id: id, mode: "rebuild", snapshot: snapshot}, seq)
}

func (m *cardMock) SaveBrowserHTML(_ context.Context, id source.ArticleID, snapshot int64, raw []byte, seq ...int64) (int64, error) {
	return m.write(cardWrite{id: id, mode: "browser", snapshot: snapshot, html: string(raw)}, seq)
}
