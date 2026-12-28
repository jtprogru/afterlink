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

// RestoreArchive checks a cold copy against the already restored, offline database.
// This never mutates the database. The marker is the last PUT: a failed partial
// restore cannot be opened, and must be repeated in a fresh bucket.
func RestoreArchive(ctx context.Context, conn *pgx.Conn, target Objects, id string, manifest []store.Artifact, files archive.BlobReader) error {
	var valid bool
	if err := conn.QueryRow(ctx, `SELECT instance_id=$1 AND schema_version=$2 FROM public.library_meta WHERE singleton`, id, SchemaVersion).Scan(&valid); err != nil {
		return ErrDatabase
	}
	if !valid {
		return ErrBinding
	}
	empty, err := target.Empty(ctx)
	if err != nil {
		return ErrBucket
	}
	if !empty {
		return store.ErrConflict
	}
	// Без происхождения остаются только явно отвязанные находки. Адрес нужен даже подписке на паузе.
	var conflict bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT FROM public.discoveries d
		WHERE d.origin_removed = EXISTS (SELECT FROM public.discovery_origins o WHERE o.discovery_id=d.discovery_id))
		OR EXISTS (SELECT FROM public.feeds f WHERE NOT EXISTS (SELECT FROM public.subscriptions s WHERE s.feed_id=f.feed_id)
			OR (f.url IS NOT NULL) <> EXISTS (SELECT FROM public.subscriptions s WHERE s.feed_id=f.feed_id AND s.state!='retired'))`).Scan(&conflict); err != nil {
		return ErrDatabase
	}
	if conflict {
		return store.ErrConflict
	}
	refs, err := references(ctx, conn)
	if err != nil {
		return err
	}
	for _, a := range manifest {
		r, ok := refs[a.Key]
		if !ok || r.Artifact != a {
			return store.ErrConflict
		}
		data, err := archive.ReadBlobVerified(ctx, files, a)
		if err != nil {
			return err
		}
		if r.mime != "" && http.DetectContentType(data) != r.mime {
			return store.ErrInvalid
		}
		delete(refs, a.Key)
	}
	for _, r := range refs {
		if !r.optional {
			return store.ErrNotFound
		}
	}
	for _, a := range manifest {
		data, err := archive.ReadBlobVerified(ctx, files, a)
		if err != nil {
			return err
		}
		// До последнего PUT маркера быть не должно, даже если цель сменили во время копирования.
		if r, err := target.Open(ctx, markerKey); err == nil {
			_ = r.Close()
			return ErrBinding
		} else if !errors.Is(err, fs.ErrNotExist) {
			return ErrBucket
		}
		if err := putVerified(ctx, target, a, data); err != nil {
			return err
		}
	}
	return target.PutIfAbsent(ctx, markerKey, marker(id))
}
