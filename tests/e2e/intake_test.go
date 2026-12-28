//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/jtprogru/afterlink/internal/httpclient"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
	"github.com/jtprogru/afterlink/internal/web"
)

// Два заранее заданных ответа, не модель уникальности в хранилище.
type intakeScenario struct {
	web.AppStore
	t     *testing.T
	addr  source.Address
	calls atomic.Int32
}

func intakeHandler(t *testing.T, host string) http.Handler {
	addr, err := source.Resolve(articleURL(42))
	check(t, err)
	s := &intakeScenario{t: t, addr: addr}
	t.Cleanup(func() {
		if n := s.calls.Load(); n != 2 {
			t.Errorf("AddArticles: %d вызовов вместо двух", n)
		}
	})
	h, err := web.NewInstalled(s, &httpclient.Client{}, host, false)
	check(t, err)
	return h
}

func (s *intakeScenario) Library(context.Context) (store.Library, error) {
	return store.Library{}, nil
}

func (s *intakeScenario) RequiresArticleSeq() bool { return true }

func (s *intakeScenario) AddArticles(_ context.Context, addresses []source.Address, _ int64) ([]store.ArticleAddition, error) {
	n := s.calls.Add(1)
	if n > 2 || len(addresses) != 1 || addresses[0] != s.addr {
		s.t.Errorf("неожиданный вызов AddArticles №%d: %v", n, addresses)
		return nil, store.ErrInvalid
	}
	return []store.ArticleAddition{{ID: s.addr.ArticleID(), Inserted: n == 1}}, nil
}

func (s *intakeScenario) Card(_ context.Context, id source.ArticleID) (store.ArticleCard, error) {
	if id != s.addr.ArticleID() || s.calls.Load() == 0 {
		return store.ArticleCard{}, store.ErrNotFound
	}
	return store.ArticleCard{ID: id, Address: s.addr, Seq: 1, Origin: "manual", Status: "waiting"}, nil
}

func (s *intakeScenario) QueueArticle(context.Context, source.ArticleID, string, int64, int64, ...int64) (int64, error) {
	s.t.Error("добавление ссылки не должно запускать обработку")
	return 0, store.ErrInvalid
}
