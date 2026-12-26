//go:build slice

package postgres

import (
	"errors"
	"testing"

	"github.com/jtprogru/afterlink/internal/store"
)

// На восстановленной паре до и после применения того же расширения, что и в Compose.
func TestWithoutReactions(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil || l.ReactionsEnabled() {
		t.Fatal("старая схема", err)
	}
	f := store.InboxFilter{State: "all", Sort: "seen", Page: 1}
	p, err := l.Inbox(ctx, f)
	if err != nil || p.Reactions || len(p.Items) != 7 {
		t.Fatal("нет старых находок", err)
	}
	f.Reaction = "none"
	if _, err = l.Inbox(ctx, f); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("принят фильтр без поддержки", err)
	}
	if err = l.SetReaction(ctx, p.Items[0].ID, "none", "like"); !errors.Is(err, store.ErrInvalid) {
		t.Fatal("принята запись без поддержки", err)
	}
}

func TestReactionUpgrade(t *testing.T) {
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil || !l.ReactionsEnabled() || !l.RequiresArticleSeq() {
		t.Fatal("расширения схемы 10", err)
	}
	checkFeedHistory(t, ctx, l)
	second, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	f := store.InboxFilter{State: "all", Sort: "seen", Page: 1, Reaction: "none"}
	p, err := l.Inbox(ctx, f)
	if err != nil || !p.Reactions || len(p.Items) != 7 {
		t.Fatal("обновление привело к потере данных", err)
	}
	before, err := l.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := p.Items[0].ID
	results := make(chan error, 2)
	go func() { results <- l.SetReaction(ctx, id, "none", "like") }()
	go func() { results <- second.SetReaction(ctx, id, "none", "dislike") }()
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, store.ErrConflict) {
		t.Fatal("конфликт двух вкладок", a, b)
	}
	p, err = l.Inbox(ctx, f)
	if err != nil || len(p.Items) != 6 {
		t.Fatal("ожидалась ровно одна оценка", err)
	}
	if after, err := l.Status(ctx); err != nil || before != after {
		t.Fatal("изменение состояния библиотеки", err)
	}
	if _, err = l.conn.Exec(ctx, `UPDATE public.discoveries SET reaction='skip' WHERE discovery_id=$1`, id); err == nil {
		t.Fatal("нет ограничения значения оценки")
	}
}
