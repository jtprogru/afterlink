package postgres

import (
	"context"
	"errors"
	"io/fs"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/store"
)

// ArchiveStats excludes the installation marker. Only a complete walk returns counts.
type ArchiveStats struct {
	Objects, NotUploaded, Unreferenced int
	Bytes, UnreferencedBytes           int64
}

type reference struct {
	store.Artifact
	mime     string
	optional bool
}

// A reservation may precede its artifact row. Deduplicate identical descriptors,
// never conflicting ones. Confirmed uploads are required even before publication.
func references(ctx context.Context, conn *pgx.Conn) (map[string]reference, error) {
	// Сверка по ключу не выявляет перестановку ID внутри одной статьи.
	var broken bool
	err := conn.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM public.checked_snapshots
		WHERE verified_html_id IS NULL OR (md_id IS NULL AND checkpoint_id IS DISTINCT FROM id)
			OR md_id IS DISTINCT FROM verified_md_id
		UNION ALL
		SELECT FROM public.images i
		LEFT JOIN public.jobs j ON j.article_id=i.article_id AND j.operation_id=i.operation_id
		LEFT JOIN public.artifacts b ON b.id=i.img_id AND b.object_key=i.object_key
		WHERE j.html_key IS NULL OR b.archived_mime IS NOT NULL OR (i.img_id IS NOT NULL AND b.id IS NULL)
	)`).Scan(&broken)
	if err != nil {
		return nil, err
	}
	if broken {
		return nil, store.ErrConflict
	}
	rows, err := conn.Query(ctx, `SELECT b.article_id,b.kind,b.object_key,b.size,b.sha256,coalesce(b.html_origin,''),coalesce(i.mime,b.archived_mime,''),false
  FROM public.artifacts b LEFT JOIN public.images i ON i.img_id=b.id
  UNION ALL SELECT article_id,'html',html_key,html_size,html_sha256,html_origin,'',NOT html_confirmed FROM public.jobs WHERE html_key IS NOT NULL
  UNION ALL SELECT article_id,'md',md_key,md_size,md_sha256,'','',NOT md_confirmed FROM public.jobs WHERE md_key IS NOT NULL
  UNION ALL SELECT article_id,'img',object_key,size,sha256,'',mime,img_id IS NULL FROM public.images`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make(map[string]reference)
	for rows.Next() {
		var r reference
		if err := rows.Scan(&r.ArticleID, &r.Kind, &r.Key, &r.Size, &r.SHA256, &r.HTMLOrigin, &r.mime, &r.optional); err != nil {
			return nil, err
		}
		if r.Validate() != nil || (r.Kind == "img") != (r.mime != "") {
			return nil, store.ErrInvalid
		}
		if prior, ok := refs[r.Key]; ok && prior != r {
			return nil, store.ErrConflict
		}
		refs[r.Key] = r
	}
	return refs, rows.Err()
}

// WalkArchive is for a stopped installation. Do not retain a transaction while
// reading the bucket. A failed walk never declares any object unreferenced.
func (l *Library) WalkArchive(ctx context.Context, visit func(store.Artifact, []byte) error) (ArchiveStats, error) {
	if err := l.checkBinding(ctx); err != nil {
		return ArchiveStats{}, err
	}
	if l.deletion {
		var pending bool
		if err := l.conn.QueryRow(ctx, `SELECT EXISTS(SELECT FROM public.article_cleanup WHERE article_id IS NOT NULL)`).Scan(&pending); err != nil {
			return ArchiveStats{}, err
		}
		if pending {
			return ArchiveStats{}, store.ErrCleanupPending
		}
	}
	refs, err := references(ctx, l.conn)
	if err != nil {
		return ArchiveStats{}, err
	}
	var stats ArchiveStats
	var hasMarker bool
	err = l.objects.List(ctx, func(key string, size int64) error {
		if key == markerKey {
			hasMarker = true
			return nil
		}
		r, ok := refs[key]
		if !ok {
			stats.Unreferenced++
			stats.UnreferencedBytes += size
			return nil
		}
		if size != r.Size {
			return store.ErrInvalid
		}
		data, err := archive.ReadBlobVerified(ctx, l.objects, r.Artifact)
		if err != nil {
			return err
		}
		if r.mime != "" && http.DetectContentType(data) != r.mime {
			return store.ErrInvalid
		}
		if visit != nil {
			if err := visit(r.Artifact, data); err != nil {
				return err
			}
		}
		stats.Objects++
		stats.Bytes += size
		delete(refs, key)
		return nil
	})
	if err != nil {
		return ArchiveStats{}, err
	}
	if !hasMarker {
		return ArchiveStats{}, ErrBinding
	}
	for _, r := range refs {
		if !r.optional {
			return ArchiveStats{}, store.ErrNotFound
		}
		// Only an explicit NoSuchKey confirms that a reserved PUT never completed.
		_, err := archive.ReadBlobVerified(ctx, l.objects, r.Artifact)
		if err == nil {
			return ArchiveStats{}, store.ErrConflict
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return ArchiveStats{}, err
		}
		stats.NotUploaded++
	}
	if err := l.checkBinding(ctx); err != nil {
		return ArchiveStats{}, err
	}
	return stats, nil
}
