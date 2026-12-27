package web

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

func (s *Server) sourcesRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /sources", s.sources)
	mux.HandleFunc("POST /sources", s.saveSource)
	mux.HandleFunc("POST /sources/{id}/edit", s.saveSource)
	mux.HandleFunc("POST /sources/{id}/subscriptions", s.saveSource)
	for _, action := range []string{"enable", "pause", "retire"} {
		mux.HandleFunc("POST /subscriptions/{id}/"+action, s.sourceAction)
	}
	for _, action := range []string{"poll", "unblock", "interval"} {
		mux.HandleFunc("POST /feeds/{id}/"+action, s.sourceAction)
	}
}

type sourcesPage struct {
	Query, State, Problem, Action string
	Archived                      int
	Rules                         []store.SourceRule
	Form                          store.SourceRule
}

func validSourcesQuery(q url.Values) bool {
	return onlyFields(q, "q", "state") && len(q.Get("q")) <= 512 && slices.Contains([]string{"", "paused", "priming", "active", "retired"}, q.Get("state"))
}

func (s *Server) sources(w http.ResponseWriter, r *http.Request) {
	if isUI(r) {
		keys := []string{"page", "size"}
		for key, values := range r.URL.Query() {
			if id, ok := strings.CutPrefix(key, "bindings_"); ok && positiveID(id) && len(values) == 1 && positiveID(values[0]) {
				keys = append(keys, key)
			}
		}
		r = uiExtract(r, keys...)
	}
	q := r.URL.Query()
	if !validSourcesQuery(q) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	page := sourcesPage{Query: q.Get("q"), State: q.Get("state")}
	page.Form.IntervalMinutes = 30
	rules, err := feeds.SourceRules(r.Context(), s.store, s.now().UnixMilli())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	archive := page.State == "retired"
	for _, rule := range rules {
		// Источник остаётся доступен и без подключённых лент.
		rule.Subscriptions = slices.DeleteFunc(rule.Subscriptions, func(sub store.Subscription) bool {
			retired := sub.State == "retired"
			if retired {
				page.Archived++
			}
			return retired != archive
		})
		if !strings.Contains(strings.ToLower(rule.Question), strings.ToLower(page.Query)) {
			continue
		}
		if page.State != "" && !slices.ContainsFunc(rule.Subscriptions, func(sub store.Subscription) bool { return sub.State == page.State }) {
			continue
		}
		page.Rules = append(page.Rules, rule)
	}
	title := "Источники"
	if archive {
		title = "Архив подписок"
	}
	s.render(w, r, 200, "sources", title, page)
}

func sourceTarget(r *http.Request) (string, bool) {
	path := cmp.Or(back(r), "/sources")
	u, err := url.Parse(path)
	return path, err == nil && u.Path == "/sources" && validSourcesQuery(u.Query())
}

func (s *Server) saveSource(w http.ResponseWriter, r *http.Request) {
	target, ok := sourceTarget(r)
	v := r.PostForm
	ctx := r.Context()
	create := r.URL.Path == "/sources"
	attach := strings.HasSuffix(r.URL.Path, "/subscriptions")
	fields := []string{"csrf", "return"}
	if !create {
		fields = append(fields, "revision")
	}
	if !attach {
		fields = append(fields, "name", "home_url", "host", "path_prefix", "question")
	}
	if create || attach {
		fields = append(fields, "feed_url", "interval_minutes")
	}
	if !ok || !onlyFields(v, fields...) || !create && (!positiveID(r.PathValue("id")) || !positiveID(v.Get("revision"))) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	revision, _ := strconv.ParseInt(v.Get("revision"), 10, 64)
	minutes, err := strconv.Atoi(cmp.Or(v.Get("interval_minutes"), "30"))
	in := store.SourceInput{Name: v.Get("name"), HomeURL: v.Get("home_url"), Host: v.Get("host"), PathPrefix: v.Get("path_prefix"), Question: v.Get("question"), FeedURL: v.Get("feed_url"), IntervalMinutes: minutes}
	now := s.now().UnixMilli()
	switch {
	case err != nil || minutes < 5 || minutes > 1440:
		err = store.ErrInvalid
	case create:
		_, err = feeds.CreateSource(ctx, s.store, in, now)
	case attach:
		err = feeds.AttachFeed(ctx, s.store, id, revision, in.FeedURL, minutes)
	default:
		err = feeds.EditSource(ctx, s.store, id, revision, in, now)
	}
	if errors.Is(err, store.ErrInvalid) {
		problem := "Проверьте название, открытые HTTPS-адреса, точный хост, путь от / и интервал от 5 до 1440 минут."
		if in.FeedURL != "" {
			in.FeedURL = ""
			problem += " Введите адрес ленты заново."
		}
		if _, e := httpclient.ValidateURL(in.HomeURL); e != nil {
			in.HomeURL = ""
		}
		page := sourcesPage{Problem: problem, Action: r.URL.Path, Form: store.SourceRule{ID: id, Revision: revision, SourceInput: in}}
		if attach {
			page.Action = "attach"
		}
		s.render(w, r, 422, "sources", "Источники", page)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	o := observation(r)
	switch {
	case create:
		o.Outcome = "created"
	case attach:
		o.Outcome = "attached"
		target = "/sources"
	default:
		o.Outcome = "updated"
	}
	s.redirect(w, r, target, "Источник сохранён. Новые подписки на паузе.")
}

// Успешный возврат poll и import может означать отсрочку, а не приём выпуска.
var feedOutcomes = map[string]string{
	"enable": "enabled", "pause": "paused", "retire": "retired", "unblock": "unblocked",
	"interval": "updated", "edit": "updated", "replace": "replaced", "restore": "restored",
}

func (s *Server) sourceAction(w http.ResponseWriter, r *http.Request) {
	v := r.PostForm
	target, ok := sourceTarget(r)
	ctx := r.Context()
	action := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	fields := []string{"csrf", "return", "revision"}
	if action == "poll" || action == "unblock" {
		fields = append(fields, "confirm")
		ok = ok && v.Get("confirm") == "1"
	}
	if action == "interval" {
		fields = append(fields, "interval_minutes")
	}
	if !ok || !onlyFields(v, fields...) || !positiveID(r.PathValue("id")) || !positiveID(v.Get("revision")) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	revision, _ := strconv.ParseInt(v.Get("revision"), 10, 64)
	var err error
	message := "Настройки обновлены."
	outcome := feedOutcomes[action]
	switch action {
	case "poll":
		message, err = feeds.PollOne(ctx, s.store, s.client, id, revision)
		if errors.Is(err, feeds.ErrPollFailed) {
			outcome = "poll_failed"
			err = nil
		}
	case "unblock":
		err = s.store.UnblockFeed(ctx, id, revision)
	case "interval":
		minutes, _ := strconv.Atoi(v.Get("interval_minutes"))
		err = s.store.SetFeedInterval(ctx, id, revision, minutes)
	default:
		err = s.store.ChangeSubscription(ctx, id, revision, action, s.now().UnixMilli())
		if action == "retire" {
			message = "Подписка перенесена в архив. История находок сохранена."
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	o := observation(r)
	o.Outcome = outcome
	if action == "poll" || action == "unblock" || action == "interval" {
		o.FeedID = id
	}
	s.redirect(w, r, target, message)
}
