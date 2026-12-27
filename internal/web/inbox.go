package web

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type inboxReader interface {
	Inbox(context.Context, store.InboxFilter) (store.InboxPage, error)
}

type inboxFinding struct {
	store.Discovery
	Site, Hint string
}

type inboxPage struct {
	Items           []inboxFinding
	Subscriptions   []store.LibrarySubscription
	Page            int
	More, Reactions bool
	Filter          store.InboxFilter
	Previous, Next  string
}

func parseInbox(q url.Values) (store.InboxFilter, bool) {
	f := store.InboxFilter{Query: q.Get("q"), State: cmp.Or(q.Get("state"), "new"), Sort: cmp.Or(q.Get("sort"), "seen"), Reaction: q.Get("reaction"), Page: 1}
	if !onlyFields(q, "q", "state", "sort", "page", "subscription_id", "reaction") || len(f.Query) > 512 ||
		!slices.Contains([]string{"new", "skipped", "saved", "all"}, f.State) || !slices.Contains([]string{"seen", "published", "source"}, f.Sort) ||
		f.Reaction != "" && !store.ValidReaction(f.Reaction) {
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
	var size int
	if isUI(r) {
		if q.Has("size") {
			size, _ = strconv.Atoi(q.Get("size"))
			if size <= 0 {
				s.fail(w, r, store.ErrInvalid)
				return
			}
			q.Del("size")
		}
		if q.Has("subscriptions") && !positiveID(q.Get("subscriptions")) {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		// Справочник подписок листается независимо от размера страницы находок.
		r = r.Clone(r.Context())
		r.URL.RawQuery = q.Encode()
		q.Del("subscriptions")
	}
	filter, ok := parseInbox(q)
	filter.Size, filter.WithOrigins = size, isUI(r)
	if !ok || filter.PageSize() == 0 {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	rows, err := s.inboxReader.Inbox(r.Context(), filter)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows.Reactions = rows.Reactions && (s.readOnly() || s.reactions != nil)
	if filter.Reaction != "" && !rows.Reactions {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	if !isUI(r) && rows.Page != filter.Page {
		s.redirect(w, r, inboxURL(q, rows.Page), "")
		return
	}
	page := inboxPage{Filter: filter, Page: rows.Page, More: rows.More, Reactions: rows.Reactions,
		Subscriptions: rows.Subscriptions, Items: make([]inboxFinding, len(rows.Items))}
	for i, d := range rows.Items {
		item := &page.Items[i]
		item.Discovery = d
		if u, err := httpclient.ValidateURL(d.URL); err == nil {
			item.Site, item.URL = u.Host, u.String()
		} else {
			item.URL, item.Supported = "", false
		}
		switch {
		case item.Local:
			item.Hint = "Есть локальная копия."
		case item.ArticleID != "":
			item.Hint = "Локальной копии нет."
		case !item.Supported:
			item.Hint = "Эта ссылка не поддерживается."
		case !s.readOnly():
			item.Hint = articleSaveHint(s.processing != nil)
		}
	}
	if rows.Page > 1 {
		page.Previous = inboxURL(q, rows.Page-1)
	}
	if rows.More {
		page.Next = inboxURL(q, rows.Page+1)
	}
	observation(r).Results = new(len(page.Items))
	s.render(w, r, 200, "inbox", "Найдено", page)
}

func (s *Server) inboxAction(w http.ResponseWriter, r *http.Request) {
	v := r.PostForm
	target := cmp.Or(back(r), "/inbox")
	u, err := url.Parse(target)
	if err != nil || u.Path != "/inbox" || !positiveID(r.PathValue("id")) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	if filter, ok := parseInbox(u.Query()); !ok || filter.Reaction != "" && s.reactions == nil {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	action := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	var flash string
	if action == "reaction" {
		expected, reaction := v.Get("expected"), v.Get("reaction")
		if !onlyFields(v, "csrf", "return", "expected", "reaction") || !store.ValidReaction(expected) || !store.ValidReaction(reaction) {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		err = s.reactions.SetReaction(r.Context(), id, expected, reaction)
		flash = map[string]string{"like": "Отметка: Нравится.", "dislike": "Отметка: Не нравится.", "none": "Отметка снята."}[reaction]
	} else {
		if !onlyFields(v, "csrf", "return", "decision") {
			s.fail(w, r, store.ErrInvalid)
			return
		}
		err = s.intake.DecideDiscovery(r.Context(), id, v.Get("decision"), action, s.now().UnixMilli())
		flash = map[string]string{"save": "Ссылка в библиотеке.", "skip": "Ссылка пропущена.", "restore": "Ссылка возвращена в новые."}[action]
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	observation(r).Outcome = map[string]string{"save": "saved", "skip": "skipped", "restore": "restored", "reaction": "updated"}[action]
	s.redirect(w, r, target, flash)
}
