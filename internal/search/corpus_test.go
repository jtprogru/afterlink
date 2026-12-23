//go:build acceptance

package search

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jtprogru/afterlink/internal/store"
)

// Run separately: publication fsyncs both objects for each of 5,000 articles.
func TestSearchCorpus(t *testing.T) {
	cases := []struct{ query, section, text string }{
		{`"свежесть данных"`, "Метрики", "Как измерить свежесть данных?"},
		{"сбои очереди", "Доставка", "Сбои при обработке очереди"},
		{"CI/CD", "Сборка", "Локальный CI/CD"},
		{"error_budget", "Alerts", "```\nerror_budget = 1\n```"},
		{`"disk pressure"`, "Capacity", "Avoid disk pressure"},
		{"HTTP 429", "Повторы", "Ответ HTTP со статусом 429"},
		{"C++", "Languages", "Modern C++"},
		{"откат версии", "Релизы", "Откат новой версии"},
		{"WAL checkpoint", "SQLite", "WAL mode: automatic checkpoint"},
		{`"read only"`, "Permissions", "Read only storage"},
		{"SIGTERM", "Shutdown", "Handle SIGTERM safely"},
		{"индекс FTS5", "Поиск", "Индекс на базе FTS5"},
		{"p95", "Latency", "Report p95 in milliseconds"},
		{`"часовой пояс"`, "Таймер", "Настроить часовой пояс"},
		{"резервная копия", "Архив", "Резервная локальная копия"},
		{"невстречающееся", "", ""}, {`"pressure disk"`, "", ""}, {"CI-CD", "", ""},
	}
	ctx := t.Context()
	for _, n := range []int{100, 5000} {
		s := library(t)
		expected := make(map[string]store.Snapshot)
		for i := 1; i <= n; i++ {
			title := fmt.Sprintf("Документ %d", i)
			body := strings.Repeat("Обычный текст. Local notes.\n\n", 1+i%100)
			if i%50 == 0 {
				body += "CI CD, error budget.\n\n"
			}
			if i <= len(cases) && cases[i-1].section != "" {
				c := cases[i-1]
				expected[c.query] = publish(t, s, strconv.Itoa(i), title, body+"## "+c.section+"\n\n"+c.text)
			} else {
				publish(t, s, strconv.Itoa(i), title, body)
			}
		}
		var size int64
		check(t, s.DB.QueryRow(`SELECT sum(size) FROM artifacts WHERE kind='md'`).Scan(&size))
		begin := time.Now()
		report, err := rebuild(ctx, s)
		check(t, err)
		elapsed := time.Since(begin)
		if report.Represented() != n || report.Verified != n || report.partial() {
			t.Fatal(report)
		}
		info, err := os.Stat(filepath.Join(s.Dir, indexName))
		check(t, err)
		t.Logf("n=%d md_bytes=%d index_bytes=%d rebuild=%s %s", n, size, info.Size(), elapsed, report)
		if n == 5000 {
			explainCandidates(t, ctx, s)
		}
		var first, repeat []time.Duration
		for _, c := range cases {
			for round := 0; round < 6; round++ {
				begin = time.Now()
				r := find(t, s, c.query)
				elapsed = time.Since(begin)
				if round == 0 {
					first = append(first, elapsed)
				} else {
					repeat = append(repeat, elapsed)
				}
				if r.Skipped || r.Incomplete || r.More || r.Documents != n {
					t.Fatalf("%q: incomplete results", c.query)
				}
				want, ok := expected[c.query]
				if !ok {
					if len(r.Hits) != 0 {
						t.Fatalf("%q: false positives", c.query)
					}
					continue
				}
				if len(r.Hits) != 1 || r.Hits[0].ID != want.ArticleID || r.Hits[0].SnapshotID != want.ID || r.Hits[0].Section != c.section {
					t.Fatalf("%q: wrong article, version or section: %+v", c.query, r.Hits)
				}
			}
		}
		p95 := func(d []time.Duration) time.Duration { slices.Sort(d); return d[(95*len(d)-1)/100] }
		t.Logf("n=%d first_p95=%s repeated_p95=%s", n, p95(first), p95(repeat))
		for changed := 0; changed <= 1; changed++ {
			if changed == 1 {
				publish(t, s, strconv.Itoa(n), "Изменённый документ", "Обновлённый текст")
			}
			begin = time.Now()
			report, err = update(ctx, s, nil)
			check(t, err)
			t.Logf("n=%d update(%d)=%s %s", n, changed, time.Since(begin), report)
			if report.Replaced != changed || report.Unchanged != n-changed || report.partial() {
				t.Fatal(report)
			}
		}
	}
}

func explainCandidates(t *testing.T, ctx context.Context, s *store.Store) {
	t.Helper()
	check(t, readIndex(ctx, s, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+candidatesSQL, "SIGTERM", "", "", "", "", "", "")
		if err != nil {
			return err
		}
		defer func() { check(t, rows.Close()) }()
		for rows.Next() {
			var id, parent, aux int
			var detail string
			if err := rows.Scan(&id, &parent, &aux, &detail); err != nil {
				return err
			}
			t.Log(detail)
		}
		return rows.Err()
	}))
}
