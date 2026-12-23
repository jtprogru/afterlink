package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type inboxPage struct {
	store.InboxPage
	Filter         store.InboxFilter
	Previous, Next string
}

func parseInbox(q url.Values) (store.InboxFilter, bool) {
	f := store.InboxFilter{Query: q.Get("q"), State: cmp.Or(q.Get("state"), "new"), Sort: cmp.Or(q.Get("sort"), "seen"), Page: 1}
	if !onlyFields(q, "q", "state", "sort", "page", "subscription_id") || len(f.Query) > 512 || !slices.Contains([]string{"new", "skipped", "saved", "all"}, f.State) || !slices.Contains([]string{"seen", "published", "source"}, f.Sort) {
		return f, false
	}
	if q.Has("page") {
		if !positiveID(q.Get("page")) {
			return f, false
		}
		f.Page, _ = strconv.Atoi(q.Get("page"))
	}
	if sub := q.Get("subscription_id"); sub != "" {
		if !positiveID(sub) {
			return f, false
		}
		f.SubscriptionID, _ = strconv.ParseInt(sub, 10, 64)
	}
	return f, true
}

func inboxURL(q url.Values, page int) string {
	q.Set("page", strconv.Itoa(page))
	return "/inbox?" + q.Encode()
}

func (s *Server) inbox(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter, ok := parseInbox(q)
	if !ok {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	rows, err := s.store.Inbox(r.Context(), filter)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if rows.Page != filter.Page {
		s.redirect(w, r, inboxURL(q, rows.Page), "")
		return
	}
	for i := range rows.Items {
		if _, err := httpclient.ValidateURL(rows.Items[i].URL); err != nil {
			rows.Items[i].URL = ""
			rows.Items[i].Supported = false
		}
	}
	page := inboxPage{InboxPage: rows, Filter: filter}
	if rows.Page > 1 {
		page.Previous = inboxURL(q, rows.Page-1)
	}
	if rows.More {
		page.Next = inboxURL(q, rows.Page+1)
	}
	s.render(w, r, 200, "inbox", "Найдено", page)
}

func (s *Server) inboxAction(w http.ResponseWriter, r *http.Request) {
	v := r.PostForm
	target := cmp.Or(back(r), "/inbox")
	u, err := url.Parse(target)
	if err != nil || u.Path != "/inbox" || !onlyFields(v, "csrf", "return", "decision") || !positiveID(r.PathValue("id")) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	if _, ok := parseInbox(u.Query()); !ok {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	action := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	if err := s.store.DecideDiscovery(r.Context(), id, v.Get("decision"), action, s.now().UnixMilli()); err != nil {
		s.fail(w, r, err)
		return
	}
	s.redirect(w, r, target, map[string]string{"save": "Ссылка в библиотеке.", "skip": "Ссылка пропущена.", "restore": "Ссылка возвращена в новые."}[action])
}
