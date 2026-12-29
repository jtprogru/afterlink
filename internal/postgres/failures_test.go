//go:build slice

package postgres

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/web"
)

func TestFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	control := os.NewFile(3, "slice.sh")
	if info, err := control.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatal("для одноразового стенда выполните make storage-failures")
	}
	defer func() { _ = control.Close() }()
	open := func() *Library {
		t.Helper()
		l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, os.Getenv("S3_BUCKET")))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := open()
	addr, err := source.Resolve("https://habr.com/ru/articles/45123/")
	if err != nil {
		t.Fatal(err)
	}
	id := addr.ArticleID()
	if _, err := l.AddArticles(ctx, []source.Address{addr}, fixtureTime); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`<article data-article-id="45123"><h1>Сохранность</h1><div id="post-content-body"><p>Проверка перезапуска</p></div></article>`)
	job, err := l.PrepareManual(ctx, id, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	inTwoProcesses(t, ctx, l, "TestFailuresPublish", "SLICE_OPERATION="+job.Operation, "SLICE_TOKEN="+job.Token)
	var snapshot int64
	err = l.conn.QueryRow(ctx, `SELECT current_snapshot_id FROM articles WHERE id=$1 AND revision=1
		AND (SELECT count(*) FROM snapshots WHERE article_id=$1)=1
		AND (SELECT count(*) FROM artifacts WHERE article_id=$1)=2
		AND (SELECT count(*) FROM outbox WHERE article_id=$1)=1
		AND EXISTS (SELECT FROM jobs WHERE operation_id=$2 AND article_id=$1 AND finished_at IS NOT NULL)`, id, job.Operation).Scan(&snapshot)
	if err != nil {
		t.Fatal("ожидалась ровно одна публикация", err)
	}
	t.Logf("два процесса Publish: один снимок %d и одно событие", snapshot)
	md, err := l.ReadSnapshot(ctx, id, snapshot, "md")
	if err != nil || !bytes.Contains(md, []byte("Проверка перезапуска")) {
		t.Fatal("Markdown до перезапуска", err)
	}
	// Прогоняем запрос через маршрутизацию и шаблоны, а не только через Open.
	checkReader := func(lib *Library, status int, message string) {
		t.Helper()
		const host = "127.0.0.1:8000"
		h, err := web.NewReadOnly(lib, host)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, "GET", "/articles/"+string(id)+"/read", nil)
		r.Host, r.RemoteAddr = host, "127.0.0.1:56789"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || !bytes.Contains(w.Body.Bytes(), []byte(message)) {
			t.Fatalf("читалка: HTTP %d, ожидалось %d и %q", w.Code, status, message)
		}
	}
	checkReader(l, 200, "Проверка перезапуска")
	wrong := *l
	wrong.objects = sliceBucket(t, "afterlink-other")
	checkReader(&wrong, 503, "Не совпадает идентификатор или версия библиотеки.")
	dir := t.TempDir()
	path := "/articles/" + string(id) + "/read"
	get, stop, _ := startApp(t, ctx, dir, false)
	get(path, 200, "Проверка перезапуска")
	if _, err := l.conn.Exec(ctx, `UPDATE library_meta SET instance_id=repeat('0',32)`); err != nil {
		t.Fatal(err)
	}
	get(path, 503, "Не совпадает идентификатор или версия библиотеки.")
	if _, err := l.conn.Exec(ctx, `UPDATE library_meta SET instance_id=$1`, l.id); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		service string
		want    error
		message string
	}{{"pg", ErrDatabase, "База данных недоступна."}, {"s3", ErrBucket, "Хранилище файлов недоступно."}} {
		// Только slice.sh управляет контейнерами. До остановки держим живую сессию PostgreSQL.
		if _, err := fmt.Fprintln(control, "stop", tc.service); err != nil {
			t.Fatal(err)
		}
		var state string
		if _, err := fmt.Scan(&state); err != nil || state != "stopped" {
			t.Fatal("остановка", tc.service, err)
		}
		get(path, 503, tc.message)
		stop()
		checkReader(l, 503, tc.message)
		if got, err := Open(ctx, l.sliceConn(), l.objects); got != nil || err != tc.want {
			t.Fatalf("при остановке %s ожидался отказ: %v", tc.service, tc.want)
		}
		if _, err := fmt.Fprintln(control, "start", tc.service); err != nil {
			t.Fatal(err)
		}
		var port, endpoint string
		if _, err := fmt.Scan(&port, &endpoint); err != nil {
			t.Fatal("перезапуск", tc.service, err)
		}
		t.Setenv("PGPORT", port)
		t.Setenv("AWS_ENDPOINT_URL_S3", endpoint)
		get, stop, _ = startApp(t, ctx, dir, false)
		get(path, 200, "Проверка перезапуска")
		reopened := open()
		checkReader(reopened, 200, "Проверка перезапуска")
		var current int64
		err := reopened.conn.QueryRow(ctx, `SELECT current_snapshot_id FROM articles WHERE id=$1 AND revision=1`, id).Scan(&current)
		if err != nil || reopened.id != l.id || current != snapshot {
			t.Fatal("изменилась библиотека или редакция после перезапуска", tc.service, err)
		}
		for kind, want := range map[string][]byte{"html": raw, "md": md} {
			got, err := reopened.ReadSnapshot(ctx, id, snapshot, kind)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatal("потеря снимка после перезапуска", tc.service, kind, err)
			}
		}
		t.Logf("%s: при остановке — %v; после запуска ID, HTML и Markdown совпадают", tc.service, tc.want)
		l = reopened
	}
	stop()
}

func inTwoProcesses(t *testing.T, ctx context.Context, l *Library, test string, env ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := make(chan error, 2)
	// Не отпускаем строку библиотеки, пока оба процесса не дошли до блокировки.
	err := l.write(ctx, func(tx pgx.Tx) error {
		for range 2 {
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+test+"$")
			cmd.Env = append(append(os.Environ(), "PGAPPNAME=slice-writer"), env...)
			cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
			go func() { done <- cmd.Run() }()
		}
		for {
			if _, err := tx.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
				return err
			}
			var waiting int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE application_name='slice-writer' AND cardinality(pg_blocking_pids(pid))>0`).Scan(&waiting)
			if err != nil || waiting == 2 {
				return err
			}
			select {
			case err := <-done:
				t.Fatalf("%s не дождался конкурента: %v", test, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestFailuresPublish(t *testing.T) {
	job := Job{Operation: os.Getenv("SLICE_OPERATION"), Token: os.Getenv("SLICE_TOKEN")}
	if job.Operation == "" || job.Token == "" {
		t.Skip("дочерний процесс TestFailures")
	}
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	l, err := Open(ctx, conn, sliceBucket(t, os.Getenv("S3_BUCKET")))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := l.Publish(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	var committed int64
	err = conn.QueryRow(ctx, `SELECT id FROM snapshots WHERE operation_id=$1`, job.Operation).Scan(&committed)
	if err != nil || snapshot != committed {
		t.Fatal("Publish вернул другой снимок", err)
	}
}
