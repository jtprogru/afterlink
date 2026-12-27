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
}

func articleSaveHint(canProcess bool) string {
	hint := "Сохранится ссылка. Получится ли извлечь текст, узнаем при обработке."
	if canProcess {
		hint += " При включённом расписании ссылку может подобрать следующая партия."
	}
	return hint
}

func (s *Server) addArticle(w http.ResponseWriter, r *http.Request) {
	raw := r.PostForm.Get("url")
	addr, err := source.Resolve(raw)
	if err != nil || !onlyFields(r.PostForm, "url", "csrf") || r.URL.RawQuery != "" {
		observation(r).articleCounts(0, 0, 1)
		if isUI(r) {
			uiError(w, 422, "invalid_article_url", "Укажите одну прямую HTTPS-ссылку на статью, а не на главную страницу или раздел.")
			return
		}
		s.renderDashboard(w, r, 422, raw)
		return
	}
	saved, err := s.intake.AddArticles(r.Context(), []source.Address{addr}, s.now().UnixMilli())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	flash := ""
	if saved[0].Inserted {
		observation(r).articleCounts(1, 0, 0)
	} else {
		observation(r).articleCounts(0, 1, 0)
		flash = "Уже в библиотеке"
	}
	s.redirect(w, r, "/articles/"+string(saved[0].ID), flash)
}

type libraryHeader struct {
	Heartbeat *int64
	Online    bool
}

func newLibraryHeader(l store.Library, now time.Time) libraryHeader {
	var h libraryHeader
	if l.Heartbeat.Valid {
		h.Heartbeat = &l.Heartbeat.Int64
		h.Online = *h.Heartbeat > now.Add(-30*time.Second).UnixMilli()
	}
	return h
}

type dashboardData struct {
	libraryHeader
	catalog.Library
	Input         string
	Invalid       bool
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
	snapshot, err := s.reader.Library(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	l := catalog.New(snapshot.Articles, catalog.Query{}, s.store == nil)
	q := r.URL.Query()
	now := s.now()
	old := l.Older(now, source.ArticleID(q.Get("older")))
	d := dashboardData{libraryHeader: newLibraryHeader(snapshot, now), Input: input, Invalid: status == 422,
		Library: l, Peak: make(map[string]int), Recent: l.Articles[:min(3, len(l.Articles))], Older: old[:min(3, len(old))],
		Suggestion: l.Suggest(source.ArticleID(q.Get("suggestion")), source.ArticleID(q.Get("another"))), CanChange: len(l.Candidates) > 1}
	if len(old) > 3 {
		d.NextOld = old[3].ID
	}
	if total := l.Counts["total"]; total > 0 {
		d.Percent = (100*l.Counts["readable"] + total/2) / total
	}
	topics := l.GroupBy("topic")
	d.Groups = map[string][]catalog.Group{"topic": topics[:min(8, len(topics))], "year": l.GroupBy("year")}
	for key, groups := range d.Groups {
		for _, group := range groups {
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
	snapshot, err := s.reader.Library(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items := c.Pick(catalog.New(snapshot.Articles, catalog.Query{}, s.store == nil).Candidates)
	// A theme change or a return from a card must replay this draw, not the original seed.
	if len(items) > 0 {
		ids := make([]string, len(items))
		for i, a := range items {
			ids[i] = string(a.ID)
		}
		r.URL.RawQuery = "collection=" + strings.Join(ids, ",")
	}
	s.render(w, r, 200, "collection", "Подборка", catalogPage{Result: catalog.Result{Items: items}, States: catalogStates})
}
