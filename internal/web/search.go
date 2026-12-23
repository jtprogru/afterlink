package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) searchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /search", s.searchPage)
	mux.HandleFunc("GET /search/{article}/{snapshot}/blocks/{number}", s.searchFragment)
}

type searchPage struct {
	search.Results
	Query                            url.Values
	Sites                            []string
	Subscriptions                    []store.LibrarySubscription
	Version, Problem, Previous, Next string
	Invalid, Partial                 bool
}

func (s *Server) searchPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v := r.URL.Query()
	subs, err := store.SearchSubscriptions(ctx, s.store.DB)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page := searchPage{Query: v, Sites: source.Domains(), Subscriptions: subs, Version: search.MapVersion}
	page.Results, err = search.Find(ctx, s.store, v)
	status := http.StatusOK
	switch {
	case errors.Is(err, store.ErrInvalid):
		page.Invalid = true
		status = 422
	case err != nil:
		page.Problem = err.Error()
		if !errors.Is(err, search.ErrMissing) {
			status = 503
		}
	default:
		page.Partial = page.Skipped || page.Unreadable+page.Extraction+page.Report.Changed > 0
		link := func(number int) string {
			q := r.URL.Query()
			q.Set("page", strconv.Itoa(number))
			q.Set("generation", page.Generation)
			return "/search?" + q.Encode()
		}
		if !page.Empty && !page.Changed && page.Page > 1 {
			page.Previous = link(page.Page - 1)
		}
		if page.More {
			page.Next = link(page.Page + 1)
		}
	}
	s.render(w, r, status, "search", "По тексту", page)
}

func (s *Server) searchFragment(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if !onlyFields(q, "version", "return") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, err := source.ParseArticleID(r.PathValue("article"))
	snapshot, e1 := strconv.ParseUint(r.PathValue("snapshot"), 10, 63)
	number, e2 := strconv.ParseUint(r.PathValue("number"), 10, 31)
	if err != nil || e1 != nil || e2 != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	e, err := search.Fragment(r.Context(), s.store, id, int64(snapshot), int(number), q.Get("version"))
	switch {
	case err == nil:
		s.render(w, r, 200, "fragment", "Проверка фрагмента", e)
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, err)
	case errors.Is(err, search.ErrChanged), errors.Is(err, search.ErrFile):
		s.problem(w, r, 409, err.Error())
	default:
		s.problem(w, r, 503, "Индекс недоступен. Проверьте состояние командой afterlink search status.")
	}
}
