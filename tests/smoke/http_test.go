//go:build smoke

package smoke

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net"
	"net/url"
	"os"
	"path/filepath"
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
)

func (s *installation) preconnect() {
	t := s.t
	stop := s.serve()
	// Браузер заранее открыл TCP-соединение без HTTP-запроса.
	c, err := net.DialTimeout("tcp4", "127.0.0.1:"+s.port, time.Second)
	check(t, err)
	defer func() { _ = c.Close() }()
	s.client.CloseIdleConnections()
	s.health() // Сервер принял следующее соединение, пока первое открыто.
	stop(syscall.SIGTERM)
}

func (s *installation) pages() {
	t := s.t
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
}

func (s *installation) invalidLink() url.Values {
	t := s.t
	form := controls(t, s.get("/").body, "/articles")
	form.Set("url", "")
	s.post("/articles", form, 422)
	return form
}

func (s *installation) addLinks(form url.Values) {
	t := s.t
	for _, link := range []string{original, "https://habr.com/en/companies/acme/articles/00042?ref=test#section"} {
		form.Set("url", link)
		redirect := s.post("/articles", form, 303)
		if got := redirect.header.Get("Location"); got != card {
			t.Fatalf("адрес карточки: %s вместо %s", got, card)
		}
	}
}

func (s *installation) readAndRebuild(raw []byte) (string, string) {
	t := s.t
	page := s.get(card)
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
	return oldBlock, oldSnapshot
}

func (s *installation) checkHistory(oldBlock, oldSnapshot string) {
	t := s.t
	contains(t, s.get(card).body, "Сохранена", "Из браузера", original)
	_, snapshot := s.search()
	if snapshot == oldSnapshot {
		t.Fatal("пересборка не сменила снимок")
	}
	contains(t, s.get(card+"/snapshots/"+oldSnapshot+"/read").body, phrase)
	s.request(oldBlock, 409, "", nil)
}

func (s *installation) exportArticle() {
	t := s.t
	articles := filepath.Join(s.cwd, "articles.txt")
	contains(t, s.cli(0, "export articles", "--output", articles), "articles=1")
	data, err := os.ReadFile(articles)
	check(t, err)
	if string(data) != original+"\n" {
		t.Fatal("ожидалась одна ссылка независимо от числа снимков")
	}
	s.cli(0, "verify")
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
			if key == "csrf" || key == "seq" || key == "snapshot_id" || (key == "mode" && value == "rebuild") {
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
	for key := range form {
		check(s.t, w.WriteField(key, form.Get(key)))
	}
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
