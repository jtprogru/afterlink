package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/article"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type page struct {
	CanProcess, WorkerEnabled, Installed                   bool
	Title, CSRF, Theme, Path, Return, Back, Flash, Section string
	Live, ReadOnly, HasInbox, Direct, Simulated            bool
	Name                                                   string
	Data                                                   any
}

func (p page) Postgres() bool { return p.ReadOnly || p.Direct }

func withReturn(target, back string) string {
	if back == "" {
		return target
	}
	base, frag, hasFragment := strings.Cut(target, "#")
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	base += sep + "return=" + url.QueryEscape(back)
	if hasFragment {
		base += "#" + frag
	}
	return base
}

func parsePages() (map[string]*template.Template, error) {
	funcs := template.FuncMap{
		"articleSaveHint": articleSaveHint,
		"complexity":      article.ComplexityLabel,
		"join":            strings.Join,
		"date":            func(ms int64) string { return time.UnixMilli(ms).UTC().Format("02.01.2006 15:04:05 UTC") },
		"articleURL":      func(id source.ArticleID) string { return "/articles/" + string(id) },
		"withReturn":      withReturn,
	}
	base, err := template.New("base.html").Funcs(funcs).ParseFS(resources, "templates/base.html", "templates/parts/*.html")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{"base": base}
	files, err := resources.ReadDir("templates")
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.IsDir() || file.Name() == "base.html" {
			continue
		}
		t, err := base.Clone()
		if err != nil {
			return nil, err
		}
		if _, err = t.ParseFS(resources, "templates/"+file.Name()); err != nil {
			return nil, err
		}
		pages[strings.TrimSuffix(file.Name(), ".html")] = t
	}
	return pages, nil
}

func section(path string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch name {
	case "articles", "catalog":
		return "/catalog"
	case "sources", "feeds", "subscriptions":
		return "/sources"
	case "search", "collection", "inbox", "processing":
		return "/" + name
	default:
		return "/"
	}
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	if isUI(r) {
		s.uiRender(w, r, status, name, title, data)
		return
	}
	sess := r.Context().Value(sessionKey{}).(session)
	p := page{
		CanProcess: s.processing != nil, WorkerEnabled: s.workerEnabled, Installed: s.installed,
		ReadOnly: s.readOnly(), Direct: s.direct != nil, Simulated: s.simulated,
		Name: name, HasInbox: s.inboxReader != nil,
		Title: title, Theme: "auto", CSRF: s.sign(r, ""), Path: r.URL.Path, Section: section(r.URL.Path), Data: data,
	}
	if c, err := r.Cookie("theme"); err == nil && (c.Value == "dark" || c.Value == "light") {
		p.Theme = c.Value
	}
	if name != "base" {
		p.Back = back(r)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if target := r.URL.RequestURI(); validTarget(target, true) {
				p.Return = target
			}
			p.Live = p.CanProcess && status == 200 && name != "reader" && (p.Path == "/processing" || !p.Direct && (p.Path == "/" || p.Path == "/catalog" || strings.HasPrefix(p.Path, "/articles/")))
			p.Flash = s.flash(w, r)
		}
	}
	var body bytes.Buffer
	if t := s.pages[name]; t == nil || t.Execute(&body, p) != nil {
		http.Error(w, "Не удалось отобразить страницу.", 500)
		return
	}
	setSession(w, sess)
	if status == 200 && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(body.Bytes()))
		w.Header().Set("ETag", tag)
		if !sess.fresh && r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(304)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body.Bytes())
	}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrInvalid):
		s.problem(w, r, 422, "Проверьте параметры запроса.")
	case errors.Is(err, store.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		s.problem(w, r, 404, "Страница не найдена.")
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrLease):
		s.problem(w, r, 409, "Состояние изменилось. Обновите страницу.")
	case store.IsBusy(err):
		observation(r).Reason = "busy"
		s.problem(w, r, 503, "Библиотека занята. Повторите попытку позже.")
	case errors.Is(err, store.ErrBinding):
		observation(r).Reason = "binding"
		s.problem(w, r, 503, "Не совпадает идентификатор или версия библиотеки.")
	case errors.Is(err, store.ErrDatabase):
		observation(r).Reason = "database"
		s.problem(w, r, 503, "База данных недоступна.")
	case errors.Is(err, store.ErrBucket):
		observation(r).Reason = "bucket"
		s.problem(w, r, 503, "Хранилище файлов недоступно.")
	case s.installed:
		s.problem(w, r, 503, "Не удалось выполнить запрос к библиотеке.")
	case s.store == nil:
		s.problem(w, r, 503, "Не удалось прочитать тестовую библиотеку.")
	default:
		s.problem(w, r, 500, "Не удалось выполнить запрос.")
	}
}

func (s *Server) problem(w http.ResponseWriter, r *http.Request, status int, message string) {
	if isUI(r) || apiOnly {
		uiError(w, status, "", message)
		return
	}
	s.render(w, r, status, "base", fmt.Sprintf("Ошибка %d", status), message)
}

func flashCookie(value string, age int) *http.Cookie {
	return &http.Cookie{Name: "afterlink_flash", Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: age}
}

func (s *Server) flash(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie("afterlink_flash")
	if err != nil {
		return ""
	}
	http.SetCookie(w, flashCookie("", -1))
	value, sig, _ := strings.Cut(cookie.Value, ".")
	if !hmac.Equal([]byte(sig), []byte(s.sign(r, "flash:"+value))) {
		return ""
	}
	text, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return ""
	}
	return string(text)
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, target, flash string) {
	if !validTarget(target, true) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	if isUI(r) {
		uiWrite(w, r, 200, map[string]string{"target": target, "message": flash})
		return
	}
	if flash != "" {
		value := base64.RawURLEncoding.EncodeToString([]byte(flash))
		http.SetCookie(w, flashCookie(value+"."+s.sign(r, "flash:"+value), 60))
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
