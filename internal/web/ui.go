package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/store"
)

const uiPrefix = "/api/ui/v1"

type uiKey struct{}
type uiBackKey struct{}

func isUI(r *http.Request) bool { return r.Context().Value(uiKey{}) != nil }

// Параметры страницы не должны менять расчёт, фильтры и подпись команды.
func uiExtract(r *http.Request, keys ...string) *http.Request {
	q := r.URL.Query()
	copied := r.Clone(context.WithValue(r.Context(), uiKey{}, q))
	values := copied.URL.Query()
	for _, key := range keys {
		values.Del(key)
	}
	copied.URL.RawQuery = values.Encode()
	return copied
}

func uiParam(r *http.Request, key string) string {
	if q, ok := r.Context().Value(uiKey{}).(url.Values); ok {
		return q.Get(key)
	}
	return r.URL.Query().Get(key)
}

type uiPage struct {
	Page, Size int
	HasNext    bool
	Total      *int
}

func uiBounds(r *http.Request, key string, total int) (int, int, uiPage, error) {
	p := uiPage{Page: 1, Size: 25, Total: &total}
	var err error
	if raw := uiParam(r, key); raw != "" {
		p.Page, err = strconv.Atoi(raw)
		if err != nil || p.Page < 1 {
			return 0, 0, p, store.ErrInvalid
		}
	}
	if raw := uiParam(r, "size"); raw != "" {
		p.Size, err = strconv.Atoi(raw)
		if err != nil || p.Size != 10 && p.Size != 25 && p.Size != 50 {
			return 0, 0, p, store.ErrInvalid
		}
	}
	p.Page = min(p.Page, 1+max(total-1, 0)/p.Size)
	start := (p.Page - 1) * p.Size
	end := min(start+p.Size, total)
	p.HasNext = end < total
	return start, end, p, nil
}

func uiID(n int64) string { return strconv.FormatInt(n, 10) }
func uiTime(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

type uiFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
	Action  string `json:"action,omitempty"`
}

func uiFailureFor(status int, code, message string) uiFailure {
	if code == "" {
		code = map[int]string{400: "bad_request", 403: "forbidden", 404: "not_found", 405: "method", 409: "conflict", 413: "too_large", 422: "invalid", 429: "rate_limit", 503: "unavailable"}[status]
		if code == "" {
			code = "internal"
		}
	}
	f := uiFailure{Code: code, Message: message}
	switch status {
	case 403:
		f.Action = "bootstrap"
	case 409, 503:
		f.Action = "refresh"
	}
	if strings.HasPrefix(code, "html_") {
		f.Field = "file"
	}
	return f
}

func uiError(w http.ResponseWriter, status int, code, message string) {
	uiWrite(w, nil, status, map[string]any{"error": uiFailureFor(status, code, message)})
}

func uiWrite(w http.ResponseWriter, r *http.Request, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		uiError(w, 500, "internal", "Не удалось подготовить ответ.")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if status == 200 && r != nil && (r.Method == "GET" || r.Method == "HEAD") {
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(body))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(304)
			return
		}
	}
	w.WriteHeader(status)
	if r == nil || r.Method != "HEAD" {
		_, _ = w.Write(body)
	}
}

func setSession(w http.ResponseWriter, sess session) {
	if sess.fresh {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: sess.id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	}
}

func (s *Server) uiRequest(w http.ResponseWriter, r *http.Request, query url.Values) bool {
	// Старые закладки на карточки и цитаты могут содержать адрес списка.
	if r.Method == "GET" && query.Has("return") && (strings.HasPrefix(r.URL.Path, "/articles/") || strings.HasPrefix(r.URL.Path, "/search/")) {
		if target := query.Get("return"); len(query["return"]) == 1 && validTarget(target, false) {
			*r = *r.WithContext(context.WithValue(r.Context(), uiBackKey{}, target))
		}
		query.Del("return")
		r.URL.RawQuery = query.Encode()
	}
	if query.Has("csrf") || query.Has("return") || r.Method == "POST" && r.URL.RawQuery != "" {
		s.fail(w, r, store.ErrInvalid)
		return false
	}
	for _, v := range query {
		if len(v) != 1 {
			s.fail(w, r, store.ErrInvalid)
			return false
		}
	}
	if r.URL.Path == "/bootstrap" && r.Method == "GET" && len(query) == 0 {
		o := observation(r)
		o.route, o.action = "GET /bootstrap", "ui.bootstrap"
		s.bootstrap(w, r)
		return false
	}
	if r.Method != "GET" && r.Method != "HEAD" && r.Method != "POST" {
		uiError(w, 405, "", "Метод не поддерживается.")
		return false
	}
	root, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch root {
	case "", "catalog", "collection", "articles", "search", "inbox", "sources", "feeds", "subscriptions", "processing":
		_, pattern := s.mux.Handler(r)
		if pattern != "" {
			if r.Method == "POST" && (len(r.Header.Values("X-CSRF-Token")) != 1 || !hmac.Equal([]byte(r.Header.Get("X-CSRF-Token")), []byte(s.sign(r, "")))) {
				observation(r).Reason = "csrf"
				uiError(w, 403, "", "Обновите сессию и повторите действие.")
				return false
			}
			return true
		}
	}
	uiError(w, 404, "", "Операция недоступна.")
	return false
}

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) {
	setSession(w, r.Context().Value(sessionKey{}).(session))
	theme := "auto"
	if c, err := r.Cookie("theme"); err == nil && (c.Value == "light" || c.Value == "dark") {
		theme = c.Value
	}
	uiWrite(w, nil, 200, map[string]any{"version": 1, "theme": theme, "csrf": s.sign(r, ""), "capabilities": map[string]bool{
		"add": s.intake != nil, "inbox": s.inboxReader != nil, "reactions": s.reactions != nil,
		"directFeeds": s.direct != nil, "sources": s.sections != nil, "processing": s.processing != nil,
		"deleteArticle": s.deleter != nil, "deleteFeed": s.canDeleteFeed(r.Context()), "readOnly": s.readOnly(), "simulated": s.simulated,
	}})
}

func (s *Server) uiRender(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	var view any
	var err error
	switch name {
	case "dashboard", "catalog", "collection":
		view, err = s.uiCatalog(r, name, data)
	case "article", "reader":
		view, err = s.uiArticle(r, name, data)
	case "search", "fragment":
		view, err = s.uiSearch(r, name, data)
	case "inbox", "sources", "direct_feeds", "feed_delete":
		view, err = s.uiFeeds(r, name, data)
	case "processing":
		view, err = s.uiProcessing(r, name, data)
	default:
		uiError(w, 404, "", "Страница не найдена.")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{"screen": name, "title": title, "data": view}
	if target, ok := r.Context().Value(uiBackKey{}).(string); ok {
		out["back"] = target
	}
	if status >= 400 {
		message := "Проверьте параметры запроса."
		switch v := data.(type) {
		case directFeedsPage:
			message = v.Problem
			if v.BlogProblem != "" {
				message = v.BlogProblem
			}
		case sourcesPage:
			message = v.Problem
		case processingView:
			if status == 409 {
				message = "Состав партии изменился. Повторите расчёт."
			}
		case searchPage:
			if v.Problem != "" {
				message = v.Problem
			}
		}
		out["error"] = uiFailureFor(status, "", message)
	}
	uiWrite(w, r, status, out)
}
