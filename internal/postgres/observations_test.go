package postgres

import (
	"errors"
	"testing"

	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func TestObservationsGenericURL(t *testing.T) {
	a, err := source.Resolve("https://notes.example/Post?x=1&x=2")
	if err != nil {
		t.Fatal(err)
	}
	identity := store.ArticleIdentity(a)
	item := store.FeedCandidate{Address: a, URL: a.URL, Identity: identity, Digest: feeds.Digest(identity), Key: "guid:post"}
	if got, err := observations(store.FeedIssue{Candidates: []store.FeedCandidate{item, item}}); err != nil || len(got) != 1 {
		t.Fatal("повтор", got, err)
	}
	wrong := item
	wrong.Key = "link:" + feeds.Digest("url:"+a.URL)
	if _, err := observations(store.FeedIssue{Candidates: []store.FeedCandidate{wrong}}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("принят чужой отпечаток ключа: %v", err)
	}
	for _, raw := range []string{a.URL + "#fragment", "https://NOTES.example/Post?x=1&x=2", "https://notes.example/Post?x=2&x=1"} {
		other := item
		other.URL = raw
		if _, err := observations(store.FeedIssue{Candidates: []store.FeedCandidate{item, other}}); !errors.Is(err, store.ErrConflict) {
			t.Errorf("принята подмена полного URL %s: %v", raw, err)
		}
	}
}
