package catalog

import (
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

const collectionLimit = 5

type Collection struct {
	first source.ArticleID
	fixed []source.ArticleID
}

func ParseCollection(v url.Values) (Collection, error) {
	var c Collection
	if len(v) == 0 {
		return c, nil
	}
	if len(v) != 1 {
		return c, store.ErrInvalid
	}
	if len(v["first"]) == 1 {
		id, err := source.ParseArticleID(v.Get("first"))
		if err != nil {
			return c, store.ErrInvalid
		}
		c.first = id
		return c, nil
	}
	if len(v["collection"]) != 1 {
		return c, store.ErrInvalid
	}
	for raw := range strings.SplitSeq(v.Get("collection"), ",") {
		id, err := source.ParseArticleID(raw)
		if err != nil || len(c.fixed) >= collectionLimit || slices.Contains(c.fixed, id) {
			return Collection{}, store.ErrInvalid
		}
		c.fixed = append(c.fixed, id)
	}
	return c, nil
}

func find(articles []*Article, id source.ArticleID) int {
	return slices.IndexFunc(articles, func(a *Article) bool { return a.ID == id })
}

func (l Library) Suggest(current, another source.ArticleID) *Article {
	ready := l.Candidates
	if len(ready) == 0 {
		return nil
	}
	if i := find(ready, current); i >= 0 {
		return ready[i]
	}
	if i := find(ready, another); i >= 0 && len(ready) > 1 {
		n := rand.IntN(len(ready) - 1)
		if n >= i {
			n++
		}
		return ready[n]
	}
	return ready[rand.IntN(len(ready))]
}

func (c Collection) Pick(candidates []*Article) []*Article {
	if c.fixed != nil {
		var items []*Article
		for _, id := range c.fixed {
			if i := find(candidates, id); i >= 0 {
				items = append(items, candidates[i])
			}
		}
		return items
	}
	items := slices.Clone(candidates)
	start := 0
	if i := find(items, c.first); i >= 0 {
		items[0], items[i] = items[i], items[0]
		start = 1
	}
	for i := start; i < min(collectionLimit, len(items)); i++ {
		j := i + rand.IntN(len(items)-i)
		items[i], items[j] = items[j], items[i]
	}
	return items[:min(collectionLimit, len(items))]
}
