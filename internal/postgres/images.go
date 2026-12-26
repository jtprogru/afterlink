package postgres

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/source"
	"github.com/jtprogru/afterlink/internal/store"
)

var imageHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

type imageReservation struct {
	store.Artifact
	operation, mime string
}

// A refill owns the lease, but shares reservations and limits with the snapshot's publication.
func jobImage(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, j Job, hash string) (imageReservation, error) {
	var i imageReservation
	var current bool
	err := q.QueryRow(ctx, `SELECT j.article_id,coalesce(owner.html_source,owner.operation_id),
		(j.html_key IS NOT NULL OR j.html_source IS NOT NULL OR s.id IS NOT NULL) AND j.expected_snapshot_id IS NOT DISTINCT FROM a.current_snapshot_id,
		coalesce(i.img_id,0),coalesce(i.object_key,''),coalesce(i.size,0),coalesce(i.sha256,''),coalesce(i.mime,'')
		FROM public.jobs j JOIN public.articles a ON a.id=j.article_id
		LEFT JOIN public.snapshots s ON j.images_only AND s.article_id=j.article_id AND s.id=j.expected_snapshot_id
		JOIN public.jobs owner ON owner.operation_id=coalesce(s.operation_id,j.operation_id)
		LEFT JOIN public.images i ON i.operation_id=coalesce(owner.html_source,owner.operation_id) AND i.url_hash=$3
		WHERE j.operation_id=$1 AND j.token=$2 AND j.lease_until>clock_timestamp()`, j.Operation, j.Token, hash).
		Scan(&i.ArticleID, &i.operation, &current, &i.ID, &i.Key, &i.Size, &i.SHA256, &i.mime)
	if errors.Is(err, pgx.ErrNoRows) {
		return imageReservation{}, store.ErrLease
	}
	if err != nil {
		return imageReservation{}, err
	}
	if !current {
		return imageReservation{}, store.ErrConflict
	}
	i.Kind = "img"
	return i, nil
}

// SaveImage reserves the URL's immutable bytes and budget before the first PUT.
func (l *Library) SaveImage(ctx context.Context, j Job, hash string, data []byte, mime string) error {
	if !imageHash.MatchString(hash) || len(data) > 8<<20 || http.DetectContentType(data) != mime {
		return store.ErrInvalid
	}
	var i imageReservation
	err := l.write(ctx, func(tx pgx.Tx) error {
		var err error
		i, err = jobImage(ctx, tx, j, hash)
		if err != nil {
			return err
		}
		if i.Key != "" {
			if i.mime != mime || !archive.Matches(i.Artifact, data) {
				if i.ID == 0 {
					return store.ErrImageChanged
				}
				return store.ErrConflict
			}
			return nil
		}
		i.Artifact, err = archive.Describe(i.ArticleID, "img", "", data)
		if err != nil {
			return err
		}
		i.mime = mime
		tag, err := tx.Exec(ctx, `INSERT INTO public.images(article_id,operation_id,url_hash,object_key,size,sha256,mime)
			SELECT $1,$2,$3,$4,$5::bigint,$6,$7 FROM public.images WHERE operation_id=$2
			HAVING count(*)<100 AND coalesce(sum(size),0)+$5::bigint<=67108864`, i.ArticleID, i.operation, hash, i.Key, i.Size, i.SHA256, mime)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrInvalid
		}
		return err
	})
	if err != nil {
		return err
	}
	if err := l.storeObject(ctx, i.Artifact, data); err != nil {
		return err
	}
	return l.confirmImage(ctx, j, hash, i)
}

// Only a verified object can become visible, including through an existing HTML checkpoint.
func (l *Library) confirmImage(ctx context.Context, j Job, hash string, i imageReservation) error {
	if i.ID != 0 {
		return nil
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		current, err := jobImage(ctx, tx, j, hash)
		if err != nil {
			return err
		}
		i.ID = current.ID
		if current != i {
			return store.ErrConflict
		}
		if current.ID != 0 {
			return nil
		}
		if err := insertArtifact(ctx, tx, &i.Artifact); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE public.images SET img_id=$3 WHERE operation_id=$1 AND url_hash=$2`, i.operation, hash, i.ID)
		return err
	})
}

// CachedImage can finish a PUT whose verification or acknowledgement was interrupted.
func (l *Library) CachedImage(ctx context.Context, j Job, hash string) (int64, error) {
	if !imageHash.MatchString(hash) {
		return 0, store.ErrInvalid
	}
	if err := l.checkBinding(ctx); err != nil {
		return 0, err
	}
	i, err := jobImage(ctx, l.conn, j, hash)
	if err != nil || i.Key == "" {
		return 0, err
	}
	if _, err := l.readImage(ctx, i); err != nil {
		if i.ID == 0 && errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	if err := l.confirmImage(ctx, j, hash, i); err != nil {
		return 0, err
	}
	return i.Size, nil
}

func (l *Library) readImage(ctx context.Context, i imageReservation) ([]byte, error) {
	data, err := archive.ReadBlobVerified(ctx, l.objects, i.Artifact)
	if err != nil {
		return nil, err
	}
	if http.DetectContentType(data) != i.mime {
		return nil, store.ErrInvalid
	}
	return data, nil
}

// ReadImage resolves the URL hash only within the requested article and snapshot.
func (l *Library) ReadImage(ctx context.Context, id source.ArticleID, version int64, hash string) ([]byte, string, error) {
	if version <= 0 || !imageHash.MatchString(hash) {
		return nil, "", store.ErrInvalid
	}
	if err := l.checkBinding(ctx); err != nil {
		return nil, "", err
	}
	i := imageReservation{Artifact: store.Artifact{ArticleID: id, Kind: "img"}}
	err := l.conn.QueryRow(ctx, `SELECT b.id,b.object_key,b.size,b.sha256,i.mime FROM public.checked_snapshots s
		JOIN public.jobs owner ON owner.operation_id=s.operation_id
		JOIN public.images i ON i.article_id=s.article_id AND i.operation_id=coalesce(owner.html_source,owner.operation_id) AND i.url_hash=$3
		JOIN public.artifacts b ON b.article_id=s.article_id AND b.id=i.img_id AND b.kind='img'
		AND b.object_key=i.object_key AND b.size=i.size AND b.sha256=i.sha256
		WHERE s.article_id=$1 AND s.id=$2 AND s.verified_html_id IS NOT NULL`, id, version, hash).Scan(&i.ID, &i.Key, &i.Size, &i.SHA256, &i.mime)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", store.ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	data, err := l.readImage(ctx, i)
	if err != nil {
		return nil, "", err
	}
	return data, i.mime, nil
}
