//go:build !pgapp

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func exportLibrary(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir := cliTestDir(t)
	invoke(t, 0, "init", "--data-dir", dir)
	s, err := store.Open(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	backup := filepath.Join(filepath.Dir(dir), "выгрузки")
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	return s, backup
}

func exported(t *testing.T, path string) []byte {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0600 {
		t.Fatalf("ожидался файл 0600: %v %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestExportArticles(t *testing.T) {
	s, backup := exportLibrary(t)
	t.Setenv("AFTERLINK_HTTP_MAX_ATTEMPTS", "0")
	var addresses []source.Address
	var want strings.Builder
	for i := 501; i > 0; i-- {
		a, err := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", i))
		if err != nil {
			t.Fatal(err)
		}
		addresses = append(addresses, a)
		fmt.Fprintln(&want, a.URL)
	}
	if _, err := s.AddArticles(t.Context(), addresses, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Writer.Exec(`UPDATE articles SET error='ошибка',unavailable_since=1 WHERE seq=2;
		INSERT INTO discoveries(identity,url,first_seen_at,last_seen_at) VALUES('article:habr.com:600','https://habr.com/ru/articles/600/',1,1)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"articles.txt", "повтор"} {
		path := filepath.Join(backup, name)
		out := invoke(t, 0, "export", "articles", "--data-dir", s.Dir, "--output", path)
		if out != "articles=501\n" || string(exported(t, path)) != want.String() {
			t.Fatalf("неполный список или неверный порядок: %q", out)
		}
	}
	if _, err := s.Writer.Exec(`INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at)
		VALUES(?, 'habr.com', '600', 'https://habr.com/ru/articles/600/', 502, 'manual', 1, 1)`, strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "export", "articles", "--data-dir", s.Dir, "--output", filepath.Join(backup, "bad"))
	if entries, err := os.ReadDir(backup); err != nil || len(entries) != 2 {
		t.Fatalf("остатки после ошибки: %v %v", entries, err)
	}
}

func TestExportFeeds(t *testing.T) {
	s, backup := exportLibrary(t)
	const first = "https://news.example/секрет-1?a=ru%2Fen&token=marker1"
	const second = "https://news.example/секрет-1?a=ru%2Fen&token=marker2"
	if _, err := s.Writer.Exec(`INSERT INTO sources(source_id,name,home_url) VALUES(1,'Наука','https://a.example/'),(2,'Новости','https://b.example/');
		INSERT INTO feeds(feed_id,url,interval_minutes,format,blocked_reason,lease_token,lease_until) VALUES
		(7,?,15,'RSS','http_403',NULL,NULL),(9,?,30,'Atom',NULL,'lease-secret',123),(12,'https://news.example/other',60,NULL,NULL,NULL,NULL);
		INSERT INTO subscriptions(subscription_id,source_id,feed_id,state) VALUES(1,2,7,'paused'),(2,1,7,'active'),(3,1,9,'retired'),(4,2,12,'priming')`, first, second); err != nil {
		t.Fatal(err)
	}
	export := func(name string, count int, flags ...string) []byte {
		t.Helper()
		path := filepath.Join(backup, name)
		out := invoke(t, 0, append([]string{"export", "feeds", "--data-dir", s.Dir, "--output", path}, flags...)...)
		if out != fmt.Sprintf("feeds=%d unknown=1\n", count) {
			t.Fatal(out)
		}
		return exported(t, path)
	}
	all := export("all", 3)
	if !bytes.Equal(all, export("again", 3)) || bytes.Contains(all, []byte("lease-secret")) {
		t.Fatal("выгрузка меняется или содержит аренду")
	}
	var doc struct {
		Version int
		Feeds   []json.RawMessage
	}
	if err := json.Unmarshal(all, &doc); err != nil || doc.Version != 1 || len(doc.Feeds) != 3 {
		t.Fatalf("неверный документ: %s %v", all, err)
	}
	for i, want := range []string{
		`{"id":7,"url":"` + first + `","interval_minutes":15,"format":"RSS","blocked":true,"subscriptions":[{"id":1,"source_id":2,"name":"Новости","state":"paused"},{"id":2,"source_id":1,"name":"Наука","state":"active"}]}`,
		`{"id":9,"url":"` + second + `","interval_minutes":30,"format":"Atom","blocked":false,"subscriptions":[{"id":3,"source_id":1,"name":"Наука","state":"retired"}]}`,
		`{"id":12,"url":"https://news.example/other","interval_minutes":60,"format":null,"blocked":false,"subscriptions":[{"id":4,"source_id":2,"name":"Новости","state":"priming"}]}`,
	} {
		if string(doc.Feeds[i]) != want {
			t.Fatalf("лента %d: %s", i, doc.Feeds[i])
		}
	}
	for i, format := range []string{"rss", "atom"} {
		data := export(format, 1, "--format", format)
		if !bytes.Contains(data, doc.Feeds[i]) || bytes.Contains(data, doc.Feeds[2]) || bytes.Contains(data, doc.Feeds[1-i]) {
			t.Fatalf("фильтр %s: %s", format, data)
		}
	}
}

func TestExportOutput(t *testing.T) {
	s, backup := exportLibrary(t)
	path := filepath.Join(backup, "секрет")
	for _, flags := range [][]string{{}, {"--output", "relative"}, {"--output", path, "--format", "xml"}, {"--output", path, "--format="}, {"--output", path, "--output", path}} {
		invoke(t, 2, append([]string{"export", "feeds", "--data-dir", s.Dir}, flags...)...)
	}
	invoke(t, 2, "export", "articles", "--data-dir", s.Dir, "--output", path, "--format", "rss")
	if err := os.WriteFile(path, []byte("не менять"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(backup, "link")
	alias := backup + "-alias"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(backup, alias); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{path, link, filepath.Join(alias, "new"), filepath.Join(s.Dir, "objects", "new")} {
		invoke(t, 1, "export", "articles", "--data-dir", s.Dir, "--output", target)
	}
	if got, err := os.Readlink(link); err != nil || got != path || string(exported(t, path)) != "не менять" {
		t.Fatal("затронут чужой файл или ссылка")
	}
	if err := os.Chmod(backup, 0755); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "export", "articles", "--data-dir", s.Dir, "--output", filepath.Join(backup, "public"))
	if entries, err := os.ReadDir(backup); err != nil || len(entries) != 2 {
		t.Fatalf("лишние файлы: %v %v", entries, err)
	}
}
