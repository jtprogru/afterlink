package migrate

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/search"
	"github.com/jtprogru/afterlink/internal/store"
)

// Compare требует остановленной записи. Вызывающий закрывает выделенный сеанс
// сразу после сверки, освобождая блокировку штатных писателей.
func (p *Plan) Compare(ctx context.Context, c *pgx.Conn, b postgres.Objects, queries []string) (int, int, error) {
	if len(queries) == 0 || postgres.LockOffline(ctx, c) != nil {
		return 0, 0, errors.New("нужны контрольные запросы и остановка остальных клиентов PostgreSQL")
	}
	l, err := postgres.Open(ctx, c, b)
	if err != nil {
		return 0, 0, errors.New("не подтверждена готовность установки")
	}
	s, err := store.Open(ctx, p.dir, true)
	if err != nil {
		return 0, 0, errors.New("не удалось открыть исходную копию для чтения")
	}
	defer func() { _ = s.Close() }()
	if err := pgx.BeginTxFunc(ctx, c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return p.verifyRows(ctx, tx)
	}); err != nil {
		return 0, 0, errors.New("не подтверждены данные переноса")
	}
	if err := p.compareCatalog(ctx, s, l); err != nil {
		return 0, 0, err
	}
	stats, err := l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
		original, err := archive.ReadVerified(ctx, p.dir, a)
		if err != nil || !bytes.Equal(original, data) {
			return store.ErrConflict
		}
		return nil
	})
	if err != nil || int64(stats.Objects) != p.Objects || stats.Bytes != p.Bytes || stats.NotUploaded != 0 || stats.Unreferenced != 0 {
		return 0, 0, errors.New("не подтверждены состав или байты архива")
	}
	if err := search.CheckCatalog(ctx, s); err != nil {
		return 0, 0, errors.New("не подтверждено соответствие FTS5 исходному каталогу")
	}
	var hits, fragments int
	for i, raw := range queries {
		m, err := compareSearch(ctx, s, l, raw)
		if err != nil {
			return 0, 0, fmt.Errorf("не подтверждены индексы, выдача или цитаты запроса №%d", i+1)
		}
		hits += m.hits
		fragments += m.fragments
	}
	if fragments == 0 {
		return 0, 0, errors.New("нужен хотя бы один запрос с цитатой в тексте статьи")
	}
	return hits, fragments, nil
}

func (p *Plan) compareCatalog(ctx context.Context, s *store.Store, l *postgres.Library) error {
	want, err := s.Library(ctx)
	if err != nil {
		return errors.New("не удалось прочитать исходный каталог")
	}
	got, err := l.Library(ctx)
	if err != nil || len(want.Articles) != len(got.Articles) || got.Heartbeat.Valid {
		return errors.New("не подтверждён каталог")
	}
	feeds := make(map[int64]store.LibrarySubscription)
	for i, f := range p.feeds.feeds {
		id := f[0].(int64)
		name := p.feeds.subscriptions[i][3].(string)
		feeds[id] = store.LibrarySubscription{ID: id, Name: cmp.Or(name, f[1].(string))}
	}
	bySubscription := make(map[int64]store.LibrarySubscription)
	err = each(ctx, s.DB, `SELECT subscription_id,feed_id FROM subscriptions`, func(rows *sql.Rows) error {
		var id, feed int64
		if err := rows.Scan(&id, &feed); err != nil {
			return err
		}
		bySubscription[id] = feeds[feed]
		return nil
	})
	if err != nil || !slices.Equal(mergedSubscriptions(want.Subscriptions, bySubscription), got.Subscriptions) {
		return errors.New("не подтверждены подписки каталога")
	}
	for i, row := range want.Articles {
		old, err := s.Card(ctx, row.ID)
		if err != nil {
			return fmt.Errorf("не удалось прочитать исходную карточку seq=%d", row.Seq)
		}
		current, err := l.Card(ctx, row.ID)
		if err != nil {
			return fmt.Errorf("не удалось прочитать перенесённую карточку seq=%d", row.Seq)
		}
		// SQLite не выбирает ModifiedAt в каталоге и оставляет пустые списки nil.
		row.ModifiedAt = old.Meta.ModifiedAt
		if len(row.Hubs) == 0 {
			row.Hubs = old.Meta.Hubs
		}
		if len(row.Labels) == 0 {
			row.Labels = old.Meta.Labels
		}
		row.Subscriptions = mergedSubscriptions(row.Subscriptions, bySubscription)
		if row.Active == "running" {
			row.Active = "queued"
			if old.Paused {
				row.Active = "paused"
			}
		}
		// SQLite не вычисляет MissingCopy и не возвращает seq в карточке.
		row.MissingCopy = current.MissingCopy
		old.MissingCopy, old.Seq = row.MissingCopy, row.Seq
		if !reflect.DeepEqual(row, got.Articles[i]) {
			return fmt.Errorf("не совпадает строка каталога seq=%d", row.Seq)
		}
		old.Subscriptions = mergedSubscriptions(old.Subscriptions, bySubscription)
		old.Heartbeat = nil
		if old.Latest.State == "running" {
			old.Latest.State = "queued"
		}
		// Владельца снимка и ссылки на HTML сверяет verifyRows по operation_id и ключу.
		old.Latest.HTMLID = 0
		old.Current.JobID = 0
		if old.Current.ID != 0 {
			old.Current.Meta = old.Meta
		}
		for j := range old.History {
			old.History[j].JobID = 0
		}
		if !reflect.DeepEqual(old, current) {
			return fmt.Errorf("не совпадает карточка или история seq=%d", row.Seq)
		}
	}
	return nil
}

func mergedSubscriptions(old []store.LibrarySubscription, byID map[int64]store.LibrarySubscription) []store.LibrarySubscription {
	var out []store.LibrarySubscription
	for _, sub := range old {
		out = append(out, byID[sub.ID])
	}
	slices.SortFunc(out, func(a, b store.LibrarySubscription) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return slices.Compact(out)
}
