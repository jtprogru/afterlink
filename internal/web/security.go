package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/jtprogru/afterlink/internal/logging"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const sessionCookie = "afterlink_session"

type sessionKey struct{}
type session struct {
	id    string
	fresh bool
}

func (s *Server) sign(r *http.Request, payload string) string {
	mac := hmac.New(sha256.New, s.secret[:])
	mac.Write([]byte(r.Context().Value(sessionKey{}).(session).id))
	if payload != "" {
		mac.Write([]byte("\x00" + payload))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	script := "'self'"
	if strings.HasPrefix(r.URL.Path, "/articles/") && strings.HasSuffix(r.URL.Path, "/read") {
		script = "'none'"
		w.Header().Set("X-DNS-Prefetch-Control", "off")
	}
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self'; script-src "+script+"; connect-src "+script+"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	api := r.URL.Path == articlesAPIPath
	ui := strings.HasPrefix(r.URL.Path, uiPrefix+"/")
	reject := func(message string, status int) {
		if ui || apiOnly && !api {
			uiError(w, status, "", message)
			return
		}
		if api {
			apiError(w, status, message)
			return
		}
		http.Error(w, message, status)
	}
	// net/http otherwise logs panic values and a stack trace.
	defer func() {
		if recover() != nil {
			observation(r).Outcome = "panic"
			reject("Внутренняя ошибка", 500)
		}
	}()
	host := s.host
	if s.publicHost != "" && (r.URL.Path != "/healthz" || r.Host != s.host) {
		host = s.publicHost
	}
	if r.Host != host || r.URL.Host != "" && r.URL.Host != host {
		observation(r).Reason = "host"
		reject("Неверный адрес сервера", 400)
		return
	}
	if remote, err := netip.ParseAddrPort(r.RemoteAddr); err != nil || !remote.Addr().IsLoopback() {
		observation(r).Reason = "remote"
		reject("Только локальные подключения", http.StatusForbidden)
		return
	}
	origin, site := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	// Chromium sends Origin: null on native POSTs under Referrer-Policy: no-referrer.
	nativeForm := r.Method == http.MethodPost && len(site) == 1 && site[0] == "same-origin" && len(origin) == 1 && origin[0] == "null"
	if s.protection.Check(r) != nil || len(site) > 1 || len(origin) > 1 || len(origin) == 1 && origin[0] != "http://"+r.Host && !nativeForm {
		observation(r).Reason = "origin"
		reject("Недопустимый источник запроса", http.StatusForbidden)
		return
	}
	if r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path || strings.ContainsRune(r.URL.Path, '\\') {
		reject("Страница не найдена.", 404)
		return
	}
	if ui {
		if len(site) == 1 && site[0] != "same-origin" && site[0] != "none" || r.Method == "POST" && (len(site) != 1 || site[0] != "same-origin" || len(origin) != 1 || origin[0] != "http://"+r.Host) {
			observation(r).Reason = "origin"
			reject("Недопустимый источник запроса", 403)
			return
		}
		r = r.Clone(context.WithValue(r.Context(), uiKey{}, true))
		r.URL.Path = strings.TrimPrefix(r.URL.Path, uiPrefix)
		if r.URL.Path == "/dashboard" {
			r.URL.Path = "/"
		}
	} else if apiOnly && !api && r.URL.Path != "/healthz" {
		_, pattern := s.mux.Handler(r)
		if !strings.HasSuffix(pattern, "/files/{fmt}") && !strings.HasSuffix(pattern, "/assets/{name}") {
			reject("Страница не найдена.", 404)
			return
		}
	}
	themeChange := !ui && r.Method == http.MethodPost && r.URL.Path == "/theme"
	if s.readOnly() && r.Method != http.MethodGet && r.Method != http.MethodHead && !themeChange {
		reject("Библиотека доступна только для чтения", http.StatusForbidden)
		return
	}
	// Only the local, non-browser API uses a body other than a CSRF-protected form.
	if api {
		if len(origin) != 0 || len(site) != 0 {
			observation(r).Reason = "origin"
			reject("API не принимает запросы из браузера", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			reject("Используйте POST", http.StatusMethodNotAllowed)
			return
		}
		s.dispatch(w, r)
		return
	}
	var sess session
	if cookies := r.CookiesNamed(sessionCookie); len(cookies) == 1 && len(cookies[0].Value) == 64 {
		if _, err := hex.DecodeString(cookies[0].Value); err == nil && strings.ToLower(cookies[0].Value) == cookies[0].Value {
			sess.id = cookies[0].Value
		}
	}
	if sess.id == "" {
		if r.Method == http.MethodPost {
			observation(r).Reason = "csrf"
			reject("Обновите страницу и повторите отправку формы.", http.StatusForbidden)
			return
		}
		var id [32]byte
		rand.Read(id[:])
		sess = session{hex.EncodeToString(id[:]), true}
	}
	r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess))
	if len(r.URL.RawQuery) > 64<<10 {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !validFields(query) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	if ui && !s.uiRequest(w, r, query) {
		return
	}
	if r.Method == http.MethodPost {
		defer func() {
			if r.MultipartForm != nil && r.MultipartForm.RemoveAll() != nil {
				logging.From(r.Context()).Warn("Не удалось удалить временные файлы загрузки", "component", "web", "event", "upload.cleanup_failed", "reason", "cleanup")
			}
		}()
		if !s.parsePost(w, r) {
			return
		}
	}
	if ui && (r.PostForm.Has("csrf") || r.PostForm.Has("return")) || !ui && !validContext(r, query) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	s.dispatch(w, r)
}

func validFields(values url.Values) bool {
	for key, fields := range values {
		if key == "" || len(key) > 64 || strings.ContainsAny(key, "\x00\r\n") || !utf8.ValidString(key) {
			return false
		}
		for _, v := range fields {
			if len(v) > 64<<10 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
				return false
			}
		}
	}
	return true
}

func (s *Server) parsePost(w http.ResponseWriter, r *http.Request) bool {
	upload := strings.HasPrefix(r.URL.Path, "/articles/") && strings.HasSuffix(r.URL.Path, "/html")
	var limit int64 = 1 << 20
	if upload {
		limit = 21 << 20
	}
	r.Body = http.MaxBytesReader(bodyWriter(w), r.Body, limit)
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case r.ContentLength > limit:
		err = &http.MaxBytesError{Limit: limit}
	case r.Header.Get("Content-Type") == "" && !isUI(r):
		err = nil // No form, hence no CSRF token.
	case err != nil || len(r.Header.Values("Content-Type")) != 1:
		err = store.ErrInvalid
	case upload && kind == "multipart/form-data":
		// The whole stream fits the memory budget. Include bytes after the final boundary.
		err = r.ParseMultipartForm(limit)
		if err == nil {
			_, err = io.Copy(io.Discard, r.Body)
		}
	case !upload && kind == "application/x-www-form-urlencoded":
		err = r.ParseForm()
	default:
		err = store.ErrInvalid
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, multipart.ErrMessageTooLarge) {
		s.problem(w, r, 413, "Слишком большая форма или файл. Уменьшите объём и повторите отправку.")
		return false
	}
	if err != nil {
		s.fail(w, r, store.ErrInvalid)
		return false
	}
	if !isUI(r) && (len(r.PostForm["csrf"]) != 1 || !hmac.Equal([]byte(r.PostForm.Get("csrf")), []byte(s.sign(r, "")))) {
		observation(r).Reason = "csrf"
		s.problem(w, r, 403, "Обновите страницу и повторите отправку формы.")
		return false
	}
	if !validFields(r.PostForm) {
		s.fail(w, r, store.ErrInvalid)
		return false
	}
	if upload {
		files := r.MultipartForm.File
		if len(files) != 1 || len(files["file"]) != 1 || !onlyFields(r.PostForm, "csrf", "return", "snapshot_id", "seq") {
			s.fail(w, r, store.ErrInvalid)
			return false
		}
		if files["file"][0].Size > 20<<20 {
			s.problem(w, r, 413, "Размер HTML не должен превышать 20 МиБ.")
			return false
		}
	}
	return true
}

func back(r *http.Request) string {
	if r.PostForm.Has("return") {
		return r.PostForm.Get("return")
	}
	return r.URL.Query().Get("return")
}

func validContext(r *http.Request, q url.Values) bool {
	if q.Has("back") || q.Has("csrf") || r.PostForm.Has("back") || r.PostForm.Has("collection") || r.PostForm.Has("first") {
		return false
	}
	if r.Method == http.MethodPost && !onlyFields(q, "return") {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/articles/") && !onlyFields(q, "snapshot_id", "return") {
		return false
	}
	count := len(q["return"]) + len(r.PostForm["return"])
	return count == 0 || count == 1 && validTarget(back(r), r.URL.Path == "/theme")
}

func validArticleID(id string) bool { _, err := source.ParseArticleID(id); return err == nil }
