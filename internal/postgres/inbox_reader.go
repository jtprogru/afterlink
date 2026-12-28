package postgres

import (
	"context"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/store"
)

// Имя не уникально. После отписки остаются и ID, и безопасный хост.
const feedName = `coalesce(nullif(f.name,''),f.host) COLLATE "C"`
const feedOrder = feedName + `,f.subscription_id`
const feedFields = `'ID',f.subscription_id,'Name',` + feedName
const originList = `jsonb_agg(jsonb_build_object(` + feedFields + `) ORDER BY ` + feedOrder + `)
	FROM public.discoveries d JOIN public.discovery_origins o USING(discovery_id)
	JOIN public.subscription_labels f USING(subscription_id) `
const articleSubscriptions = `(SELECT ` + originList + `WHERE d.article_id=a.id)`

func subscriptions(ctx context.Context, tx interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]store.LibrarySubscription, error) {
	rows, err := tx.Query(ctx, `SELECT f.subscription_id,`+feedName+` FROM public.subscription_labels f ORDER BY `+feedOrder)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[store.LibrarySubscription])
}

func (l *Library) Inbox(ctx context.Context, filter store.InboxFilter) (store.InboxPage, error) {
	var page store.InboxPage
	where := map[string]string{
		"all":     "true",
		"new":     "d.article_id IS NULL AND d.decision='new'",
		"skipped": "d.article_id IS NULL AND d.decision='skipped'",
		"saved":   "d.article_id IS NOT NULL",
	}[filter.State]
	order := map[string]string{
		"seen":      "d.first_seen_at DESC",
		"published": "d.published_at::timestamptz DESC NULLS LAST",
		"source":    `(origins.feeds->0->>'Name') COLLATE "C",(origins.feeds->0->>'ID')::bigint`,
	}[filter.Sort]
	size := filter.PageSize()
	if where == "" || order == "" || filter.Page < 1 || size == 0 {
		return page, store.ErrInvalid
	}
	reaction := `''::text`
	page.Reactions = l.reactions
	if l.reactions {
		reaction = `coalesce(d.reaction,'')`
	}
	if filter.Reaction != "" && (!l.reactions || !store.ValidReaction(filter.Reaction)) {
		return page, store.ErrInvalid
	}
	err := l.readSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		page.Subscriptions, err = subscriptions(ctx, tx)
		if err != nil {
			return err
		}
		// Одна дополнительная строка для More. При фильтрации Unicode в Go заранее ограничить выдачу нельзя.
		var limit any
		if filter.Query == "" && filter.Page <= (math.MaxInt-1)/size {
			limit = filter.Page*size + 1
		}
		rows, err := tx.Query(ctx, `SELECT d.discovery_id,d.url,d.title,d.author,coalesce(d.published_at,''),
			d.first_seen_at,d.last_seen_at,d.decision,coalesce(d.article_id,''),d.identity,
			a.current_snapshot_id IS NOT NULL AND NOT a.needs_check,coalesce(origins.feeds,'[]'::jsonb),d.origin_removed,`+reaction+`
			FROM public.discoveries d LEFT JOIN public.articles a ON a.id=d.article_id
			LEFT JOIN LATERAL (SELECT jsonb_agg(jsonb_build_object(`+feedFields+`,
				'FirstSeen',o.first_seen_at,'LastSeen',o.last_seen_at) ORDER BY `+feedOrder+`) AS feeds
				FROM public.discovery_origins o JOIN public.subscription_labels f USING(subscription_id)
				WHERE o.discovery_id=d.discovery_id) origins ON true
			WHERE (origins.feeds IS NOT NULL OR d.origin_removed) AND `+where+` AND ($3::text='' OR `+reaction+`=coalesce(nullif($3,'none'),''))
			AND ($1::bigint=0 OR EXISTS (SELECT FROM public.discovery_origins o
				WHERE o.discovery_id=d.discovery_id AND o.subscription_id=$1))
			ORDER BY `+order+`,d.discovery_id DESC LIMIT $2`, filter.SubscriptionID, limit, filter.Reaction)
		if err != nil {
			return err
		}
		defer rows.Close()
		// Как в SQLite, сравниваем Unicode в Go и оставляем последнюю страницу при устаревшем номере.
		q := strings.ToLower(filter.Query)
		page.Page = 1
		for rows.Next() {
			var d store.Discovery
			var identity string
			if err := rows.Scan(&d.ID, &d.URL, &d.Title, &d.Author, &d.PublishedAt, &d.FirstSeen, &d.LastSeen, &d.Decision, &d.ArticleID, &identity, &d.Local, &d.Feeds, &d.OriginRemoved, &d.Reaction); err != nil {
				return err
			}
			if q != "" && !strings.Contains(strings.ToLower(d.Title), q) && !strings.Contains(strings.ToLower(d.Author), q) {
				continue
			}
			if len(page.Items) == size {
				if page.Page == filter.Page {
					page.More = true
					rows.Close()
					break
				}
				page.Items = page.Items[:0]
				page.Page++
			}
			d.Supported = d.SupportsIdentity(identity)
			page.Items = append(page.Items, d)
		}
		return rows.Err()
	})
	return page, err
}
