//go:build slice && !pgapp

package store

import (
	"path/filepath"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

func TestCatalogLibrarySnapshot(t *testing.T) {
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "library")
	if err = Init(ctx, dir); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rootOK(t, s.Close()) })
	addr, err := source.Resolve("https://habr.com/ru/articles/1/")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.AddArticle(ctx, addr, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Writer.ExecContext(ctx, `
 INSERT INTO sources(source_id,name,home_url) VALUES(1,'Блог','https://habr.com/');
 INSERT INTO feeds(feed_id,url) VALUES(1,'https://habr.com/rss'),(2,'https://habr.com/atom'),(3,'https://habr.com/other');
 INSERT INTO subscriptions(subscription_id,source_id,feed_id,state) VALUES(1,1,1,'retired'),(2,1,2,'paused'),(3,1,3,'active');
 INSERT INTO feed_keys VALUES(1,'a','digest'),(1,'b','digest'),(2,'c','digest');
 INSERT INTO discoveries(discovery_id,identity,url,first_seen_at,last_seen_at,article_id) SELECT 1,'article:'||adapter||':'||external_key,url,1,1,id FROM articles;
 INSERT INTO discovery_origins VALUES(1,1,1,'a',1,1),(1,1,1,'b',1,1),(1,2,2,'c',1,1);
 INSERT INTO batches(id,kind,state,created_at) VALUES(1,'manual','paused',1);
 INSERT INTO jobs(article_id,batch_id,operation,updated_at) SELECT id,1,'process',1 FROM articles;
 INSERT INTO worker_status VALUES(1,0);
 UPDATE articles SET hubs='["Тема"]',labels='["Тип"]',error='Сбой';`)
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.Library(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Articles) != 1 || len(l.Subscriptions) != 3 || !l.Heartbeat.Valid || l.Heartbeat.Int64 != 0 {
		t.Fatalf("%+v", l)
	}
	a := l.Articles[0]
	if a.ID != id || !a.HasError || a.Active != "paused" || a.Hubs[0] != "Тема" || a.Labels[0] != "Тип" || len(a.Subscriptions) != 2 || a.Subscriptions[0].ID != 1 || a.Subscriptions[1].ID != 2 {
		t.Fatalf("%+v", a)
	}
}
