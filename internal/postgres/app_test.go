//go:build slice

package postgres

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Only loopback is allowed. The process cannot write a library, temporary files or an index.
func appCommand(t *testing.T, ctx context.Context, dir string, args ...string) *exec.Cmd {
	t.Helper()
	bin := os.Getenv("AFTERLINK_PGAPP")
	if !filepath.IsAbs(bin) {
		t.Fatal("выполните make storage-app или make storage-failures")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", append([]string{"-p", `(version 1)(allow default)(deny file-write*)(deny network-outbound)(allow network-outbound (remote ip "localhost:*"))`, bin}, args...)...)
	cmd.Dir = dir
	return cmd
}

func safeOutput(t *testing.T, out string) {
	t.Helper()
	for _, key := range []string{"PGPASSWORD", "AWS_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY_ID"} {
		if strings.Contains(out, os.Getenv(key)) {
			t.Fatal("раскрыты реквизиты")
		}
	}
	if strings.Contains(out, "private-test") {
		t.Fatal("раскрыт адрес")
	}
}

func startApp(t *testing.T, ctx context.Context, dir string, background bool) (get func(string, int, string), stop func(), base string) {
	t.Helper()
	args := []string{"serve", "--port", "0"}
	if background {
		args = append(args, "--worker")
	}
	cmd := appCommand(t, ctx, dir, args...)
	cmd.Env = append(cmd.Environ(), "AFTERLINK_LOG_FORMAT=text", "AFTERLINK_LOG_LEVEL=info")
	var diag bytes.Buffer
	cmd.Stderr = &diag
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	log := bufio.NewReader(pipe)
	line, err := log.ReadString('\n')
	safeOutput(t, line)
	if err != nil || !strings.HasPrefix(line, "Afterlink: http://127.0.0.1:") {
		t.Fatal("ошибка запуска сервера", err)
	}
	base = strings.TrimSpace(strings.TrimPrefix(line, "Afterlink: "))
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get = func(path string, status int, want string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		safeOutput(t, string(data))
		if err != nil || resp.StatusCode != status || !bytes.Contains(data, []byte(want)) {
			t.Fatalf("%s: HTTP %d, ожидалось %d и %q", path, resp.StatusCode, status, want)
		}
	}
	stop = func() {
		t.Helper()
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(log)
		safeOutput(t, string(data))
		if waitErr := cmd.Wait(); err != nil || waitErr != nil || diag.Len() != 0 || !bytes.Contains(data, []byte("event=server.ready")) || !bytes.Contains(data, []byte("event=service.stopped")) || background != bytes.Contains(data, []byte("event=worker.ready")) {
			t.Fatal("остановка сервера или нарушение потоков вывода", err, waitErr)
		}
	}
	return get, stop, base
}

// Разрываем HTTP только после того, как запрос занял общую сессию PostgreSQL.
func abortCatalog(t *testing.T, ctx context.Context, l *Library, base string) {
	t.Helper()
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE public.articles IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(base, "http://")
	browser, err := new(net.Dialer).DialContext(ctx, "tcp4", host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browser.Close() }()
	if _, err := fmt.Fprintf(browser, "GET /catalog HTTP/1.1\r\nHost: %s\r\n\r\n", host); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(4 * time.Second); ; {
		var waiting bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE relation='public.articles'::regclass AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting)
		if err != nil || time.Now().After(deadline) {
			t.Fatal("запрос каталога не занял сессию", err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForAppWriters(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; {
		var blocked int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename=current_user AND cardinality(pg_blocking_pids(pid))>0`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked == 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("не дождались двух конкурирующих записей", blocked)
		}
		if _, err := tx.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Запускаем два CLI на одной библиотеке, отпускаем их только после обеих попыток записи.
func raceApp(t *testing.T, ctx context.Context, l *Library, dir string, want []string, args ...string) {
	t.Helper()
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT FROM public.library_meta FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	var cmds [2]*exec.Cmd
	var out [2]bytes.Buffer
	for i := range cmds {
		cmd := appCommand(t, ctx, dir, args...)
		cmd.Stdout, cmd.Stderr = &out[i], &out[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}()
		cmds[i] = cmd
	}
	waitForAppWriters(t, ctx, tx)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var got []string
	for i, cmd := range cmds {
		err := cmd.Wait()
		safeOutput(t, out[i].String())
		if err != nil {
			t.Fatal(args[0], err, out[i].String())
		}
		got = append(got, strings.TrimSpace(out[i].String()))
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatal(args[0], got, "вместо", want)
	}
}

func TestApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	dir := t.TempDir()
	cli := func(code int, want string, args ...string) string {
		t.Helper()
		cmd := appCommand(t, ctx, dir, args...)
		data, err := cmd.CombinedOutput()
		safeOutput(t, string(data))
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || !bytes.Contains(data, []byte(want)) {
			t.Fatalf("%s: %v, ожидался код %d и %q, получено %q", args[0], err, code, want, data)
		}
		return string(data)
	}
	cli(0, "pgapp", "--version")
	cli(2, "--data-dir больше не поддерживается", "status", "--data-dir", dir)
	cli(1, "база данных", "status")
	cli(0, "Создана", "init")
	cli(1, "не выполнена", "init")
	empty := cli(0, "jobs=0 ", "status")
	for _, key := range []string{"articles", "snapshots", "batches", "schedules", "feeds", "discoveries", "attempts", "outbox_pending"} {
		if !strings.Contains(empty, key+"=0 ") {
			t.Fatal("непустая библиотека после init", key, empty)
		}
	}
	cli(0, "objects=0 bytes=0 reserved=0 unreferenced=0", "verify")
	cli(0, "disabled", "schedule-once", "--at", "2030-01-01T00:00:00Z")
	cli(0, "Лент: 0; ошибок: 0", "feeds", "poll")
	cli(0, "claimed=false", "work-once")
	if got := cli(0, "jobs=0 ", "status"); got != empty {
		t.Fatal("пустой проход изменил библиотеку", got)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(key string) {
		t.Helper()
		a, err := source.Resolve("https://habr.com/ru/articles/" + key + "/")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.AddArticles(ctx, []source.Address{a}, fixtureTime); err != nil {
			t.Fatal(err)
		}
		j, err := l.StartDownload(ctx, a.ArticleID(), 0)
		if err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`<article data-article-id="%s"><h1>Проверка %s</h1><div id="post-content-body"><p>Уцелевший документ %s</p></div></article>`, key, key, key)
		if _, err := l.CheckpointHTML(ctx, j, []byte(raw), source.Metadata{Title: "Проверка " + key}); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `UPDATE jobs SET lease_until=clock_timestamp() WHERE operation_id=$1`, j.Operation); err != nil {
			t.Fatal(err)
		}
	}
	seed("81001")
	cli(0, "snapshots=1 ", "status") // Контрольная точка HTML.
	raceApp(t, ctx, l, dir, []string{"claimed=false", "claimed=true"}, "work-once")
	cli(0, "snapshots=2 ", "status") // Одна опубликованная пара.
	seed("81002")
	cli(0, "markdown=1 indexed=0 lag=1", "search", "status")
	cli(0, "delivered=1", "search", "update")
	cli(0, "rebuilt=1", "search", "rebuild")
	if _, err := l.conn.Exec(ctx, `DELETE FROM public.search_parts`); err != nil {
		t.Fatal(err)
	}
	cli(0, "markdown=1 indexed=0 lag=1", "search", "status")
	cli(0, "delivered=1", "search", "update")
	cli(0, "markdown=1 indexed=1 lag=0", "search", "status")
	cli(0, "objects=3 ", "verify")
	id, _, err := l.AddFeed(ctx, "Не опрашивать", "https://demo.example/private-test?token=private-test", 30)
	if err != nil || l.ControlFeed(ctx, id, 1, "enable", fixtureTime) != nil {
		t.Fatal("не удалось добавить ленту")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cli(1, "не удалось занять локальный порт", "serve", "--worker", "--port", fmt.Sprint(ln.Addr().(*net.TCPAddr).Port))
	for _, background := range []bool{false, true} {
		get, stop, base := startApp(t, ctx, dir, background)
		get("/healthz", 200, `"ok"`)
		get("/sources", 200, "Не опрашивать")
		if background {
			deadline := time.Now().Add(10 * time.Second)
			for {
				status, err := l.IndexStatus(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(status, "markdown=2 indexed=2 lag=0") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("worker или индексатор не завершили работу", status)
				}
				get("/healthz", 200, `"ok"`)
				time.Sleep(25 * time.Millisecond)
			}
			get("/search?q=81002", 200, "Уцелевший документ")
		} else {
			abortCatalog(t, ctx, l, base)
			get("/catalog", 200, "Проверка 81001")
			cli(0, "markdown=1 indexed=1 lag=0", "search", "status")
		}
		stop()
	}
	// Дождаться блокировки обоих потребителей на строке библиотеки и остановить
	// процесс, не отпуская блокировку. Для HTTP в это время остаётся своя сессия.
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT FROM public.library_meta FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	get, stop, _ := startApp(t, ctx, dir, true)
	waitForAppWriters(t, ctx, tx)
	get("/healthz", 200, `"ok"`)
	stop()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	seed("81003")
	cmd := appCommand(t, ctx, dir, "worker")
	var log, diag bytes.Buffer
	cmd.Env = append(cmd.Environ(), "AFTERLINK_LOG_FORMAT=text", "AFTERLINK_LOG_LEVEL=info")
	cmd.Stdout, cmd.Stderr = &log, &diag
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); ; {
		c, err := l.indexCounts(ctx)
		if err != nil || time.Now().After(deadline) {
			t.Fatal("отдельный worker не завершил публикацию и индексацию", c, err)
		}
		if c.indexed == 3 && c.pending == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	safeOutput(t, log.String())
	if err != nil || diag.Len() != 0 || strings.Contains(log.String(), "Afterlink: http://") || !strings.Contains(log.String(), "event=job.finished") || !strings.Contains(log.String(), "outcome=published") || !strings.Contains(log.String(), "event=service.stopped") {
		t.Fatal("отдельный worker", err)
	}
	list, err := l.Feeds(ctx)
	if err != nil || len(list) != 1 || list[0].LastAttemptAt != 0 {
		t.Fatal("самопроизвольный опрос лент")
	}
	cli(0, "succeeded=3", "status")
	cli(0, "objects=6 ", "verify")
	if err := l.EnableSchedule(ctx, store.Schedule{Period: 1, Zone: "UTC", Cap: 1}, 100000); err != nil {
		t.Fatal(err)
	}
	a, err := source.Resolve("https://habr.com/ru/articles/81004/")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AddArticles(ctx, []source.Address{a}, 110000); err != nil {
		t.Fatal(err)
	}
	raceApp(t, ctx, l, dir, []string{"early", "scheduled"}, "schedule-once", "--at", "1970-01-01T00:02:40Z")
	cli(0, "queued=1 ", "status")
	if _, err := conn.Exec(ctx, `UPDATE library_meta SET schema_version=schema_version+1`); err != nil {
		t.Fatal(err)
	}
	cli(1, "не совпадает", "work-once")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("запись в рабочий каталог", err)
	}
}
