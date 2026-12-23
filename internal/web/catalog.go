package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/catalog"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) catalogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.dashboard)
	mux.HandleFunc("GET /catalog", s.catalog)
	mux.HandleFunc("GET /collection", s.collection)
	mux.HandleFunc("POST /articles", s.addArticle)
}

func (s *Server) addArticle(w http.ResponseWriter, r *http.Request) {
	raw := r.PostForm.Get("url")
	addr, err := source.Resolve(raw)
	if err != nil || !onlyFields(r.PostForm, "url", "csrf") || r.URL.RawQuery != "" {
		s.renderDashboard(w, r, 422, raw)
		return
	}
	id, inserted, err := s.store.AddArticle(r.Context(), addr, s.now().UnixMilli())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	flash := ""
	if !inserted {
		flash = "Уже в библиотеке"
	}
	s.redirect(w, r, "/articles/"+string(id), flash)
}

type libraryHeader struct {
	Domains   []string
	Heartbeat *int64
	Online    bool
}

func newLibraryHeader(l store.Library, now time.Time) libraryHeader {
	h := libraryHeader{Domains: source.Domains()}
	if l.Heartbeat.Valid {
		h.Heartbeat = &l.Heartbeat.Int64
		h.Online = *h.Heartbeat > now.Add(-30*time.Second).UnixMilli()
	}
	return h
}

type dashboardData struct {
	libraryHeader
	Input         string
	Invalid       bool
	Counts        map[string]int
	Percent       int
	Groups        map[string][]catalog.Group
	Peak          map[string]int
	Recent, Older []*catalog.Article
	NextOld       source.ArticleID
	Suggestion    *catalog.Article
	CanChange     bool
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	if !validTarget(r.URL.RequestURI(), false) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	s.renderDashboard(w, r, 200, "")
}

func (s *Server) renderDashboard(w http.ResponseWriter, r *http.Request, status int, input string) {
	snapshot, err := s.store.Library(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	l := catalog.New(snapshot.Articles)
	q := r.URL.Query()
	now := s.now()
	old := l.Older(now, source.ArticleID(q.Get("older")))
	d := dashboardData{libraryHeader: newLibraryHeader(snapshot, now), Input: input, Invalid: status == 422,
		Counts: l.Counts, Groups: l.Groups, Peak: make(map[string]int), Recent: l.Articles[:min(3, len(l.Articles))], Older: old[:min(3, len(old))],
		Suggestion: l.Suggest(source.ArticleID(q.Get("suggestion")), source.ArticleID(q.Get("another"))), CanChange: len(l.Candidates) > 1}
	if len(old) > 3 {
		d.NextOld = old[3].ID
	}
	if total := l.Counts["total"]; total > 0 {
		d.Percent = (100*l.Counts["readable"] + total/2) / total
	}
	for key, limit := range map[string]int{"author": 5, "topic": 8, "label": 8} {
		d.Groups[key] = d.Groups[key][:min(limit, len(d.Groups[key]))]
	}
	for _, key := range []string{"topic", "year"} {
		for _, group := range d.Groups[key] {
			d.Peak[key] = max(d.Peak[key], group.Total)
		}
	}
	s.render(w, r, status, "dashboard", "Обзор библиотеки", d)
}

func (s *Server) collection(w http.ResponseWriter, r *http.Request) {
	c, err := catalog.ParseCollection(r.URL.Query())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	snapshot, err := s.store.Library(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items := c.Pick(catalog.New(snapshot.Articles).Candidates)
	// A theme change or a return from a card must replay this draw, not the original seed.
	if len(items) > 0 {
		ids := make([]string, len(items))
		for i, a := range items {
			ids[i] = string(a.ID)
		}
		r.URL.RawQuery = "collection=" + strings.Join(ids, ",")
	}
	s.render(w, r, 200, "collection", "Подборка", items)
}
