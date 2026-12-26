//go:build slice

package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"testing"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Use a real, decodable image so the same fixture works in Chromium.
func chart(t *testing.T, red uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 320, 64))
	for i, h := range []int{14, 22, 18, 37, 44, 40, 52, 61} {
		for y := 64 - h; y < 64; y++ {
			for x := 40*i + 4; x < 40*i+36; x++ {
				img.SetRGBA(x, y, color.RGBA{R: red, G: 112, B: 62, A: 255})
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type failedImagePut struct{ Objects }

func (failedImagePut) PutIfAbsent(context.Context, string, []byte) error { return io.ErrClosedPipe }

func testImages(t *testing.T, ctx context.Context, l, second *Library) {
	t.Helper()
	addr, _ := source.Resolve("https://habr.com/ru/articles/71234/")
	other, _ := source.Resolve("https://habr.com/ru/articles/71235/")
	if _, err := l.AddArticles(ctx, []source.Address{addr, other}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	id := addr.ArticleID()
	raw := []byte(`<article data-article-id="71234"><h1>Картинки</h1><div id="post-content-body"><p>Проверка</p><img src="https://habrastorage.org/example.png"></div></article>`)
	j, err := l.PrepareManual(ctx, id, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	hash := article.ImageHash("https://habrastorage.org/example.png")
	png, changed := chart(t, 255), chart(t, 80)
	for _, tc := range []struct {
		hash string
		data []byte
		mime string
	}{
		{"../img", png, "image/png"}, {hash, png, "image/jpeg"}, {hash, []byte("<svg/>"), "image/svg+xml"},
		{hash, append(png, make([]byte, 8<<20)...), "image/png"},
	} {
		if err := l.SaveImage(ctx, j, tc.hash, tc.data, tc.mime); !errors.Is(err, store.ErrInvalid) {
			t.Fatal("недопустимая картинка", err)
		}
	}
	if n, err := l.CachedImage(ctx, j, hash); err != nil || n != 0 {
		t.Fatal("нет резерва", n, err)
	}
	broken := *l
	broken.objects = failedImagePut{l.objects}
	if err := broken.SaveImage(ctx, j, hash, png, "image/png"); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("обрыв до PUT", err)
	}
	if n, err := second.CachedImage(ctx, j, hash); err != nil || n != 0 {
		t.Fatal("нет объекта после резерва", n, err)
	}
	if err := second.SaveImage(ctx, j, hash, changed, "image/png"); !errors.Is(err, store.ErrImageChanged) {
		t.Fatal("подмена зарезервированных байтов", err)
	}
	if n, err := l.CachedImage(ctx, j, hash); err != nil || n != 0 {
		t.Fatal("подмена не должна записать объект", n, err)
	}
	broken.objects = brokenReads{l.objects}
	if err := broken.SaveImage(ctx, j, hash, png, "image/png"); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("обрыв после PUT", err)
	}
	if n, err := broken.CachedImage(ctx, j, hash); !errors.Is(err, io.ErrUnexpectedEOF) || n != 0 {
		t.Fatal("сбой чтения не равен отсутствию", n, err)
	}
	broken.objects = duringRead{l.objects, func() {
		if _, err := second.conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, j.Operation); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := broken.CachedImage(ctx, j, hash); !errors.Is(err, store.ErrLease) {
		t.Fatal("аренда истекла во время проверки S3", err)
	}
	taken, err := second.Reclaim(ctx, j.Operation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.CachedImage(ctx, j, hash); !errors.Is(err, store.ErrLease) {
		t.Fatal("устаревшая аренда", err)
	}
	if n, err := second.CachedImage(ctx, taken, hash); err != nil || n != int64(len(png)) {
		t.Fatal("восстановление из S3 без сайта", n, err)
	}
	// Незавершённые PUT тоже занимают место. Повтор по тому же хешу не тратит лимит.
	broken.objects = failedImagePut{l.objects}
	checkLimit := func(job Job, data []byte, count int) {
		t.Helper()
		for k := range count {
			key := article.ImageHash(fmt.Sprintf("https://habrastorage.org/%d.png", k))
			if err := broken.SaveImage(ctx, job, key, data, "image/png"); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatal("преждевременный отказ до PUT", k, err)
			}
		}
		if err := broken.SaveImage(ctx, job, article.ImageHash("extra"), png, "image/png"); !errors.Is(err, store.ErrInvalid) {
			t.Fatal("превышение лимита", count, err)
		}
	}
	checkLimit(taken, png, 99)
	if err := l.SaveImage(ctx, taken, hash, png, "image/png"); err != nil {
		t.Fatal("повтор при исчерпанном лимите", err)
	}
	first, err := second.Publish(ctx, taken)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SaveImage(ctx, taken, hash, png, "image/png"); !errors.Is(err, store.ErrLease) {
		t.Fatal("завершённое задание", err)
	}
	if _, _, err := l.ReadImage(ctx, other.ArticleID(), first, hash); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("чужая статья", err)
	}
	if _, _, err := l.ReadImage(ctx, id, first, article.ImageHash("other")); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("чужой адрес", err)
	}
	next, err := l.PrepareManual(ctx, id, first, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE jobs SET expected_snapshot_id=NULL WHERE operation_id=$1`, next.Operation); err != nil {
		t.Fatal(err)
	}
	if err := l.SaveImage(ctx, next, hash, changed, "image/png"); !errors.Is(err, store.ErrConflict) {
		t.Fatal("устаревший снимок", err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE jobs SET expected_snapshot_id=$2 WHERE operation_id=$1`, next.Operation, first); err != nil {
		t.Fatal(err)
	}
	if n, err := second.CachedImage(ctx, next, hash); err != nil || n != 0 {
		t.Fatal("кеш прежней редакции", n, err)
	}
	if err := l.SaveImage(ctx, next, hash, changed, "image/png"); err != nil {
		t.Fatal(err)
	}
	large := make([]byte, 8<<20)
	copy(large, png)
	if err := broken.SaveImage(ctx, next, article.ImageHash("remainder"), large[:len(large)-len(changed)], "image/png"); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	checkLimit(next, large, 7)
	var unchanged bool
	err = second.conn.QueryRow(ctx, `SELECT current_snapshot_id=$2 AND revision=1 AND
		(SELECT count(*) FROM outbox WHERE article_id=$1)=1 FROM articles WHERE id=$1`, id, first).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatal("картинка изменила версию текста", err)
	}
	last, err := l.Publish(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	for version, want := range map[int64][]byte{first: png, last: changed} {
		got, mime, err := second.ReadImage(ctx, id, version, hash)
		if err != nil || mime != "image/png" || !bytes.Equal(got, want) {
			t.Fatal("картинка редакции", version, mime, err)
		}
	}
	if _, err := l.conn.Exec(ctx, `UPDATE images SET mime='image/jpeg' WHERE operation_id=$1 AND url_hash=$2`, next.Operation, hash); err != nil {
		t.Fatal(err)
	}
	if got, _, err := second.ReadImage(ctx, id, last, hash); !errors.Is(err, store.ErrInvalid) || got != nil {
		t.Fatal("подмена MIME в хранилище", err)
	}
	if _, err := l.WalkArchive(ctx, nil); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("проверка пропустила неверный MIME", err)
	}
	if _, err := l.conn.Exec(ctx, `UPDATE images SET mime='image/png' WHERE operation_id=$1 AND url_hash=$2`, next.Operation, hash); err != nil {
		t.Fatal(err)
	}
}
