//go:build slice

package postgres

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type partialListing struct{ Objects }

type alteredListing struct {
	Objects
	omit string
}

func (b alteredListing) List(ctx context.Context, visit func(string, int64) error) error {
	if err := b.Objects.List(ctx, func(k string, n int64) error {
		if k == b.omit {
			return nil
		}
		return visit(k, n)
	}); err != nil {
		return err
	}
	return visit("unregistered", 42)
}

func (b partialListing) List(ctx context.Context, visit func(string, int64) error) error {
	if err := b.Objects.List(ctx, visit); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func testInventory(t *testing.T, ctx context.Context, l *Library) {
	t.Helper()
	// Keep one incomplete manual pair for the cold-restore test. No copy of
	// the original upload will be available to the restoring process.
	a, err := source.Resolve("https://habr.com/ru/articles/75130/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	interrupted := *l
	interrupted.objects = interruptedUpload{l.objects}
	j, err := interrupted.PrepareManual(ctx, a.ArticleID(), 0, []byte(`<article data-article-id="75130"><h1>Возобновление</h1><div id="post-content-body"><p>Уцелевший HTML</p></div></article>`))
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	r, err := l.reservation(ctx, j)
	if err != nil || !r.htmlConfirmed {
		t.Fatal("не подтвержден HTML", err)
	}
	// У 75129 есть контрольная точка, две пары с картинками и отказ до записи HTML.
	published, err := source.Resolve("https://habr.com/ru/articles/75129/")
	if err != nil {
		t.Fatal(err)
	}
	reject := func(name string, changes ...string) {
		t.Run(name, func(t *testing.T) {
			tx, err := l.conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := tx.Rollback(ctx); err != nil {
					t.Error(err)
				}
			}()
			for _, change := range changes {
				if tag, err := tx.Exec(ctx, change, published.ArticleID()); err != nil || tag.RowsAffected() == 0 {
					t.Fatal("не удалось повредить связь", tag, err)
				}
			}
			if refs, err := references(ctx, l.conn); !errors.Is(err, store.ErrConflict) || refs != nil {
				t.Fatal("не замечена подмена связи", len(refs), err)
			}
		})
	}
	const olderPair = ` FROM snapshots n WHERE s.article_id=$1 AND s.md_id IS NOT NULL AND n.article_id=s.article_id AND s.id<n.id`
	reject("HTML из другой пары", `UPDATE snapshots s SET html_id=n.html_id`+olderPair)
	reject("Markdown из другой пары", `UPDATE snapshots s SET md_id=n.md_id`+olderPair)
	reject("переставлены HTML и Markdown", `UPDATE snapshots SET html_id=md_id,md_id=html_id WHERE article_id=$1 AND md_id IS NOT NULL`)
	reject("снимок без Markdown не контрольная точка", `UPDATE jobs SET checkpoint_id=NULL WHERE article_id=$1 AND checkpoint_id IS NOT NULL`)
	reject("подмена владельца HTML", `UPDATE jobs SET html_key=NULL,html_size=NULL,html_sha256=NULL,metadata=NULL,html_confirmed=false,
		html_source=(SELECT operation_id FROM jobs WHERE article_id=$1 AND checkpoint_id IS NOT NULL)
		WHERE article_id=$1 AND checkpoint_id IS NULL AND html_key IS NOT NULL`)
	reject("утрачен дескриптор Markdown", `UPDATE jobs SET md_key=NULL,md_size=NULL,md_sha256=NULL,md_confirmed=false
		WHERE article_id=$1 AND checkpoint_id IS NOT NULL`)
	reject("картинка у задания без HTML", `UPDATE images SET operation_id=(SELECT operation_id FROM jobs WHERE article_id=$1 AND failure IS NOT NULL)
		WHERE article_id=$1 AND operation_id IN (SELECT operation_id FROM jobs WHERE checkpoint_id IS NOT NULL)`)
	reject("переставлены артефакты картинок", `UPDATE images SET img_id=NULL WHERE article_id=$1`,
		`UPDATE images i SET img_id=b.id FROM artifacts b WHERE i.article_id=$1 AND b.article_id=i.article_id AND b.kind='img' AND b.object_key<>i.object_key`)

	var registered int
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FROM artifacts`).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	var imageKey string
	verified, err := l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
		if int64(len(data)) != a.Size || seen[a.Key] {
			t.Fatal("размер или дубль")
		}
		if a.ArticleID == published.ArticleID() && a.Kind == "img" {
			imageKey = a.Key
		}
		seen[a.Key] = true
		return nil
	})
	if err != nil || len(seen) <= registered || verified.Objects != len(seen) || verified.Unreferenced != 0 || verified.NotUploaded != 108 || !seen[r.html.Key] || seen[r.md.Key] {
		t.Fatal("архив с незавершенными заданиями", verified, registered, err)
	}
	card, err := l.Card(ctx, published.ArticleID())
	if err != nil || len(card.History) != 3 || imageKey == "" {
		t.Fatal("нужны две пары, контрольная точка и иллюстрация", err)
	}
	partial := *l
	for _, key := range []string{card.History[1].MD.Key, card.History[2].HTML.Key, imageKey} {
		partial.objects = alteredListing{l.objects, key}
		if v, err := partial.WalkArchive(ctx, nil); !errors.Is(err, store.ErrNotFound) || v != (ArchiveStats{}) {
			t.Fatal("не замечена потеря объекта", key, v, err)
		}
	}
	partial.objects = damagedReader{l.objects, card.Current.MD.Key, store.ErrInvalid}
	if v, err := partial.WalkArchive(ctx, nil); !errors.Is(err, store.ErrInvalid) || v != (ArchiveStats{}) {
		t.Fatal("не замечена подмена текущего Markdown", v, err)
	}
	partial.objects = alteredListing{l.objects, ""}
	if v, err := partial.WalkArchive(ctx, nil); err != nil || v.Unreferenced != 1 || v.UnreferencedBytes != 42 {
		t.Fatal("неучтённый объект", v, err)
	}
	partial.objects = alteredListing{l.objects, r.html.Key}
	if v, err := partial.WalkArchive(ctx, nil); !errors.Is(err, store.ErrNotFound) || v != (ArchiveStats{}) {
		t.Fatal("не замечена потеря подтвержденного HTML", v, err)
	}
	partial.objects = partialListing{l.objects}
	if v, err := partial.WalkArchive(ctx, nil); !errors.Is(err, io.ErrUnexpectedEOF) || v != (ArchiveStats{}) {
		t.Fatal("неполный список выдан за инвентаризацию", v, err)
	}
	if v, err := l.WalkArchive(ctx, func(store.Artifact, []byte) error { return io.ErrShortWrite }); !errors.Is(err, io.ErrShortWrite) || v != (ArchiveStats{}) {
		t.Fatal("неудачная выгрузка", v, err)
	}
}
