package web

import (
	"context"
	"net/http"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

type Intake interface {
	// AddArticles returns one result per address, in input order.
	AddArticles(ctx context.Context, addresses []source.Address, now int64) ([]store.ArticleAddition, error)
	DecideDiscovery(ctx context.Context, id int64, expected, action string, now int64) error
}

type inboxReactions interface {
	ReactionsEnabled() bool
	SetReaction(ctx context.Context, id int64, expected, reaction string) error
}

func (s *Server) intakeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+articlesAPIPath, s.addArticlesAPI)
	mux.HandleFunc("POST /articles", s.addArticle)
	for _, action := range []string{"save", "skip", "restore"} {
		mux.HandleFunc("POST /inbox/{id}/"+action, s.inboxAction)
	}
	if reactions, ok := s.intake.(inboxReactions); ok && reactions.ReactionsEnabled() {
		s.reactions = reactions
		mux.HandleFunc("POST /inbox/{id}/reaction", s.inboxAction)
	}
}
