package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/store"
)

type DirectFeeds interface {
	feeds.FeedStore
	DiscoveryGate(host string) httpclient.Gate
	Feeds(context.Context) ([]store.DirectFeed, error)
	CreateFeed(ctx context.Context, name, raw string, interval int, enabledAt *int64) (id int64, inserted bool, err error)
	EditFeed(ctx context.Context, id, revision int64, name string, interval int) error
	ReplaceFeed(ctx context.Context, id, revision int64, raw string) (int64, error)
	RestoreFeed(ctx context.Context, id, revision int64, raw string) error
	ControlFeed(ctx context.Context, id, revision int64, action string, now int64) error
}

func (s *Server) directFeedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /sources/discover", s.discoverBlog)
	mux.HandleFunc("GET /feeds/{id}/delete", s.deleteFeed)
	mux.HandleFunc("POST /feeds/{id}/delete", s.deleteFeed)
	for _, action := range []string{"edit", "replace", "restore", "enable", "pause", "retire", "poll", "import", "unblock"} {
		mux.HandleFunc("POST /feeds/{id}/"+action, s.directFeedAction)
	}
}

type directFeedsPage struct {
	subscriptionList
	Problem, Action string
	CanDelete       bool
	Now             int64
	Form            store.DirectFeed
	Feeds           []store.DirectFeed
	Candidates      []string
	BlogProblem     string
}

func (s *Server) directFeeds(w http.ResponseWriter, r *http.Request) {
	if isUI(r) {
		r = uiExtract(r, "page", "size")
	}
	q := r.URL.Query()
	if !validSourcesQuery(q) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	rows, err := s.direct.Feeds(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page := directFeedsPage{subscriptionList: s.subscriptionList(q), Now: s.now().UnixMilli()}
	page.Form.IntervalMinutes = 30
	query := strings.ToLower(page.Query)
	for _, f := range rows {
		if f.State == "retired" {
			page.Archived++
			if page.State != "retired" {
				continue
			}
		}
		if page.State != "" && page.State != f.State || !strings.Contains(strings.ToLower(cmp.Or(f.Name, f.Host)), query) {
			continue
		}
		page.Feeds = append(page.Feeds, f)
	}
	title := "Подписки"
	if page.State == "retired" {
		title = "Архив подписок"
		page.CanDelete = !isUI(r) && s.canDeleteFeed(r.Context())
	}
	s.render(w, r, 200, "direct_feeds", title, page)
}

func (s *Server) discoverBlog(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.sourceTarget(r, "direct"); !ok || !onlyFields(r.PostForm, "csrf", "return", "blog_url") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	p := directFeedsPage{Action: "discover"}
	p.Form.IntervalMinutes = 30
	show := func(status int, problem string) {
		p.BlogProblem = problem
		s.render(w, r, status, "direct_feeds", "Подписки", p)
	}
	raw := strings.TrimSpace(r.PostForm.Get("blog_url"))
	u, err := httpclient.ValidateBlogURL(strings.TrimSuffix(raw, "/*"))
	if err != nil || len(raw) > 8192 {
		show(422, "Введите публичный HTTPS-адрес блога без параметров. Звёздочка допустима только в конце после косой черты.")
		return
	}
	res, err := s.client.Get(r.Context(), httpclient.Request{Kind: "blog", URL: u.String(), Attempt: 1, Groups: []string{feeds.Group(u.Host)}, Gate: s.direct.DiscoveryGate(u.Host)})
	switch {
	case err != nil && !res.Sent:
		s.fail(w, r, err)
	case res.Until > 0 || res.Status == http.StatusTooManyRequests:
		show(429, "Действует ограничение частоты запросов к сайту. Попробуйте позже.")
	case err != nil || res.Status != http.StatusOK:
		show(422, "Не удалось получить страницу блога. Укажите конечный адрес без перенаправлений или добавьте ленту напрямую.")
	default:
		p.Candidates = feeds.DiscoverLinks(u, res.Body)
		observation(r).Results = new(len(p.Candidates))
		if len(p.Candidates) == 0 {
			show(422, "На странице не найдена публичная ссылка на RSS или Atom этого сайта. Попробуйте другой раздел или укажите адрес ленты напрямую.")
			return
		}
		show(200, "")
	}
}

func (s *Server) pollNewDirectFeed(ctx context.Context, id int64) (string, error) {
	if s.sections == nil {
		return feeds.PollDirect(ctx, s.direct, s.client, id, 1)
	}
	// У новой подписки на уже подключённую ленту ревизия общей ленты не первая.
	rows, err := s.direct.Feeds(ctx)
	if err != nil {
		return "", err
	}
	for _, f := range rows {
		if f.ID == id && f.State == "priming" && f.Revision > 0 {
			return feeds.PollDirect(ctx, s.direct, s.client, id, f.Revision)
		}
	}
	return "", store.ErrConflict
}

func (s *Server) directFeedAction(w http.ResponseWriter, r *http.Request) {
	v := r.PostForm
	target, ok := s.sourceTarget(r, "direct")
	action := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	fields := []string{"csrf", "return"}
	if action == "sources" {
		fields = append(fields, "kind", "start")
		ok = ok && (!v.Has("start") || v.Get("start") == "1")
	} else {
		fields = append(fields, "revision")
		ok = ok && positiveID(r.PathValue("id")) && positiveID(v.Get("revision"))
	}
	if action == "sources" || action == "edit" {
		fields = append(fields, "name", "interval_minutes")
	}
	if action == "sources" || action == "restore" || action == "replace" {
		fields = append(fields, "feed_url")
	}
	if action == "poll" || action == "import" || action == "unblock" || action == "replace" {
		fields = append(fields, "confirm")
		ok = ok && v.Get("confirm") == "1"
	}
	if !ok || !onlyFields(v, fields...) {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	ctx := r.Context()
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	revision, _ := strconv.ParseInt(v.Get("revision"), 10, 64)
	var err error
	message := "Настройки обновлены."
	outcome := feedOutcomes[action]
	switch action {
	case "replace":
		raw := v.Get("feed_url")
		if raw == "" || feeds.IsBlogMask(raw) {
			s.problem(w, r, 422, "Введите прямой HTTPS-адрес RSS или Atom без маски. Для страницы блога используйте «Найти ленту».")
			return
		}
		var next int64
		next, err = s.direct.ReplaceFeed(ctx, id, revision, raw)
		if errors.Is(err, store.ErrConflict) {
			s.problem(w, r, 409, "Подписка изменилась или этот адрес уже используется. Обновите список подписок. Адрес не заменён.")
			return
		}
		if errors.Is(err, store.ErrInvalid) {
			s.problem(w, r, 422, "Проверьте HTTPS-адрес RSS или Atom и введите его заново.")
			return
		}
		target = "/sources"
		message = fmt.Sprintf("Подписка №%d перенесена в архив. Подписка №%d на паузе. Проверьте её настройки перед включением.", id, next)
		id = next
	case "sources", "edit", "restore":
		form := store.DirectFeed{ID: id, Revision: revision, Name: v.Get("name"), IntervalMinutes: 30}
		if action == "edit" || v.Has("interval_minutes") {
			form.IntervalMinutes, err = strconv.Atoi(v.Get("interval_minutes"))
		}
		raw := v.Get("feed_url")
		if action == "sources" && feeds.IsBlogMask(raw) {
			s.render(w, r, 422, "direct_feeds", "Подписки", directFeedsPage{Action: "discover", Form: form, BlogProblem: "Это адрес раздела, не ленты. Введите его в поле «Адрес блога» и нажмите «Найти ленту»."})
			return
		}
		switch {
		case err != nil || form.IntervalMinutes < 5 || form.IntervalMinutes > 1440 || action != "edit" && raw == "":
			err = store.ErrInvalid
		case action == "restore":
			err = s.direct.RestoreFeed(ctx, id, revision, raw)
			if errors.Is(err, store.ErrConflict) {
				s.problem(w, r, 409, "Адрес не совпадает или подписка изменилась. Обновите список подписок и введите прежний адрес ленты заново.")
				return
			}
			target = "/sources"
			message = fmt.Sprintf("Подписка №%d восстановлена и стоит на паузе.", id)
		case action == "edit":
			err = s.direct.EditFeed(ctx, id, revision, form.Name, form.IntervalMinutes)
		default:
			// Отбор может скрыть добавленную подписку или форму восстановления.
			target = "/sources"
			var enabledAt *int64
			if v.Has("start") {
				now := s.now().UnixMilli()
				enabledAt = &now
			}
			var inserted bool
			id, inserted, err = s.direct.CreateFeed(ctx, form.Name, strings.TrimSpace(raw), form.IntervalMinutes, enabledAt)
			switch {
			case err != nil:
				// Ошибки формы обрабатываются ниже.
			case !inserted:
				outcome = "existing"
				rows, e := s.direct.Feeds(ctx)
				if e != nil {
					s.fail(w, r, e)
					return
				}
				message = fmt.Sprintf("Подписка №%d уже есть. Настройки не изменены. Для включённой ленты выберите «Импортировать текущий выпуск».", id)
				if slices.ContainsFunc(rows, func(f store.DirectFeed) bool { return f.ID == id && f.State == "retired" }) {
					target = "/sources?state=retired"
					message = fmt.Sprintf("Подписка №%d уже есть в архиве. Чтобы вернуть её в текущие, нажмите «Восстановить» и введите прежний адрес.", id)
				}
			case enabledAt == nil:
				outcome = "created"
				message = fmt.Sprintf("Подписка №%d добавлена и стоит на паузе.", id)
			default:
				// Новая подписка уже сохранена. Ошибка GET не требует повторного добавления.
				outcome = "created"
				report, pollErr := s.pollNewDirectFeed(ctx, id)
				if errors.Is(pollErr, feeds.ErrPollFailed) {
					observation(r).Reason = "poll_failed"
				} else if pollErr != nil {
					observation(r).Reason = "poll_unconfirmed"
					report = "Результат проверки не подтверждён. Проверьте состояние подписки."
				}
				message = fmt.Sprintf("Подписка №%d добавлена. %s", id, report)
			}
		}
		if errors.Is(err, store.ErrInvalid) {
			page := directFeedsPage{Action: action, Form: form, Problem: "Проверьте название и интервал от 5 до 1440 минут."}
			switch action {
			case "restore":
				page.Problem = "Введите прежний HTTPS-адрес ленты заново."
			case "sources":
				page.Problem += " Введите прямой HTTPS-адрес ленты заново."
			}
			s.render(w, r, 422, "direct_feeds", "Подписки", page)
			return
		}
	case "poll", "import":
		poll := feeds.PollDirect
		if action == "import" {
			if isUI(r) {
				// В отличие от первой проверки, импорт допустим только после неё.
				rows, e := s.direct.Feeds(ctx)
				if e != nil {
					s.fail(w, r, e)
					return
				}
				if !slices.ContainsFunc(rows, func(f store.DirectFeed) bool {
					return f.ID == id && f.Revision == revision && f.State == "active" && !f.URLMask && f.BlockedReason == ""
				}) {
					s.fail(w, r, store.ErrConflict)
					return
				}
			}
			poll = feeds.ImportCurrent
		}
		message, err = poll(ctx, s.direct, s.client, id, revision)
		if errors.Is(err, feeds.ErrPollFailed) {
			outcome = "poll_failed"
			err = nil
		}
	default:
		err = s.direct.ControlFeed(ctx, id, revision, action, s.now().UnixMilli())
		if action == "retire" {
			message = "Подписка перенесена в архив. История находок сохранена."
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	o := observation(r)
	o.FeedID, o.Outcome = id, outcome
	s.redirect(w, r, target, message)
}
