package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

// После отключения удаления в библиотеке всё ещё могут быть добавленные заново ссылки.
func (l *Library) RequiresArticleSeq() bool { return l.deletion }

// Внутренние вызовы без формы не передают seq. Для формы сверяем его под той же блокировкой, что и запись.
func (l *Library) writeCard(ctx context.Context, id source.ArticleID, seq []int64, write func(pgx.Tx) error) error {
	if len(seq) == 0 {
		return l.write(ctx, write)
	}
	if len(seq) != 1 || seq[0] <= 0 {
		return store.ErrInvalid
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		var current bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.articles WHERE id=$1 AND seq=$2)`, id, seq[0]).Scan(&current); err != nil {
			return err
		}
		if !current {
			return store.ErrConflict
		}
		return write(tx)
	})
}

func (l *Library) QueueArticle(ctx context.Context, id source.ArticleID, mode string, failed, expected int64, seq ...int64) error {
	switch mode {
	case "process", "refresh", "images", "retry":
	default:
		return store.ErrInvalid
	}
	if _, err := source.ParseArticleID(string(id)); err != nil || expected < 0 || failed < 0 || (mode == "retry") != (failed != 0) {
		return store.ErrInvalid
	}
	return l.writeCard(ctx, id, seq, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO public.jobs(operation_id,article_id,expected_snapshot_id,html_origin,retry_of,images_only,rebuild,html_source)
			SELECT gen_random_uuid()::text,a.id,a.current_snapshot_id,'auto',f.job_no,coalesce(f.images_only,$3::text='images'),coalesce(f.rebuild,false),
			CASE WHEN $3 IN ('process','retry') THEN `+jobHTMLSource+` END
			`+jobCandidates+`
			LEFT JOIN public.jobs f ON $3='retry' AND f.job_no=$4 AND f.job_no=`+retryID+`
			WHERE a.id=$1 AND a.current_snapshot_id IS NOT DISTINCT FROM nullif($2::bigint,0)
			AND CASE $3 WHEN 'process' THEN s.md_id IS NULL AND NOT (`+jobCheck+`) AND `+retryID+`=0
				WHEN 'refresh' THEN true WHEN 'images' THEN h.id IS NOT NULL WHEN 'retry' THEN f.job_no IS NOT NULL END
			ON CONFLICT (article_id) WHERE finished_at IS NULL DO NOTHING`, id, expected, mode, failed)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}
