//go:build slice

package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

func feedWriter(t *testing.T, ctx context.Context, l *Library) *Library {
	t.Helper()
	s, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Ждём реальной очереди PostgreSQL, а не заданного времени на запуск горутины.
func waitFeedWriter(ctx context.Context, tx pgx.Tx, blocker, waiter *Library) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		var blocked bool
		err := tx.QueryRow(ctx, `SELECT $1=ANY(pg_blocking_pids($2))`,
			int32(blocker.sliceConn().PgConn().PID()), int32(waiter.sliceConn().PgConn().PID())).Scan(&blocked)
		if err != nil || blocked {
			return err
		}
	}
}

// Засекаем подтверждённое ожидание первого писателя до снятия барьера.
func queueFeedWriters(t *testing.T, ctx context.Context, l, first, second *Library, one, two func() error, wantSecond error) (time.Time, time.Duration) {
	t.Helper()
	var wg sync.WaitGroup
	var err1, err2 error
	var blocked, release time.Time
	err := l.write(ctx, func(tx pgx.Tx) error {
		wg.Go(func() { err1 = one() })
		if err := waitFeedWriter(ctx, tx, l, first); err != nil {
			return err
		}
		blocked = time.Now()
		wg.Go(func() { err2 = two() })
		if err := waitFeedWriter(ctx, tx, first, second); err != nil {
			return err
		}
		release = time.Now()
		return nil
	})
	wg.Wait()
	if err != nil || err1 != nil || !errors.Is(err2, wantSecond) {
		t.Fatalf("очередь library_meta: %v; первый: %v; второй: %v, ожидалось %v", err, err1, err2, wantSecond)
	}
	return release, release.Sub(blocked)
}

// Только на отдельной пустой паре PostgreSQL и RustFS.
func TestFeedRemovalRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil {
		t.Fatal(err)
	}
	first, second := feedWriter(t, ctx, l), feedWriter(t, ctx, l)
	for i, scenario := range []string{"приём Б", "удаление А", "отметка", "статья", "восстановление", "замена адреса", "два архива"} {
		t.Run(scenario, func(t *testing.T) {
			s := &deletionSlice{t, ctx, l, second, fixtureTime + int64(i)*3600000}
			article := 780001 + i
			name := fmt.Sprintf("race%d", i)
			a := s.archive(name, article)
			id := s.discovery(article)
			p := s.preview(a)
			if p.Removed != 1 {
				t.Fatal("ожидалось последнее происхождение")
			}
			remove := func(writer *Library, p store.FeedDeletion) func() error {
				return func() error {
					_, err := writer.DeleteFeed(ctx, p.ID, p.Fingerprint)
					return err
				}
			}
			stale := func(one func() error) {
				t.Helper()
				queueFeedWriters(t, ctx, l, first, second, one, remove(second, p), store.ErrConflict)
			}
			switch scenario {
			case "приём Б", "удаление А":
				b := s.active(name + "b")
				f := s.claim(b)
				accept := func(writer *Library) error {
					_, _, err := writer.AcceptFeed(ctx, f, s.clock, deletionIssue(article))
					return err
				}
				if scenario == "приём Б" {
					stale(func() error { return accept(first) })
					if s.preview(a).Shared != 1 || s.discovery(article) != id {
						t.Fatal("не учтено новое происхождение Б")
					}
					return
				}
				queueFeedWriters(t, ctx, l, first, second, remove(first, p), func() error { return accept(second) }, nil)
				s.check(`SELECT discovery_id>$2 AND NOT origin_removed
					AND (SELECT array_agg(feed_id) FROM discovery_origins WHERE discovery_id=d.discovery_id)=ARRAY[$3::bigint]
					AND NOT EXISTS(SELECT FROM feeds WHERE feed_id=$4) FROM discoveries d WHERE discovery_id=$1`,
					s.discovery(article), id, b, a)
			case "отметка":
				stale(func() error { return first.SetReaction(ctx, id, "none", "like") })
				if s.preview(a).KeptReaction != 1 {
					t.Fatal("потеряна оценка")
				}
			case "статья":
				stale(func() error {
					_, err := first.AddArticles(ctx, []source.Address{deletionIssue(article).Candidates[0].Address}, s.now)
					return err
				})
				if s.preview(a).KeptArticle != 1 {
					t.Fatal("потеряна статья")
				}
			case "восстановление":
				stale(func() error { return first.RestoreFeed(ctx, a, 3, "https://delete.example/"+name) })
				s.check(`SELECT state='paused' FROM direct_feeds WHERE feed_id=$1`, a)
			case "замена адреса":
				b := s.active(name + "b")
				stale(func() error {
					_, err := first.ReplaceFeed(ctx, b, 2, "https://delete.example/"+name)
					return err
				})
				s.check(`SELECT state='paused' FROM direct_feeds WHERE feed_id=$1`, a)
			case "два архива":
				b := s.archive(name+"b", article)
				s.must(s.SetReaction(ctx, id, "none", "dislike"))
				p = s.preview(a)
				pb := s.preview(b)
				stale(remove(first, pb))
				fresh := s.preview(a)
				if p.Shared != 1 || pb.Shared != 1 || fresh.KeptReaction != 1 || fresh.Removed != p.Removed || fresh.Fingerprint == p.Fingerprint {
					t.Fatal("изменение состава при тех же нулевых потерях не отменило подтверждение")
				}
			}
		})
	}
}
