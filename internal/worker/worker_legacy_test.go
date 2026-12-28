//go:build slice && !pgapp

package worker

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Только старый Worker продлевает аренду по таймеру и вызывает search.Notify.
type legacyWorker struct {
	*publicationQueue
	*store.Store
	dir string
	id  source.ArticleID
}

func legacySetup(t *testing.T) *legacyWorker {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "library")
	if err := store.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	a, err := source.Resolve(original)
	if err != nil {
		t.Fatal(err)
	}
	q := newPublicationQueue(t)
	q.client.Store = s
	id, _, err := s.AddArticle(t.Context(), a, q.ms)
	if err != nil {
		t.Fatal(err)
	}
	return &legacyWorker{q, s, dir, id}
}

func (f *legacyWorker) browser(t *testing.T, raw string) {
	t.Helper()
	ctx := t.Context()
	h, err := archive.Put(ctx, f.dir, f.id, "html", "manual", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Write(ctx, func(tx *sql.Tx) error {
		aid, err := store.InsertArtifact(ctx, tx, h)
		if err != nil {
			return err
		}
		_, err = store.EnqueueTx(ctx, tx, f.id, "browser", aid, 0, f.ms)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *legacyWorker) run(t *testing.T, w *Worker) {
	t.Helper()
	if _, err := w.Once(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRenewDuringGET(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := legacySetup(t)
		f.client.Now = time.Now
		id, err := f.Enqueue(t.Context(), f.id, "process", 0, 0, f.ms)
		if err != nil {
			t.Fatal(err)
		}
		f.send = func(*http.Request) (*http.Response, error) {
			time.Sleep(11 * time.Second)
			want := time.Now().Add(-time.Second).UnixMilli()
			var beat, lease int64
			if err := f.DB.QueryRow(`SELECT heartbeat_at,lease_until FROM worker_status,jobs WHERE jobs.id=?`, id).Scan(&beat, &lease); err != nil || beat != want || lease != want+60000 {
				t.Fatal("нет сигнала и продления во время GET", err, beat, lease)
			}
			return reply(200, "text/html", page), nil
		}
		f.run(t, New(f.Store, f.client))
		f.finishedEvent(t, "published", "INFO")
	})
}

func TestNotifyFailureLog(t *testing.T) {
	f := legacySetup(t)
	if err := os.WriteFile(filepath.Join(f.dir, "search.sqlite3"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.browser(t, page)
	f.run(t, New(f.Store, f.client))
	e := f.finishedEvent(t, "published", "INFO")
	warnings := f.events(t, "index.failed")
	card, err := f.Card(t.Context(), f.id)
	if err != nil || e["snapshot_id"] != float64(card.Current.ID) || len(warnings) != 1 || warnings[0]["component"] != "indexer" || warnings[0]["level"] != "WARN" {
		t.Fatal("ошибка индекса смешана с публикацией", err)
	}
}

func TestPublicationSearch(t *testing.T) {
	f := legacySetup(t)
	if _, err := search.Rebuild(t.Context(), f.Store); err != nil {
		t.Fatal(err)
	}
	find := func(q string) []search.Hit {
		t.Helper()
		r, err := search.Find(t.Context(), f.Store, url.Values{"q": {q}})
		if err != nil {
			t.Fatal(err)
		}
		return r.Hits
	}
	f.browser(t, strings.ReplaceAll(page, "Тело публикации", "firstedition"))
	f.run(t, New(f.Store, f.client))
	first, err := f.Card(t.Context(), f.id)
	if hits := find("firstedition"); err != nil || len(hits) != 1 || hits[0].SnapshotID != first.Current.ID {
		t.Fatal("индекс не получил публикацию", err)
	}
	f.browser(t, strings.ReplaceAll(page, "Тело публикации", "secondedition"))
	w := New(f.Store, f.client)
	w.convert = func(context.Context, *source.Document, string) ([]byte, error) { return nil, errors.New("сбой") }
	f.run(t, w)
	if len(find("secondedition")) != 0 || len(find("firstedition")) != 1 {
		t.Fatal("неудачная конвертация сменила редакцию в индексе")
	}
	if _, err := f.Enqueue(t.Context(), f.id, "retry", 0, 0, f.ms); err != nil {
		t.Fatal(err)
	}
	f.run(t, New(f.Store, f.client))
	if len(find("secondedition")) != 1 || len(find("firstedition")) != 0 {
		t.Fatal("повтор не заменил текст в индексе")
	}
}
