//go:build smoke

package smoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/html"
)

const (
	articleID = "a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"
	card      = "/articles/" + articleID
	original  = "https://habr.com/ru/articles/42/"
	phrase    = "свежесть данных"
	empty     = "articles=0 snapshots=0 jobs=0 batches=0 schedules=0 sources=0 subscriptions=0 feeds=0 discoveries=0 checks=0 attempts=0 queued=0 running=0 retry_wait=0 succeeded=0 failed=0 cancelled=0"
)

func TestClosedServiceLog(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := s.command(ctx, "worker")
	reader, writer, err := os.Pipe()
	check(t, err)
	check(t, reader.Close())
	cmd.Stdout = writer
	var diag bytes.Buffer
	cmd.Stderr = &diag
	check(t, cmd.Start())
	check(t, writer.Close())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	for strings.HasSuffix(s.status(empty), "heartbeat_ms=0") {
		if ctx.Err() != nil {
			t.Fatal("закрытый stdout остановил обработчик")
		}
		time.Sleep(50 * time.Millisecond)
	}
	check(t, cmd.Process.Signal(syscall.SIGTERM))
	check(t, cmd.Wait())
	if diag.Len() != 0 {
		t.Fatal("журнал перенаправлен в stderr")
	}
}

func TestWorker(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	s.status(empty + " heartbeat_ms=0")
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	cmd := s.command(ctx, "worker")
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	check(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	var first string
	for deadline := time.Now().Add(10 * time.Second); ; {
		_, heartbeat, ok := strings.Cut(s.status(empty), "heartbeat_ms=")
		if ok && heartbeat != "0" {
			if first != "" && heartbeat != first {
				break
			}
			first = heartbeat
		}
		if time.Now().After(deadline) {
			t.Fatal("worker не обновил heartbeat")
		}
		time.Sleep(100 * time.Millisecond)
	}
	check(t, cmd.Process.Signal(syscall.SIGTERM))
	check(t, cmd.Wait())
	contains(t, logs.String(), "event=worker.ready", "event=consumer.started", "event=consumer.stopped", "event=service.stopped")
	if strings.Contains(logs.String(), "Afterlink: http://") {
		t.Fatal("worker запустил веб-сервер")
	}
	s.status(empty + " lease_until_ms=0")
}

func TestShutdownWithBrowserPreconnect(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	stop := s.serve()
	// Браузер заранее открыл TCP-соединение без HTTP-запроса.
	c, err := net.DialTimeout("tcp4", "127.0.0.1:"+s.port, time.Second)
	check(t, err)
	defer func() { _ = c.Close() }()
	s.client.CloseIdleConnections()
	s.health() // Сервер принял следующее соединение, пока первое открыто.
	stop(syscall.SIGTERM)
}

func TestEmptySearch(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	s.cli(0, "search rebuild")
	contains(t, s.cli(0, "search status"), "FTS5 доступен", "документов: 0;")
	s.status(empty)
	nonemptyFile(t, filepath.Join(s.dir, "search.sqlite3"))
}

func TestAfterlinkBinary(t *testing.T) {
	s := newInstallation(t)
	if s.cli(0, "--version") == "" || strings.Contains(s.cli(0, "--help"), "import") {
		t.Fatal("пустая версия или устаревшая команда в справке")
	}
	contains(t, s.cli(2, "import"), "неизвестная команда")
	contains(t, s.cli(1, "status"), "не удалось открыть библиотеку")
	absent(t, s.dir)
	s.cli(0, "init")
	s.status(empty + " heartbeat_ms=0 lease_until_ms=0")
	nonemptyFile(t, filepath.Join(s.dir, "afterlink.sqlite3"))
	files, err := os.ReadDir(filepath.Join(s.dir, "objects"))
	check(t, err)
	if len(files) != 0 {
		t.Fatal("после init хранилище не пусто")
	}
	index := filepath.Join(s.dir, "search.sqlite3")
	absent(t, index)
	contains(t, s.cli(1, "init"), "не удалось создать библиотеку")
	s.cli(0, "verify")
	contains(t, s.cli(0, "schedule-once"), "disabled")
	s.cli(0, "work-once")
	s.cli(0, "feeds poll")

	stop := s.serve()
	for _, path := range []string{"/", "/catalog", "/processing", "/sources", "/inbox", "/search"} {
		page := s.get(path)
		contains(t, page.header.Get("Content-Type"), "text/html")
		if strings.Contains(page.body, "/imports") || strings.Contains(page.body, "Импорт") {
			t.Fatalf("%s: найден вход импорта", path)
		}
		for n := range document(t, page.body).Descendants() {
			if n.Data == "input" && attr(n, "type") == "file" {
				t.Fatalf("%s: неожиданная форма загрузки", path)
			}
		}
	}
	for _, path := range []string{"/imports", "/imports/", "/imports/1", "/articles/42"} {
		s.request(path, 404, "", nil)
	}
	for path, mime := range map[string]string{
		"/static/style.css": "text/css", "/favicon.ico": "image/",
		"/apple-touch-icon.png": "image/png", "/apple-touch-icon-precomposed.png": "image/png",
	} {
		asset := s.get(path)
		if len(asset.body) == 0 || !strings.HasPrefix(asset.header.Get("Content-Type"), mime) {
			t.Fatalf("%s: ожидался непустой %s", path, mime)
		}
	}
	s.cli(0, "work-once")
	s.health()
	form := controls(t, s.get("/").body, "/articles")
	form.Set("url", "")
	s.post("/articles", form, 422)
	s.status(empty)
	for _, link := range []string{original, "https://habr.com/en/companies/acme/articles/00042?ref=test#section"} {
		form.Set("url", link)
		redirect := s.post("/articles", form, 303)
		if got := redirect.header.Get("Location"); got != card {
			t.Fatalf("адрес карточки: %s вместо %s", got, card)
		}
	}
	s.status("articles=1 snapshots=0 jobs=0 checks=0 attempts=0")
	page := s.get(card)
	contains(t, page.body, original)
	raw, err := os.ReadFile("testdata/article42.html")
	check(t, err)
	s.upload(page.body, raw)
	queued := s.status("queued=1 jobs=1 attempts=0")
	contains(t, s.cli(1, "serve", "--port", s.port, "--worker"), "не удалось занять локальный порт")
	if s.status("queued=1") != queued {
		t.Fatal("при занятом порте изменились счётчики или heartbeat исполнителя")
	}
	stop(os.Interrupt)

	s.cli(0, "work-once")
	s.cli(0, "verify")
	s.status("articles=1 jobs=1 succeeded=1 checks=0 attempts=0")
	absent(t, index)
	s.cli(0, "search rebuild")
	contains(t, s.cli(0, "search status"), "FTS5 доступен", "документов: 1;")
	s.cli(0, "search update")
	stop = s.serve("--worker")
	page = s.get(card)
	contains(t, page.body, "Сохранена", "Из браузера", original)
	reader := s.get(card + "/read")
	contains(t, reader.body, "Пример", "Проверка", phrase, "const limit = 42")
	contains(t, reader.header.Get("Content-Security-Policy"), "script-src 'none'")
	if strings.Contains(reader.body, "<script") || s.get(card+"/files/html").body != string(raw) {
		t.Fatal("в читалке есть скрипт или изменились исходные байты HTML")
	}
	contains(t, s.get(card+"/files/md").body, "## Проверка", phrase, "const limit = 42")
	oldBlock, oldSnapshot := s.search()
	s.post(card+"/jobs", controls(t, page.body, card+"/jobs"), 303)
	for deadline := time.Now().Add(10 * time.Second); ; {
		// Публикация фиксируется до уведомления поискового индекса.
		status := s.cli(0, "status")
		if slices.Contains(strings.Fields(status), "succeeded=2") && strings.Contains(status, "расхождений с каталогом: 0.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("пересборка или обновление индекса не завершились: %s", status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	stop(syscall.SIGTERM)

	stop = s.serve()
	s.status("articles=1 jobs=2 succeeded=2 checks=0 attempts=0")
	contains(t, s.get(card).body, "Сохранена", "Из браузера", original)
	_, snapshot := s.search()
	if snapshot == oldSnapshot {
		t.Fatal("пересборка не сменила снимок")
	}
	contains(t, s.get(card+"/snapshots/"+oldSnapshot+"/read").body, phrase)
	s.request(oldBlock, 409, "", nil)
	files, err = os.ReadDir(filepath.Join(s.dir, "objects", articleID))
	check(t, err)
	htmlFiles := 0
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".html" {
			htmlFiles++
		}
	}
	if htmlFiles != 1 || s.get(card+"/files/html").body != string(raw) {
		t.Fatal("ожидался один общий HTML")
	}
	stop(os.Interrupt)
	articles := filepath.Join(s.cwd, "articles.txt")
	contains(t, s.cli(0, "export articles", "--output", articles), "articles=1")
	data, err := os.ReadFile(articles)
	check(t, err)
	if string(data) != original+"\n" {
		t.Fatal("ожидалась одна ссылка независимо от числа снимков")
	}
	s.cli(0, "verify")
}

func TestEmptyExport(t *testing.T) {
	s := newInstallation(t)
	s.cli(0, "init")
	for name, want := range map[string]string{"articles": "", "feeds": "{\"version\":1,\"feeds\":[]}\n"} {
		path := filepath.Join(s.cwd, name)
		s.cli(0, "export "+name, "--output", path)
		s.cli(1, "export "+name, "--output", path)
		data, err := os.ReadFile(path)
		check(t, err)
		if string(data) != want {
			t.Fatalf("%s: %q", name, data)
		}
	}
	s.status(empty + " heartbeat_ms=0")
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s не должен существовать: %v", path, err)
	}
}

func nonemptyFile(t *testing.T, path string) {
	t.Helper()
	f, err := os.Lstat(path)
	check(t, err)
	if !f.Mode().IsRegular() || f.Size() == 0 {
		t.Fatalf("%s: ожидался непустой файл", path)
	}
}

func contains(t *testing.T, got string, required ...string) {
	t.Helper()
	for _, want := range required {
		if !strings.Contains(got, want) {
			t.Fatalf("нет строки %q", want)
		}
	}
}

func (s *installation) health() {
	var health struct{ Status string }
	check(s.t, json.Unmarshal([]byte(s.get("/healthz").body), &health))
	if health.Status != "ok" {
		s.t.Fatalf("healthz: %q", health.Status)
	}
}

func (s *installation) post(path string, form url.Values, want int) response {
	s.t.Helper()
	return s.request(path, want, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
}

func document(t *testing.T, body string) *html.Node {
	doc, err := html.Parse(strings.NewReader(body))
	check(t, err)
	return doc
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func controls(t *testing.T, body, action string) url.Values {
	t.Helper()
	for n := range document(t, body).Descendants() {
		if n.Data != "form" || attr(n, "action") != action {
			continue
		}
		values := url.Values{}
		for c := range n.Descendants() {
			key, value := attr(c, "name"), attr(c, "value")
			if key == "csrf" || (key == "mode" && value == "rebuild") {
				values.Set(key, value)
			}
		}
		if values.Get("csrf") != "" && (action != card+"/jobs" || values.Has("mode")) {
			return values
		}
	}
	t.Fatalf("нет формы %s с CSRF и нужным действием", action)
	return nil
}

func (s *installation) upload(body string, raw []byte) {
	path := card + "/html"
	form := controls(s.t, body, path)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	check(s.t, w.WriteField("csrf", form.Get("csrf")))
	part, err := w.CreateFormFile("file", "article42.html")
	check(s.t, err)
	_, err = part.Write(raw)
	check(s.t, err)
	check(s.t, w.Close())
	s.request(path, 303, w.FormDataContentType(), &b)
}

func (s *installation) search() (block, snapshot string) {
	s.t.Helper()
	page := s.get("/search?q=" + url.QueryEscape(`"`+phrase+`"`))
	prefix := "/search/" + articleID + "/"
	for n := range document(s.t, page.body).Descendants() {
		href := attr(n, "href")
		if n.Data != "a" || !strings.HasPrefix(href, prefix) {
			continue
		}
		id, _, ok := strings.Cut(strings.TrimPrefix(href, prefix), "/blocks/")
		if !ok || id == "" || block != "" {
			s.t.Fatal("ожидалась ровно одна ссылка на фрагмент")
		}
		block, snapshot = href, id
	}
	if block == "" {
		s.t.Fatal("не найден фрагмент статьи 42")
	}
	contains(s.t, s.get(block).body, phrase)
	return block, snapshot
}
