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
	Version, Problem, Previous, Next string
	Invalid, Partial, Missing        bool
}

func (s *Server) searchPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v := r.URL.Query()
	page := searchPage{Query: v, Version: search.MapVersion}
	var err error
	page.Results, err = s.reader.Find(ctx, v)
	if s.store != nil {
		subs, subErr := store.SearchSubscriptions(ctx, s.store.DB)
		if subErr != nil {
			s.fail(w, r, subErr)
			return
		}
		page.Subscriptions = subs
	}
	status := http.StatusOK
	o := observation(r)
	if errors.Is(err, search.ErrMissing) {
		o.Reason = "index_missing"
	}
	switch {
	case errors.Is(err, store.ErrInvalid):
		page.Invalid = true
		status = 422
	case isUI(r) && errors.Is(err, search.ErrMissing):
		page.Missing = true
	case isUI(r) && err != nil:
		uiError(w, 503, "search_unavailable", "Индекс недоступен. Повторите поиск позже.")
		return
	case err != nil && s.store == nil:
		page.Problem = "не удалось прочитать индекс"
		status = http.StatusServiceUnavailable
	case err != nil:
		page.Problem = err.Error()
		if !errors.Is(err, search.ErrMissing) {
			status = 503
		}
	default:
		page.Partial = page.Skipped || page.Unreadable+page.Extraction+page.Report.Changed > 0
		if page.Changed {
			o.Reason = "index_changed"
		} else if !page.Empty {
			o.Results = new(len(page.Hits))
			if page.Partial || page.Incomplete {
				o.Outcome = "partial"
			}
		}
		if isUI(r) {
			if page.Changed {
				page.Problem = "Индекс или условия поиска изменились."
				status = http.StatusConflict
			}
			break
		}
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
	e, err := s.reader.Fragment(r.Context(), id, int64(snapshot), int(number), q.Get("version"))
	switch {
	case err == nil:
		observation(r).SnapshotID = e.SnapshotID
		s.render(w, r, 200, "fragment", "Проверка фрагмента", e)
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, err)
	case errors.Is(err, search.ErrChanged):
		observation(r).Reason = "snapshot_changed"
		if isUI(r) {
			uiError(w, 409, "fragment_changed", search.ErrChanged.Error())
		} else {
			s.problem(w, r, 409, search.ErrChanged.Error())
		}
	case errors.Is(err, search.ErrFile):
		observation(r).Reason = "artifact_damaged"
		if isUI(r) {
			uiError(w, 409, "fragment_unverified", search.ErrFile.Error())
		} else {
			s.problem(w, r, 409, search.ErrFile.Error())
		}
	case s.store == nil || isUI(r):
		s.problem(w, r, 503, "Индекс недоступен.")
	default:
		s.problem(w, r, 503, "Индекс недоступен. Проверьте состояние командой afterlink search status.")
	}
}
