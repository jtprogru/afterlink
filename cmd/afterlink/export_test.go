//go:build pgapp

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func exportDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func exported(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0600 {
		t.Fatalf("ожидался файл 0600: %v %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (s *commandMock) ExportArticles(_ context.Context, w io.Writer) (int, error) {
	s.calls = append(s.calls, "articles")
	_, err := io.WriteString(w, s.exportData)
	return 501, errors.Join(err, s.exportErr)
}

func (s *commandMock) ExportFeeds(_ context.Context, w io.Writer, format string) (int, int, error) {
	s.calls = append(s.calls, "feeds:"+format)
	_, err := io.WriteString(w, s.exportData)
	return s.feedCount, 1, errors.Join(err, s.exportErr)
}

func TestExportArticles(t *testing.T) {
	dir := exportDir(t)
	t.Setenv("AFTERLINK_HTTP_MAX_ATTEMPTS", "0")
	var want strings.Builder
	for i := 501; i > 0; i-- {
		fmt.Fprintf(&want, "https://habr.com/ru/articles/%d/\n", i)
	}
	s := &commandMock{exportData: want.String()}
	for _, name := range []string{"articles.txt", "повтор"} {
		path := filepath.Join(dir, name)
		out := s.invoke(t, 0, "articles", "export", "articles", "--output", path)
		if out != "articles=501\n" || exported(t, path) != want.String() {
			t.Fatal("неполный список или неверный порядок", out)
		}
	}
	s.exportErr = errors.New("секрет")
	if got := s.invoke(t, 1, "articles", "export", "articles", "--output", filepath.Join(dir, "bad")); got != "" {
		t.Fatal(got)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("остатки после ошибки: %v %v", entries, err)
	}
}

func TestExportFeeds(t *testing.T) {
	dir := exportDir(t)
	const rss = `{"id":7,"url":"https://news.example/секрет?token=ru%2Fen","format":"RSS"}`
	const atom = `{"id":9,"url":"https://news.example/секрет?token=two","format":"Atom"}`
	const all = rss + `,` + atom + `,{"id":12,"url":"https://news.example/other","format":null}`
	for _, tc := range []struct {
		name, format, feeds string
		count               int
	}{
		{"all", "", all, 3}, {"again", "", all, 3}, {"rss", "rss", rss, 1}, {"atom", "atom", atom, 1},
	} {
		path := filepath.Join(dir, tc.name)
		args := []string{"export", "feeds", "--output", path}
		if tc.format != "" {
			args = append(args, "--format", tc.format)
		}
		s := &commandMock{feedCount: tc.count, exportData: `{"version":2,"feeds":[` + tc.feeds + `]}` + "\n"}
		out := s.invoke(t, 0, "feeds:"+tc.format, args...)
		if out != fmt.Sprintf("feeds=%d unknown=1\n", tc.count) || exported(t, path) != s.exportData {
			t.Fatal(tc.name, out)
		}
	}
}

func TestExportOutput(t *testing.T) {
	dir := exportDir(t)
	s := &commandMock{exportData: "замена"}
	path := filepath.Join(dir, "секрет")
	for _, flags := range [][]string{{}, {"--output", "relative"}, {"--output", path, "--format", "xml"}, {"--output", path, "--format="}, {"--output", path, "--output", path}} {
		s.invoke(t, 2, "", append([]string{"export", "feeds"}, flags...)...)
	}
	s.invoke(t, 2, "", "export", "articles", "--output", path, "--format", "rss")
	if err := os.WriteFile(path, []byte("не менять"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	alias := filepath.Join(exportDir(t), "alias")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{path, link} {
		s.invoke(t, 1, "articles", "export", "articles", "--output", target)
	}
	s.invoke(t, 1, "", "export", "articles", "--output", filepath.Join(alias, "new"))
	if got, err := os.Readlink(link); err != nil || got != path || exported(t, path) != "не менять" {
		t.Fatal("затронут чужой файл или ссылка")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	s.invoke(t, 1, "", "export", "articles", "--output", filepath.Join(dir, "public"))
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("лишние файлы: %v %v", entries, err)
	}
}
