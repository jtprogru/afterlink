package web

import (
	"context"
	"fmt"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type catalogReader struct {
	Reader
	snapshot store.Library
}

func (r *catalogReader) Library(context.Context) (store.Library, error) { return r.snapshot, nil }

type catalogStore struct {
	catalogReader
	*intakeSpy
	inboxReader
	DirectFeeds
	processingStore
	cardActions
	process source.ArticleID
}

func (m *catalogStore) RequiresArticleSeq() bool { return false }

func (m *catalogStore) QueueArticle(_ context.Context, id source.ArticleID, mode string, failed, expected int64, seq ...int64) (int64, error) {
	if m.process == "" || id != m.process || mode != "process" || failed != 0 || expected != 0 || len(seq) != 0 {
		m.t.Fatal("неожиданный QueueArticle", id, mode, failed, expected, seq)
	}
	m.process = ""
	return 1, nil
}

func catalogServer(t *testing.T) (*Server, *catalogStore) {
	t.Helper()
	m := &catalogStore{intakeSpy: &intakeSpy{t: t}}
	t.Cleanup(func() {
		if m.want != nil || m.process != "" {
			t.Error("пропущен AddArticles или QueueArticle")
		}
	})
	return mockServer(t, m), m
}

func catalogAddress(t *testing.T, n int) source.Address {
	t.Helper()
	a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", n))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func catalogRows(t *testing.T, count int) []store.LibraryRow {
	t.Helper()
	rows := make([]store.LibraryRow, count)
	for i := range rows {
		n := count - i
		a := catalogAddress(t, n)
		rows[i] = store.LibraryRow{
			ID: a.ArticleID(), Seq: int64(n), URL: a.URL, Adapter: a.Adapter, Origin: "manual", Status: "waiting",
			Metadata: source.Metadata{Title: fmt.Sprintf("Статья %d", n)},
		}
	}
	return rows
}
