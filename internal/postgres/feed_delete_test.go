//go:build slice

package postgres

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/feeds"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// Только на отдельной пустой паре: в том числе меняем расширение отметок.
func TestFeedDeletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn := connectSlice(t, ctx)
	bucket := sliceBucket(t, "afterlink-slice")
	if err := Init(ctx, conn, bucket); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, conn, bucket)
	if err != nil || !l.FeedDeletionEnabled(ctx) || l.DeletionEnabled() {
		t.Fatal("удаление подписок не зависит от удаления статей", err)
	}
	second, err := l.Session(ctx, connectSlice(t, ctx))
	if err != nil {
		t.Fatal(err)
	}
	s := &deletionSlice{t, ctx, l, second, fixtureTime}
	s.checkFormat()
	s.checkGroups()
	s.checkObservation()
	s.checkSharedFeed()
	s.checkArchives()
	s.checkLease()
	s.checkRollback()
	s.checkLostCommit()
}

type deletionSlice struct {
	*testing.T
	ctx context.Context
	*Library
	second *Library
	now    int64
}

func (s *deletionSlice) must(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

func (s *deletionSlice) exec(sql string, args ...any) {
	s.Helper()
	_, err := s.conn.Exec(s.ctx, sql, args...)
	s.must(err)
}

func (s *deletionSlice) check(sql string, args ...any) {
	s.Helper()
	var ok bool
	s.must(s.conn.QueryRow(s.ctx, sql, args...).Scan(&ok))
	if !ok {
		s.Fatal(sql, args)
	}
}

func (s *deletionSlice) clock() time.Time { return time.UnixMilli(s.now) }

func (s *deletionSlice) claim(id int64) store.FeedLease {
	s.Helper()
	s.now += 300000
	f, err := s.ClaimFeed(s.ctx, id, 0, s.clock, time.Minute, 3)
	s.must(err)
	until, err := s.FeedGate(f).Reserve(s.ctx, []string{f.Host}, func() int64 { return s.now }, 5000)
	if err != nil || until != 0 {
		s.Fatal("допуск", until, err)
	}
	return f
}

func deletionIssue(ids ...int) store.FeedIssue {
	i := store.FeedIssue{Format: "RSS", Read: len(ids)}
	for n, id := range ids {
		a, _ := source.Resolve(fmt.Sprintf("https://habr.com/ru/articles/%d/", id))
		identity := store.ArticleIdentity(a)
		i.Candidates = append(i.Candidates, store.FeedCandidate{Address: a, Identity: identity, Digest: feeds.Digest(identity), Key: fmt.Sprintf("guid:%d/%d", id, n), URL: a.URL})
	}
	return i
}

func (s *deletionSlice) active(name string, ids ...int) int64 {
	s.Helper()
	id, inserted, err := s.CreateFeed(s.ctx, name, "https://delete.example/"+name, 5, &s.now)
	if err != nil || !inserted {
		s.Fatal(name, err)
	}
	_, _, err = s.AcceptFeed(s.ctx, s.claim(id), s.clock, deletionIssue(ids...))
	s.must(err)
	return id
}

func (s *deletionSlice) archive(name string, ids ...int) int64 {
	s.Helper()
	id := s.active(name, ids...)
	s.must(s.ControlFeed(s.ctx, id, 2, "retire", s.now))
	return id
}

func (s *deletionSlice) discovery(article int) int64 {
	s.Helper()
	var id int64
	s.must(s.conn.QueryRow(s.ctx, `SELECT discovery_id FROM discoveries WHERE identity=$1`, deletionIssue(article).Candidates[0].Identity).Scan(&id))
	return id
}

func (s *deletionSlice) preview(id int64) store.FeedDeletion {
	s.Helper()
	p, err := s.PreviewFeedDeletion(s.ctx, id)
	s.must(err)
	b, err := hex.DecodeString(p.Fingerprint)
	if err != nil || len(b) != 32 || p.ID != id || p.Host != "delete.example" || p.Total != p.Shared+p.Removed+p.KeptSkipped+p.KeptReaction+p.KeptArticle {
		s.Fatal("предпросмотр", p, err)
	}
	return p
}

func (s *deletionSlice) confirm(p store.FeedDeletion, want error) {
	s.Helper()
	got, err := s.second.DeleteFeed(s.ctx, p.ID, p.Fingerprint)
	if !errors.Is(err, want) || err == nil && got != p || err != nil && got != (store.FeedDeletion{}) {
		s.Fatal("подтверждение", got, err, "ожидалось", p, want)
	}
}

func (s *deletionSlice) checkFormat() {
	a := s.archive("format", 1001, 1002, 1003, 1004)
	s.archive("other", 1001)
	s.must(s.DecideDiscovery(s.ctx, s.discovery(1002), "new", "skip", s.now))
	_, err := s.AddArticles(s.ctx, []source.Address{deletionIssue(1003).Candidates[0].Address}, s.now)
	s.must(err)
	p := s.preview(a)
	if _, err := s.PreviewFeedDeletion(s.ctx, 0); !errors.Is(err, store.ErrInvalid) {
		s.Fatal("нулевой ID", err)
	}
	s.confirm(store.FeedDeletion{ID: a, Fingerprint: "not-a-digest"}, store.ErrInvalid)
	s.exec(`SET default_transaction_read_only=on`)
	if s.FeedDeletionEnabled(s.ctx) {
		s.Fatal("только чтение")
	}
	s.exec(`RESET default_transaction_read_only`)
	blocked := func() {
		s.Helper()
		_, err := s.PreviewFeedDeletion(s.ctx, a)
		if s.FeedDeletionEnabled(s.ctx) || !errors.Is(err, store.ErrDatabase) {
			s.Fatal("неподтверждённая схема отметок", err)
		}
		s.confirm(p, store.ErrDatabase)
	}
	s.exec(`ALTER TABLE discoveries DROP CONSTRAINT discovery_reaction_v1`)
	blocked()
	s.exec(`ALTER TABLE discoveries ADD CONSTRAINT discovery_reaction_v1 CHECK (reaction IN ('like','dislike')) NOT VALID`)
	blocked()
	s.exec(`ALTER TABLE discoveries DROP CONSTRAINT discovery_reaction_v1; UPDATE discoveries SET reaction='none';
		ALTER TABLE discoveries ADD CONSTRAINT discovery_reaction_v1 CHECK (reaction <> '')`)
	blocked()
	s.exec(`ALTER TABLE discoveries DROP COLUMN reaction`)
	if !s.FeedDeletionEnabled(s.ctx) {
		s.Fatal("нет столбца отметок")
	}
	s.confirm(p, store.ErrConflict)
	without := s.preview(a)
	if without.Total != 4 || without.Shared != 1 || without.Removed != 1 || without.KeptArticle != 1 || without.KeptSkipped != 1 {
		s.Fatal(without)
	}
	s.exec(reactionSchema)
	s.confirm(without, store.ErrConflict)
	s.exec(`ALTER TABLE discoveries DROP COLUMN reaction`)
	s.confirm(without, nil)
	s.exec(reactionSchema)
}

func (s *deletionSlice) checkGroups() {
	a := s.archive("groups", 1011, 1012, 1013, 1014, 1015, 1014)
	b := s.archive("shared", 1011)
	x, y, z := s.discovery(1012), s.discovery(1013), s.discovery(1015)
	p := s.preview(a)
	s.must(s.second.DecideDiscovery(s.ctx, x, "new", "skip", s.now))
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	_, err := s.second.AddArticles(s.ctx, []source.Address{deletionIssue(1013).Candidates[0].Address}, s.now)
	s.must(err)
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	s.must(s.second.SetReaction(s.ctx, z, "none", "dislike"))
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	if p.Total != 5 || p.Observations != 5 || p.Removed != 1 || p.Shared != 1 || p.KeptArticle != 1 || p.KeptSkipped != 1 || p.KeptReaction != 1 || p.Name != "groups" {
		s.Fatal(p)
	}
	s.check(`SELECT count(*)=6 FROM feed_keys WHERE feed_id=$1`, a)
	s.must(s.SetReaction(s.ctx, z, "dislike", "like"))
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	s.exec(`UPDATE discovery_origins SET first_seen_at=NULL WHERE feed_id=$1`, b)
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	s.exec(`UPDATE feed_seen SET first_seen_at=NULL WHERE feed_id=$1`, a)
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	s.exec(`UPDATE feed_keys SET item_key_digest=repeat('a',64) WHERE feed_id=$1 AND item_key_digest=$2`, a, feeds.Digest("guid:1014/5"))
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	s.must(s.EditFeed(s.ctx, a, 3, "groups", 5))
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	removed := s.discovery(1014)
	s.confirm(p, nil)
	s.confirm(p, store.ErrNotFound)
	var export bytes.Buffer
	_, _, err = s.ExportFeeds(s.ctx, &export, "")
	s.must(err)
	if bytes.Contains(export.Bytes(), fmt.Appendf(nil, `"id":%d,`, a)) || !bytes.Contains(export.Bytes(), fmt.Appendf(nil, `"id":%d,`, b)) {
		s.Fatal("выгрузка должна содержать только оставшуюся из двух архивных подписок")
	}
	s.check(`SELECT NOT EXISTS(SELECT FROM feeds WHERE feed_id=$1) AND NOT EXISTS(SELECT FROM discoveries WHERE discovery_id=$2)
		AND (SELECT count(*) FROM discoveries WHERE discovery_id=ANY($3) AND origin_removed)=3
		AND EXISTS(SELECT FROM discovery_origins JOIN discoveries USING(discovery_id) WHERE feed_id=$4 AND NOT origin_removed AND discovery_origins.first_seen_at IS NULL)
		AND EXISTS(SELECT FROM discoveries WHERE discovery_id=$5 AND decision='new' AND article_id IS NOT NULL)`, a, removed, []int64{x, y, z}, b, y)
	s.must(s.DecideDiscovery(s.ctx, x, "skipped", "restore", s.now))
	s.must(s.SetReaction(s.ctx, z, "like", "none"))
	var before string
	s.must(s.conn.QueryRow(s.ctx, `SELECT jsonb_agg(d ORDER BY discovery_id)::text FROM discoveries d WHERE discovery_id=ANY($1)`, []int64{x, z}).Scan(&before))
	for _, id := range []int64{b, s.archive("empty")} {
		s.confirm(s.preview(id), nil)
		s.check(`SELECT jsonb_agg(d ORDER BY discovery_id)::text=$2 FROM discoveries d WHERE discovery_id=ANY($1)`, []int64{x, z}, before)
	}
	newID := s.active("groups", 1012, 1014, 1015)
	s.confirm(p, store.ErrNotFound)
	if newID <= a || s.discovery(1014) <= removed || s.discovery(1012) != x || s.discovery(1015) != z {
		s.Fatal("повторное добавление")
	}
	s.check(`SELECT count(*)=3 AND NOT bool_or(origin_removed) FROM discoveries JOIN discovery_origins USING(discovery_id) WHERE feed_id=$1`, newID)
}

func (s *deletionSlice) checkObservation() {
	a := s.archive("history", 1021, 1022)
	b := s.active("seen", 1021, 1022)
	x, y := s.discovery(1021), s.discovery(1022)
	s.must(s.DecideDiscovery(s.ctx, x, "new", "skip", s.now))
	// В прежней версии начальная граница Б не создавала происхождений.
	s.exec(`DELETE FROM discovery_origins WHERE feed_id=$1`, b)
	p := s.preview(a)
	if p.Total != 2 || p.KeptSkipped != 1 || p.Removed != 1 {
		s.Fatal(p)
	}
	s.confirm(p, nil)
	s.check(`SELECT origin_removed AND decision='skipped' AND NOT EXISTS(SELECT FROM discoveries WHERE discovery_id=$2)
		AND (SELECT count(*) FROM feed_seen WHERE feed_id=$3)=2 AND (SELECT count(*) FROM feed_keys WHERE feed_id=$3)=2
		FROM discoveries WHERE discovery_id=$1`, x, y, b)
	i := deletionIssue(1021, 1022)
	_, _, err := s.AcceptFeed(s.ctx, s.claim(b), s.clock, i)
	s.must(err)
	s.check(`SELECT NOT origin_removed AND decision='skipped' AND NOT EXISTS(SELECT FROM discoveries WHERE discovery_id=$2)
		AND (SELECT count(*) FROM discovery_origins WHERE feed_id=$3)=1 FROM discoveries WHERE discovery_id=$1`, x, y, b)
	i.ImportCurrent = true
	_, _, err = s.AcceptFeed(s.ctx, s.claim(b), s.clock, i)
	s.must(err)
	if s.discovery(1021) != x || s.discovery(1022) <= y {
		s.Fatal("явный импорт после обычного повтора")
	}
	s.check(`SELECT count(*)=2 AND bool_and(feed_id=$1) FROM discovery_origins WHERE discovery_id=ANY($2)`, b, []int64{x, s.discovery(1022)})
	const raw = "https://delete.example/history"
	replaced, err := s.ReplaceFeed(s.ctx, b, 2, raw)
	s.must(err)
	if replaced <= b || !errors.Is(s.RestoreFeed(s.ctx, a, 3, raw), store.ErrConflict) || !errors.Is(s.EditFeed(s.ctx, a, 3, "old", 5), store.ErrConflict) {
		s.Fatal("старый ID после замены", replaced)
	}
	s.confirm(p, store.ErrNotFound)
	s.check(`SELECT revision=1 AND url=$2 FROM direct_feeds WHERE feed_id=$1`, replaced, raw)
	// Наблюдения без находок, заблокированная до отписки подписка.
	h := s.active("only-seen")
	s.exec(`INSERT INTO feed_seen SELECT $1,identity_digest,NULL,NULL FROM feed_seen WHERE feed_id=$2`, h, b)
	s.exec(`INSERT INTO subscription_seen SELECT subscription_id,feed_id,identity_digest FROM direct_feeds JOIN feed_seen USING(feed_id) WHERE feed_id=$1`, h)
	s.exec(`INSERT INTO feed_keys SELECT $1,item_key_digest,identity_digest FROM feed_keys WHERE feed_id=$2`, h, b)
	_, err = s.FailFeed(s.ctx, s.claim(h), s.clock, "HTTP 410", true, 0, 0)
	s.must(err)
	s.must(s.ControlFeed(s.ctx, h, 3, "retire", s.now))
	p = s.preview(h)
	if p.Total != 0 || p.Observations != 2 {
		s.Fatal(p)
	}
	s.confirm(p, nil)
	s.check(`SELECT count(*)=2 FROM discovery_origins WHERE feed_id=$1`, b)
}

func (s *deletionSlice) checkSharedFeed() {
	a := s.active("section", 1071, 1072, 1073)
	shared, removed, kept := s.discovery(1071), s.discovery(1072), s.discovery(1073)
	s.must(s.SetReaction(s.ctx, kept, "none", "like"))
	var section int64
	s.must(s.conn.QueryRow(s.ctx, `WITH src AS (
		INSERT INTO sources(name,home_url,host,path_prefix) VALUES ('Раздел','https://habr.com/ru/','habr.com','/ru/') RETURNING source_id)
		INSERT INTO subscriptions(feed_id,source_id) SELECT $1,source_id FROM src RETURNING subscription_id`, a).Scan(&section))
	s.must(s.ControlFeed(s.ctx, a, 2, "retire", s.now))
	s.check(`SELECT url IS NULL FROM direct_feeds WHERE feed_id=$1`, a)
	// Вторая подписка видела общую находку и ещё одну ссылку без находки.
	s.exec(`INSERT INTO feed_seen VALUES ($1,repeat('a',64),1,1)`, a)
	s.exec(`INSERT INTO feed_keys VALUES ($1,repeat('b',64),repeat('a',64))`, a)
	s.exec(`INSERT INTO subscription_seen SELECT $1,feed_id,identity_digest FROM feed_seen WHERE feed_id=$2
		AND identity_digest IN (repeat('a',64),(SELECT identity_digest FROM discoveries WHERE discovery_id=$3))`, section, a, shared)
	p := s.preview(a)
	s.exec(`INSERT INTO discovery_origins(discovery_id,subscription_id,feed_id,first_seen_at,last_seen_at) VALUES ($1,$2,$3,1,2)`, shared, section, a)
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	if p.Total != 3 || p.Shared != 1 || p.Removed != 1 || p.KeptReaction != 1 || p.Observations != 3 {
		s.Fatal("состав прямой подписки", p)
	}
	s.exec(`UPDATE subscriptions SET revision=revision+1 WHERE feed_id=$1 AND source_id IS NULL`, a)
	s.confirm(p, store.ErrConflict)
	p = s.preview(a)
	s.exec(`CREATE FUNCTION lose_history() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		DELETE FROM subscription_seen WHERE feed_id=OLD.feed_id; RETURN NULL; END $$;
		CREATE TRIGGER lose_history AFTER DELETE ON subscriptions FOR EACH ROW EXECUTE FUNCTION lose_history()`)
	s.confirm(p, store.ErrConflict)
	s.exec(`DROP TRIGGER lose_history ON subscriptions`)
	s.confirm(p, nil)
	s.confirm(p, store.ErrNotFound)
	s.check(`SELECT revision=3 AND url='https://delete.example/section'
		AND (SELECT count(*)=1 AND bool_and(subscription_id=$2 AND state='paused') FROM subscriptions WHERE feed_id=$1)
		AND (SELECT count(*)=2 AND bool_and(subscription_id=$2) FROM subscription_seen WHERE feed_id=$1)
		AND (SELECT count(*)=4 FROM feed_seen JOIN feed_keys USING(feed_id,identity_digest) WHERE feed_id=$1)
		AND (SELECT count(*)=1 AND bool_and(subscription_id=$2 AND discovery_id=$3 AND NOT origin_removed)
			FROM discovery_origins JOIN discoveries USING(discovery_id) WHERE feed_id=$1)
		AND NOT EXISTS (SELECT FROM discoveries WHERE discovery_id=$4)
		AND (SELECT origin_removed AND reaction='like' FROM discoveries WHERE discovery_id=$5)
		FROM feeds WHERE feed_id=$1`, a, section, shared, removed, kept)
	b := s.active("after-section", 1072, 1073)
	s.check(`SELECT count(*)=2 AND bool_and(feed_id=$1 AND NOT origin_removed) FROM discovery_origins
		JOIN discoveries USING(discovery_id) WHERE discovery_id IN ($2,$3)`, b, s.discovery(1072), kept)
}

func (s *deletionSlice) checkArchives() {
	for n := range 4 {
		a := s.archive(fmt.Sprintf("first%d", n), 1030+n)
		b := s.archive(fmt.Sprintf("second%d", n), 1030+n)
		if n%2 != 0 {
			a, b = b, a
		}
		x := s.discovery(1030 + n)
		if n >= 2 {
			s.must(s.SetReaction(s.ctx, x, "none", "dislike"))
		}
		pa, pb := s.preview(a), s.preview(b)
		if pa.Shared != 1 || pb.Shared != 1 {
			s.Fatal(pa, pb)
		}
		s.confirm(pa, nil)
		s.confirm(pb, store.ErrConflict)
		pb = s.preview(b)
		if n < 2 && pb.Removed != 1 || n >= 2 && pb.KeptReaction != 1 {
			s.Fatal(pb)
		}
		s.confirm(pb, nil)
		s.check(`SELECT EXISTS(SELECT FROM discoveries WHERE discovery_id=$1)=$2 AND NOT EXISTS(SELECT FROM discoveries WHERE discovery_id=$1 AND (reaction IS DISTINCT FROM 'dislike' OR NOT origin_removed))`, x, n >= 2)
	}
}

func (s *deletionSlice) checkLease() {
	a := s.active("lease", 1041)
	f := s.claim(a)
	s.must(s.ControlFeed(s.ctx, a, 2, "retire", s.now))
	p := s.preview(a)
	s.must(s.second.RestoreFeed(s.ctx, a, 3, "https://delete.example/lease"))
	s.confirm(p, store.ErrConflict)
	if _, err := s.PreviewFeedDeletion(s.ctx, a); !errors.Is(err, store.ErrConflict) {
		s.Fatal("восстановленная подписка", err)
	}
	_, err := s.ReplaceFeed(s.ctx, a, 4, "https://delete.example/another")
	s.must(err)
	s.confirm(p, store.ErrConflict)
	s.confirm(s.preview(a), nil)
	if _, _, err := s.AcceptFeed(s.ctx, f, s.clock, deletionIssue(1042)); !errors.Is(err, store.ErrLease) {
		s.Fatal("поздний выпуск", err)
	}
}

func (s *deletionSlice) checkRollback() {
	a := s.archive("rollback", 1051, 1052, 1053, 1054)
	b := s.archive("survivor", 1053)
	x := s.discovery(1051)
	s.must(s.DecideDiscovery(s.ctx, x, "new", "skip", s.now))
	s.must(s.SetReaction(s.ctx, x, "none", "like"))
	_, err := s.AddArticles(s.ctx, []source.Address{deletionIssue(1051).Candidates[0].Address}, s.now)
	s.must(err)
	s.must(s.DecideDiscovery(s.ctx, s.discovery(1054), "new", "skip", s.now))
	s.must(s.SetReaction(s.ctx, s.discovery(1054), "none", "like"))
	p := s.preview(a)
	if p.Total != 4 || p.KeptArticle != 1 || p.KeptSkipped != 1 || p.Shared != 1 || p.Removed != 1 {
		s.Fatal("приоритеты причин", p)
	}
	s.exec(`UPDATE discoveries SET origin_removed=true WHERE discovery_id=$1`, x)
	if _, err := s.PreviewFeedDeletion(s.ctx, a); !errors.Is(err, store.ErrConflict) {
		s.Fatal("связь при установленном флаге", err)
	}
	s.confirm(p, store.ErrConflict)
	s.exec(`UPDATE discoveries SET origin_removed=false WHERE discovery_id=$1`, x)
	for _, table := range []string{"discovery_origins", "discoveries", "subscription_seen", "subscriptions", "feed_keys"} {
		s.exec(`CREATE OR REPLACE FUNCTION fail_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'rollback'; END $$;
			CREATE TRIGGER fail_delete AFTER DELETE ON ` + table + ` FOR EACH STATEMENT EXECUTE FUNCTION fail_delete()`)
		s.confirm(p, store.ErrDatabase)
		s.exec(`DROP TRIGGER fail_delete ON ` + table)
		if s.preview(a) != p {
			s.Fatal("частичная запись после сбоя", table)
		}
	}
	// То же число обновлений, но фактические ID не совпадают.
	s.exec(`CREATE FUNCTION swap_id() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.discovery_id:=OLD.discovery_id+10000; RETURN NEW; END $$;
		CREATE TRIGGER swap_id BEFORE UPDATE ON discoveries FOR EACH ROW EXECUTE FUNCTION swap_id()`)
	s.confirm(p, store.ErrConflict)
	s.exec(`DROP TRIGGER swap_id ON discoveries`)
	s.exec(fmt.Sprintf(`CREATE FUNCTION shift_date() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE discovery_origins SET first_seen_at=NULL WHERE feed_id=%d; RETURN NULL; END $$;
		CREATE TRIGGER shift_date AFTER DELETE ON feed_keys FOR EACH STATEMENT EXECUTE FUNCTION shift_date()`, b))
	s.confirm(p, store.ErrConflict)
	s.exec(`DROP TRIGGER shift_date ON feed_keys`)
	reopened, err := Open(s.ctx, connectSlice(s.T, s.ctx), s.objects)
	s.must(err)
	if got, err := reopened.PreviewFeedDeletion(s.ctx, a); err != nil || got != p {
		s.Fatal("изменён состав после отката", got, err)
	}
	s.confirm(p, nil)
	s.check(`SELECT origin_removed AND article_id IS NOT NULL AND decision='skipped' AND reaction='like' FROM discoveries WHERE discovery_id=$1`, x)
}

// Тестовая пара работает без TLS. Теряем ответ только после получения
// серверного CommandComplete, когда PostgreSQL уже зафиксировал запись.
type lostCommitConn struct{ net.Conn }

func (c lostCommitConn) Read(dst []byte) (int, error) {
	n, err := c.Conn.Read(dst)
	if bytes.Contains(dst[:n], []byte("COMMIT\x00")) {
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func (s *deletionSlice) checkLostCommit() {
	p := s.preview(s.archive("lost", 1061))
	cfg := s.sliceConn().Config()
	dial := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		return lostCommitConn{conn}, err
	}
	conn, err := pgx.ConnectConfig(s.ctx, cfg)
	s.must(err)
	defer func() { _ = conn.Close(context.Background()) }()
	writer, err := s.Session(s.ctx, conn)
	s.must(err)
	if _, err = writer.DeleteFeed(s.ctx, p.ID, p.Fingerprint); !errors.Is(err, store.ErrCommitUnknown) {
		s.Fatal("потерянный ответ COMMIT", err)
	}
	if _, err = s.PreviewFeedDeletion(s.ctx, p.ID); !errors.Is(err, store.ErrNotFound) {
		s.Fatal("после фиксации", err)
	}
	newID := s.active("lost", 1061)
	s.confirm(p, store.ErrNotFound)
	s.check(`SELECT state='active' AND feed_id>$2 FROM direct_feeds WHERE feed_id=$1`, newID, p.ID)
}
