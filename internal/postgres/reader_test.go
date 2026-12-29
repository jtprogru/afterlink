//go:build slice

package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"reflect"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func testReader(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	addr, _ := source.Resolve("https://habr.com/ru/articles/75129/")
	manual, _ := source.Resolve("https://habr.com/ru/articles/42/")
	pending, _ := source.Resolve("https://habr.com/ru/articles/75130/")
	absent, _ := source.Resolve("https://habr.com/ru/articles/99999/")
	id := addr.ArticleID()
	reader := *l
	reader.objects = duringRead{l.objects, func() {
		if l.sliceConn().PgConn().TxStatus() != 'I' || l.sliceConn().PgConn().IsBusy() {
			t.Fatal("чтение объекта с открытым запросом или транзакцией")
		}
	}}
	if err := l.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if downloadFailure("неизвестное значение") != "Не удалось обработать статью" {
		t.Fatal("неизвестная ошибка попала в карточку без проверки")
	}
	c, err := l.Card(ctx, id)
	if err != nil || c.Address != addr || c.ID != id || c.Status != "saved" || c.Busy || c.ManualPair || c.Error != "Не удалось извлечь статью из HTML" || len(c.History) != 3 {
		t.Fatal("после неудачного обновления должна остаться доступная пара и история", c, err)
	}
	current, first, checkpoint := c.History[0], c.History[1], c.History[2]
	if !reflect.DeepEqual(c.Current, current) || current.ID <= first.ID || first.ID <= checkpoint.ID || current.MD.ID == 0 || first.MD.ID == 0 || checkpoint.MD.ID != 0 || first.HTML != checkpoint.HTML || first.HTML == current.HTML {
		t.Fatal("порядок снимков или состав пар", c.History)
	}
	if a, v, busy, err := l.ArticleTarget(ctx, id); err != nil || a != addr || v != current.ID || busy {
		t.Fatal("текущий адрес", a, v, busy, err)
	}
	hash := article.ImageHash("https://habrastorage.org/a.png")
	for _, v := range c.History {
		got, err := l.Snapshot(ctx, id, v.ID)
		if err != nil || !reflect.DeepEqual(got, v) || v.CreatedAt < c.CreatedAt || v.ArticleID != id || v.HTML.HTMLOrigin != "auto" {
			t.Fatal("снимок по номеру", v, err)
		}
		want := "Автозагрузка"
		if v.ID == current.ID {
			want = "Обновление"
		}
		for _, a := range []store.Artifact{v.HTML, v.MD} {
			if a.ID == 0 {
				continue
			}
			if data, err := reader.ReadArtifact(ctx, a); err != nil || !bytes.Contains(data, []byte(want)) {
				t.Fatal("содержимое снимка", v.ID, a.Kind, err)
			}
		}
		if hashes, err := l.ImageHashes(ctx, v.HTML); err != nil || len(hashes) != 1 || !hashes[hash] {
			t.Fatal("иллюстрации снимка", v.ID, hashes, err)
		}
	}
	images, _ := source.Resolve("https://habr.com/ru/articles/71234/")
	latest, err := l.Snapshot(ctx, images.ArticleID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if hashes, err := l.ImageHashes(ctx, latest.HTML); err != nil || len(hashes) != 1 || !hashes[article.ImageHash("https://habrastorage.org/example.png")] {
		t.Fatal("незавершённые резервы не являются иллюстрациями", hashes, err)
	}
	var edited int64
	if err := second.conn.QueryRow(ctx, `INSERT INTO public.metadata_overrides(article_id,snapshot_id,title,author)
		SELECT id,current_snapshot_id,'Правка','Автор' FROM public.articles WHERE id=$1 RETURNING snapshot_id`, manual.ArticleID()).Scan(&edited); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := second.conn.Exec(ctx, `DELETE FROM public.metadata_overrides WHERE article_id=$1 AND snapshot_id=$2`, manual.ArticleID(), edited); err != nil {
			t.Error(err)
		}
	}()
	m, err := l.Card(ctx, manual.ArticleID())
	if err != nil || !m.ManualPair || len(m.History) != 2 || m.Meta.Title != "Правка" || m.Current.Meta.Author != "Автор" || m.History[0].Meta.Title != "HTTP" {
		t.Fatal("правка текущей проекции, а не истории", m, err)
	}
	if v, err := l.Snapshot(ctx, m.ID, 0); err != nil || !reflect.DeepEqual(v, m.Current) {
		t.Fatal("текущая версия с правками", v, err)
	}
	if v, err := l.Snapshot(ctx, m.ID, m.Current.ID); err != nil || !reflect.DeepEqual(v, m.History[0]) {
		t.Fatal("архивная версия без правок", v, err)
	}
	if hashes, err := l.ImageHashes(ctx, m.Current.HTML); err != nil || len(hashes) != 0 {
		t.Fatal("статья без иллюстраций", hashes, err)
	}
	catalog, err := l.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[source.ArticleID]store.LibraryRow)
	for i, row := range catalog.Articles {
		if i > 0 && catalog.Articles[i-1].Seq <= row.Seq {
			t.Fatal("порядок добавления")
		}
		rows[row.ID] = row
	}
	if r := rows[id]; r.Status != "saved" || r.Manual || !r.HasError || r.HTMLID != current.HTML.ID || r.MDID != current.MD.ID || r.Title != c.Meta.Title {
		t.Fatal("обновление в каталоге", r)
	}
	if r := rows[m.ID]; !r.Manual || r.HasError || r.Title != "Правка" || r.Author != "Автор" {
		t.Fatal("ручная пара в каталоге", r)
	}
	if r := rows[pending.ArticleID()]; r.Status != "waiting" || r.Active != "running" || r.HTMLID != 0 || r.Title != "" {
		t.Fatal("неопубликованный резерв в каталоге", r)
	}
	if v, err := l.Card(ctx, pending.ArticleID()); err != nil || !v.Busy || v.Status != "waiting" || v.Current.ID != 0 || len(v.History) != 0 {
		t.Fatal("неопубликованный резерв в карточке", v, err)
	}
	if _, err := l.Snapshot(ctx, pending.ArticleID(), 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("резерв без снимка", err)
	}
	if _, err := l.Snapshot(ctx, m.ID, current.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("чужой снимок", err)
	}
	if _, err := l.Card(ctx, absent.ArticleID()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("нет карточки", err)
	}
	if _, _, _, err := l.ArticleTarget(ctx, absent.ArticleID()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("нет адреса", err)
	}
	fake := current.HTML
	fake.ID = first.HTML.ID
	if b, err := l.ReadArtifact(ctx, fake); !errors.Is(err, store.ErrInvalid) || b != nil {
		t.Fatal("подмена дескриптора", err)
	}
	if _, err := l.ImageHashes(ctx, fake); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("подмена HTML для картинок", err)
	}
	if _, err := second.conn.Exec(ctx, `UPDATE public.articles SET current_snapshot_id=$2 WHERE id=$1`, id, checkpoint.ID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := second.conn.Exec(ctx, `UPDATE public.articles SET current_snapshot_id=$2 WHERE id=$1`, id, current.ID); err != nil {
			t.Error(err)
		}
	}()
	if v, err := l.Card(ctx, id); err != nil || v.Status != "html" || v.Current.ID != checkpoint.ID || len(v.History) != 3 {
		t.Fatal("текущий снимок определяется указателем, а не максимальным номером", v, err)
	}
	if _, err := second.conn.Exec(ctx, `UPDATE public.snapshots SET html_id=md_id,md_id=html_id WHERE id=$1`, first.ID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := second.conn.Exec(ctx, `UPDATE public.snapshots SET html_id=$2,md_id=$3 WHERE id=$1`, first.ID, first.HTML.ID, first.MD.ID); err != nil {
			t.Error(err)
		}
	}()
	v, err := l.Snapshot(ctx, id, first.ID)
	if err != nil || v.ID != first.ID || v.HTML.ID == 0 || v.MD.ID == 0 || v.HTML.Validate() == nil || v.MD.Validate() == nil {
		t.Fatal("нельзя выдать Markdown вместо HTML и наоборот", v, err)
	}
	broken := *l
	for _, cause := range []error{fs.ErrNotExist, store.ErrInvalid} {
		broken.objects = damagedReader{l.objects, current.HTML.Key, cause}
		if b, err := broken.ReadArtifact(ctx, current.HTML); !errors.Is(err, cause) || b != nil {
			t.Fatal("повреждённый объект", err)
		}
	}
	broken.objects = sliceBucket(t, "afterlink-other")
	if err := broken.Health(ctx); !errors.Is(err, ErrBinding) {
		t.Fatal("подмена бакета", err)
	}
	if _, err := broken.ReadArtifact(ctx, current.HTML); !errors.Is(err, ErrBinding) {
		t.Fatal("чтение из чужого бакета", err)
	}
}

type damagedReader struct {
	Objects
	key   string
	cause error
}

func (b damagedReader) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if key != b.key {
		return b.Objects.Open(ctx, key)
	}
	if b.cause == fs.ErrNotExist {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader([]byte("broken"))), nil
}
