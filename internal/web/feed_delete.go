package web

import (
	"cmp"
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

type feedDeleter interface {
	FeedDeletionEnabled(context.Context) bool
	PreviewFeedDeletion(ctx context.Context, id int64) (store.FeedDeletion, error)
	DeleteFeed(ctx context.Context, id int64, fingerprint string) (store.FeedDeletion, error)
}

func (s *Server) canDeleteFeed(ctx context.Context) bool {
	d, ok := s.direct.(feedDeleter)
	return ok && !s.readOnly() && d.FeedDeletionEnabled(ctx)
}

type feedDeletePage struct {
	store.FeedDeletion
	Archive, Token, Problem string
	Retry                   bool
}

func (p feedDeletePage) WithoutFeeds() int64 { return p.KeptArticle + p.KeptSkipped + p.KeptReaction }

func (p feedDeletePage) RemovedLabel() string {
	n := p.Removed
	switch {
	case n%10 == 1 && n%100 != 11:
		return "находка"
	case n%10 >= 2 && n%10 <= 4 && (n%100 < 12 || n%100 > 14):
		return "находки"
	default:
		return "находок"
	}
}

func (s *Server) feedDeleteToken(r *http.Request, p store.FeedDeletion, expires int64) string {
	return strconv.FormatInt(expires, 10) + "." + s.sign(r, fmt.Sprintf("delete-feed:%d:%d:%s", p.ID, expires, p.Fingerprint))
}

func (s *Server) confirmedFeedDeletion(r *http.Request, p store.FeedDeletion) bool {
	token := r.PostForm.Get("token")
	raw, _, _ := strings.Cut(token, ".")
	expires, err := strconv.ParseInt(raw, 10, 64)
	return err == nil && expires > s.now().Unix() && hmac.Equal([]byte(token), []byte(s.feedDeleteToken(r, p, expires)))
}

func previewFeedDeletion(ctx context.Context, d feedDeleter, id int64) (store.FeedDeletion, error) {
	if !d.FeedDeletionEnabled(ctx) {
		return store.FeedDeletion{}, store.ErrDatabase
	}
	p, err := d.PreviewFeedDeletion(ctx, id)
	if err == nil && (p.ID != id || p.Fingerprint == "" || strings.ContainsAny(p.Host, `/\:?@#`)) {
		return store.FeedDeletion{}, store.ErrDatabase
	}
	return p, err
}

func (s *Server) deleteFeed(w http.ResponseWriter, r *http.Request) {
	d, ok := s.direct.(feedDeleter)
	if !ok || s.readOnly() {
		s.problem(w, r, 403, "Удаление подписок недоступно.")
		return
	}
	id, ok := articleNumber(r.PathValue("id"))
	archive := cmp.Or(back(r), "/sources?state=retired")
	u, err := url.Parse(archive)
	v := r.PostForm
	if !ok || err != nil || u.Path != "/sources" || s.sourceKind(u.Query()) != "direct" || u.Query().Get("state") != "retired" || !onlyFields(r.URL.Query(), "return") ||
		r.Method == "POST" && (!onlyFields(v, "csrf", "return", "confirm", "token") || v.Get("confirm") != "1" || v.Get("token") == "") {
		s.fail(w, r, store.ErrInvalid)
		return
	}
	// Отпечаток не передаём клиенту. После проверки подписи DeleteFeed сверит его ещё раз под блокировкой.
	ctx := r.Context()
	p, err := previewFeedDeletion(ctx, d, id)
	if err == nil && r.Method == "POST" && s.confirmedFeedDeletion(r, p) {
		var result store.FeedDeletion
		result, err = d.DeleteFeed(ctx, id, p.Fingerprint)
		if err == nil {
			o := observation(r)
			o.FeedID, o.Outcome = id, "deleted"
			s.redirect(w, r, archive, fmt.Sprintf("Подписка №%d удалена. Удалено находок: %d.", id, result.Removed))
			return
		}
		if errors.Is(err, store.ErrConflict) {
			if isUI(r) {
				s.problem(w, r, 409, "Состав изменился. Запросите новый расчёт.")
				return
			}
			p, err = previewFeedDeletion(ctx, d, id)
		}
	}
	page := feedDeletePage{Archive: archive}
	status := 200
	switch {
	case errors.Is(err, store.ErrCommitUnknown):
		observation(r).Reason = "commit_unknown"
		status, page.Retry = 500, true
		page.Problem = "Результат удаления неизвестен. Проверьте состояние подписки, не повторяйте отправку формы."
		if isUI(r) {
			uiError(w, status, "unknown", page.Problem)
			return
		}
		_, checkErr := previewFeedDeletion(ctx, d, id)
		switch {
		case checkErr == nil:
			page.Problem = "После проверки подписка по-прежнему в архиве."
		case errors.Is(checkErr, store.ErrConflict):
			page.Problem = "После проверки подписка уже не в архиве."
		case errors.Is(checkErr, store.ErrNotFound):
			page.Problem = "При проверке подписка с этим номером не найдена."
		}
	case errors.Is(err, store.ErrNotFound):
		status, page.Problem = 404, "Подписка с этим номером не найдена. Обновите архив."
	case errors.Is(err, store.ErrConflict):
		status, page.Problem = 409, "Подписка уже не в архиве. Удаление недоступно."
	case err != nil:
		status, page.Retry = 503, true
		page.Problem = "Удаление временно недоступно. Проверьте состояние подписки позже."
	default:
		if r.Method == "POST" {
			status, page.Problem = 409, "Подтверждение устарело или состав изменился. Проверьте расчёт и подтвердите удаление заново."
		} else {
			observation(r).FeedID = p.ID
		}
		page.FeedDeletion = p
		page.Token = s.feedDeleteToken(r, p, s.now().Add(10*time.Minute).Unix())
	}
	if isUI(r) && status != 200 {
		s.problem(w, r, status, page.Problem)
		return
	}
	s.render(w, r, status, "feed_delete", "Удаление подписки", page)
}
