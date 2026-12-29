//go:build slice && !pgapp

package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLibraryQueryPlan(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(physicalTemp(t), "plans")
	rootOK(t, Init(ctx, dir))
	s, err := Open(ctx, dir, false)
	rootOK(t, err)
	t.Cleanup(func() { rootOK(t, s.Close()) })
	_, err = s.Writer.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<5000)
 INSERT INTO articles(id,adapter,external_key,url,seq,origin,created_at,updated_at)
 SELECT printf('%064x',i),'example.org',i,'https://example.org/'||i,i,'manual',1,1 FROM n;
 INSERT INTO batches(id,kind,state,created_at) VALUES(1,'manual','done',0);
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT id,1,'process','failed',2 FROM articles;
 WITH RECURSIVE attempts(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM attempts WHERE i<5000)
 INSERT INTO jobs(article_id,batch_id,operation,state,updated_at) SELECT printf('%064x',1),1,'refresh','failed',i FROM attempts`)
	rootOK(t, err)
	for _, tc := range []struct {
		query   string
		args    []any
		indexes []string
	}{
		{dueFeedsSQL, []any{1, 1}, []string{"due_feeds", "active_subscriptions"}},
		{`SELECT discovery_id FROM discovery_origins WHERE subscription_id=?`, []any{1}, []string{"origins_by_subscription"}},
		{`SELECT url,article_id FROM discoveries WHERE identity=?`, []any{"article:habr.com:42"}, []string{"(identity=?)"}},
	} {
		plan := explain(t, s, tc.query, tc.args...)
		for _, index := range tc.indexes {
			if !strings.Contains(plan, index) {
				t.Errorf("missing %s: %s", index, plan)
			}
		}
	}
	plan := explain(t, s, batchCandidates, 0)
	for _, alias := range []string{"j", "f", "s"} {
		if strings.Contains(plan, "SCAN "+alias+" ") {
			t.Errorf("unbounded job history scan: %s", alias)
		}
	}
	preview, err := batchPreview(ctx, s.DB, 0, 0)
	rootOK(t, err)
	if len(preview.Retries) != 5000 {
		t.Fatalf("retry candidates: %d", len(preview.Retries))
	}
}

func explain(t *testing.T, s *Store, query string, args ...any) string {
	t.Helper()
	rows, err := s.DB.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	rootOK(t, err)
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		rootOK(t, rows.Scan(&id, &parent, &unused, &detail))
		plan.WriteString(detail + "\n")
	}
	rootOK(t, rows.Err())
	rootOK(t, rows.Close())
	t.Log(plan.String())
	return plan.String()
}
