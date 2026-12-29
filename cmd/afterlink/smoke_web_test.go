//go:build pgapp && smoke

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

// Сессия HTTP сериализована sessionHandler; у обработчика отдельный мок.
type smokeLibrary struct {
	web.AppStore
	card   store.ArticleCard
	raw    []byte
	writes []string
}

const smokeMarkdown = "## Проверка\n\nПеред публикацией проверим свежесть данных.\n\n```go\nconst limit = 42\n```\n"

func (s *smokeCommands) serve(ctx context.Context, o options, client *httpclient.Client, out io.Writer, run func(context.Context) error) error {
	m := &smokeLibrary{}
	var want string
	build := func(host string) (http.Handler, error) {
		a, err := source.Resolve(smokeURL)
		if err != nil {
			return nil, err
		}
		m.card = store.ArticleCard{ID: a.ArticleID(), Address: a, Seq: 1, Origin: "manual", Status: "waiting"}
		m.raw, err = os.ReadFile(s.fixture)
		if err != nil {
			return nil, err
		}
		switch s.scenario {
		case "intake":
			want = "add add html"
		case "saved", "rebuilt":
			if err := m.saved(s.scenario == "rebuilt"); err != nil {
				return nil, err
			}
			if s.scenario == "saved" {
				want = "rebuild"
			}
		case "empty":
		default:
			return nil, store.ErrInvalid
		}
		h, err := web.NewDirect(m, client, host, o.worker)
		if err != nil {
			return nil, err
		}
		return sessionHandler(ctx, h, client.Policy.Timeout+30*time.Second), nil
	}
	err := serve(ctx, o, out, client.Policy.Timeout, build, run)
	if strings.Join(m.writes, " ") != want || (len(s.calls) > 0) != (s.scenario == "saved") {
		panic(fmt.Sprintf("%s: записи %v, обработчик %v", s.scenario, m.writes, s.calls))
	}
	return err
}

func (m *smokeLibrary) saved(rebuilt bool) error {
	c := &m.card
	h, err := archive.Describe(c.ID, "html", "manual", m.raw)
	if err != nil {
		return err
	}
	md, err := archive.Describe(c.ID, "md", "", []byte(smokeMarkdown))
	if err != nil {
		return err
	}
	h.ID, md.ID = 1, 2
	c.Status, c.ManualPair, c.Meta.Title = "saved", true, "Пример"
	c.Current = store.Snapshot{ID: 1, ArticleID: c.ID, Meta: c.Meta, HTML: h, MD: md}
	c.History = []store.Snapshot{c.Current}
	if rebuilt {
		c.Current.ID = 2
		c.History = append([]store.Snapshot{c.Current}, c.History...)
	}
	return nil
}

func (*smokeLibrary) Health(context.Context) error { return nil }

func (*smokeLibrary) Library(context.Context) (store.Library, error) { return store.Library{}, nil }

func (*smokeLibrary) Feeds(context.Context) ([]store.DirectFeed, error) { return nil, nil }

func (*smokeLibrary) Inbox(context.Context, store.InboxFilter) (store.InboxPage, error) {
	return store.InboxPage{Page: 1}, nil
}

func (*smokeLibrary) Processing(context.Context, int64, int64) (store.Processing, error) {
	return store.Processing{}, nil
}

func (*smokeLibrary) RequiresArticleSeq() bool { return true }

func (m *smokeLibrary) AddArticles(_ context.Context, addresses []source.Address, now int64) ([]store.ArticleAddition, error) {
	m.writes = append(m.writes, "add")
	want := m.card.Address
	if len(m.writes) == 2 {
		want.URL = "https://habr.com/en/companies/acme/articles/42/"
	}
	if len(addresses) != 1 || addresses[0] != want || now != cliTime().UnixMilli() {
		return nil, store.ErrInvalid
	}
	return []store.ArticleAddition{{ID: m.card.ID, Inserted: len(m.writes) == 1}}, nil
}

func (m *smokeLibrary) SaveBrowserHTML(_ context.Context, id source.ArticleID, expected int64, raw []byte, seq ...int64) (int64, error) {
	m.writes = append(m.writes, "html")
	if id != m.card.ID || expected != 0 || !slices.Equal(seq, []int64{1}) || !bytes.Equal(raw, m.raw) {
		return 0, store.ErrInvalid
	}
	return 1, nil
}

func (m *smokeLibrary) QueueRebuild(_ context.Context, id source.ArticleID, expected int64, seq ...int64) (int64, error) {
	m.writes = append(m.writes, "rebuild")
	if id != m.card.ID || expected != 1 || !slices.Equal(seq, []int64{1}) {
		return 0, store.ErrInvalid
	}
	return 2, nil
}

func (m *smokeLibrary) Card(_ context.Context, id source.ArticleID) (store.ArticleCard, error) {
	if id != m.card.ID {
		return store.ArticleCard{}, store.ErrNotFound
	}
	return m.card, nil
}

func (m *smokeLibrary) ArticleTarget(ctx context.Context, id source.ArticleID) (source.Address, int64, bool, error) {
	c, err := m.Card(ctx, id)
	return c.Address, c.Current.ID, false, err
}

func (m *smokeLibrary) Snapshot(_ context.Context, id source.ArticleID, n int64) (store.Snapshot, error) {
	for _, v := range m.card.History {
		if id == v.ArticleID && (n == 0 || n == v.ID) {
			return v, nil
		}
	}
	return store.Snapshot{}, store.ErrNotFound
}

func (m *smokeLibrary) ReadArtifact(_ context.Context, a store.Artifact) ([]byte, error) {
	switch a {
	case m.card.Current.HTML:
		return m.raw, nil
	case m.card.Current.MD:
		return []byte(smokeMarkdown), nil
	}
	return nil, store.ErrNotFound
}

func (*smokeLibrary) ImageHashes(context.Context, store.Artifact) (map[string]bool, error) {
	return nil, nil
}

func (m *smokeLibrary) Find(_ context.Context, v url.Values) (search.Results, error) {
	var r search.Results
	if len(v) == 0 {
		r.Empty = true
		return r, nil
	}
	if v.Get("q") != `"свежесть данных"` || m.card.Current.ID == 0 {
		return r, store.ErrInvalid
	}
	r.Page, r.Size, r.Documents = 1, 25, 1
	r.Hits = []search.Hit{{ID: m.card.ID, SnapshotID: m.card.Current.ID, Seq: 1, URL: smokeURL, Title: m.card.Meta.Title, BlockNo: 2}}
	return r, nil
}

func (m *smokeLibrary) Fragment(_ context.Context, id source.ArticleID, n int64, block int, version string) (search.Evidence, error) {
	if id != m.card.ID || block != 2 || version != search.MapVersion {
		return search.Evidence{}, store.ErrNotFound
	}
	if n != m.card.Current.ID {
		return search.Evidence{}, search.ErrChanged
	}
	return search.Evidence{ID: id, SnapshotID: n, Title: m.card.Meta.Title, Text: "Перед публикацией проверим свежесть данных."}, nil
}
