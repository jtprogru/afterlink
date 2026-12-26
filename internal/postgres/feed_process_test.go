//go:build slice

package postgres

import (
	"bytes"
	"os"
	"testing"
)

// Чистая установка для двух конкурирующих добавлений и следующего запуска feeds poll.
func TestPollSetup(t *testing.T) {
	ctx := t.Context()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if n, err := l.ExportArticles(ctx, &b); err != nil || n != 0 || b.Len() != 0 {
		t.Fatal("непустая выгрузка статей", err)
	}
	if n, unknown, err := l.ExportFeeds(ctx, &b, ""); err != nil || n != 0 || unknown != 0 || b.String() != "{\"version\":2,\"feeds\":[],\"retired\":[]}\n" {
		t.Fatal("неверная выгрузка пустых подписок", err)
	}
	id, added, err := l.AddFeed(ctx, "Отказ", "https://missing.example/private?token=private-one", 5)
	if err != nil || !added || l.ControlFeed(ctx, id, 1, "enable", fixtureTime) != nil {
		t.Fatal("первая подписка")
	}
	inTwoProcesses(t, ctx, l, "TestAddFeedChild", "SLICE_ADD_FEED=1")
	list, err := l.Feeds(ctx)
	if err != nil || len(list) != 2 || list[1].Host != "demo.example" || list[1].State != "paused" || list[1].Revision != 1 || list[1].LastAttemptAt != 0 {
		t.Fatal("дубль или неявный опрос")
	}
	if err := l.ControlFeed(ctx, list[1].ID, 1, "enable", fixtureTime); err != nil {
		t.Fatal(err)
	}
}

func TestAddFeedChild(t *testing.T) {
	if os.Getenv("SLICE_ADD_FEED") != "1" {
		t.Skip("дочерний процесс TestPollSetup")
	}
	ctx := t.Context()
	l, err := Open(ctx, connectSlice(t, ctx), sliceBucket(t, "afterlink-slice"))
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := l.AddFeed(ctx, "Выпуск", "https://demo.example/rss/880001?token=private-two", 5)
	if err != nil {
		t.Fatal(err)
	}
	list, err := l.Feeds(ctx)
	if err != nil || len(list) != 2 || id != list[1].ID {
		t.Fatal("не получен общий ID подписки")
	}
}
