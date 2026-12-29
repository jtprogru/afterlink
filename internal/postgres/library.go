package postgres

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jtprogru/afterlink/internal/archive"
	"github.com/jtprogru/afterlink/internal/store"
)

//go:embed schema.sql
var baseSchema string

//go:embed outbox.sql
var outboxSchema string

//go:embed http.sql
var httpSchema string

//go:embed images.sql
var imagesSchema string

//go:embed schedule.sql
var scheduleSchema string

//go:embed feeds.sql
var feedsSchema string

//go:embed inbox.sql
var inboxSchema string

//go:embed reactions.sql
var reactionSchema string

// FeedOriginsSchema применяется и к новой библиотеке, и при восстановлении копии схемы 10.
//
//go:embed feed_origins.sql
var FeedOriginsSchema string

// SectionSchema разделяет ленты и подписки при переходе с версии 11.
//
//go:embed sections.sql
var SectionSchema string

var schema11 = baseSchema + outboxSchema + httpSchema + imagesSchema + scheduleSchema + feedsSchema + inboxSchema + reactionSchema + FeedOriginsSchema
var schema = schema11 + SectionSchema

const (
	SchemaVersion = 12
	markerKey     = "afterlink-library"
)

var (
	ErrBinding  = store.ErrBinding
	ErrDatabase = fmt.Errorf("PostgreSQL: %w", store.ErrDatabase)
	ErrBucket   = fmt.Errorf("RustFS: %w", store.ErrBucket)
)

// Objects is the private bucket selected at startup; never supplied by a request.
type Objects interface {
	Empty(context.Context) (bool, error)
	List(context.Context, func(string, int64) error) error
	PutIfAbsent(context.Context, string, []byte) error
	Open(context.Context, string) (io.ReadCloser, error)
}

type connection interface {
	Begin(context.Context) (pgx.Tx, error)
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Library pins one independent worker session to its installation. The caller owns conn.
type Library struct {
	conn      connection
	objects   Objects
	id        string
	deletion  bool // есть расширение удаления статей, независимо от прав текущего клиента
	reactions bool
	deleter   objectDeleter
	outboxNow *time.Time // nil uses PostgreSQL time

	indexRetries map[string]indexRetryWindow
}

func marker(id string) []byte { return []byte(fmt.Sprintf("afterlink:%d:%s\n", SchemaVersion, id)) }

// CheckUnused проверяет обе цели без записи.
func CheckUnused(ctx context.Context, conn *pgx.Conn, objects Objects) error {
	if err := checkEmpty(ctx, conn); err != nil {
		return err
	}
	empty, err := objects.Empty(ctx)
	if err != nil {
		return ErrBucket
	}
	if !empty {
		return errors.New("бакет RustFS не пуст")
	}
	return nil
}

// Init is explicit and requires an unused target. A failed initialization is never resumed automatically.
func Init(ctx context.Context, conn *pgx.Conn, objects Objects) error {
	return initialize(ctx, conn, objects, nil, nil)
}

// Import закрывает установку для Open до сверки файлов и пересборки поиска.
// Сбой оставляет занятую цель: повтор возможен только на новой паре.
func Import(ctx context.Context, conn *pgx.Conn, objects Objects, load func(pgx.Tx) error, verify func(*Library) error) error {
	if load == nil || verify == nil {
		return store.ErrInvalid
	}
	return initialize(ctx, conn, objects, load, verify)
}

func initialize(ctx context.Context, conn *pgx.Conn, objects Objects, load func(pgx.Tx) error, verify func(*Library) error) error {
	if err := CheckUnused(ctx, conn, objects); err != nil {
		return err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	id := fmt.Sprintf("%x", nonce)
	// Claim the bucket before the DDL. A crash here leaves a visible marker, not a usable empty DB.
	if err := objects.PutIfAbsent(ctx, markerKey, marker(id)); err != nil {
		return ErrBucket
	}
	l := Library{conn: conn, objects: objects, id: id}
	if err := l.checkMarker(ctx); err != nil {
		return err
	}
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, schema); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO public.library_meta(instance_id,schema_version,ready) VALUES ($1,$2,$3)`, id, SchemaVersion, load == nil); err != nil || load == nil {
			return err
		}
		return load(tx)
	})
	if err != nil || verify == nil {
		return err
	}
	return l.complete(ctx, verify)
}

func (l *Library) complete(ctx context.Context, verify func(*Library) error) error {
	if err := verify(l); err != nil {
		return err
	}
	return l.write(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE public.library_meta SET ready=true WHERE NOT ready`)
		if err == nil && tag.RowsAffected() != 1 {
			return store.ErrConflict
		}
		return err
	})
}

// Open never creates or repairs either side of the installation.
func Open(ctx context.Context, conn *pgx.Conn, objects Objects) (*Library, error) {
	l := &Library{conn: conn, objects: objects}
	var version int
	var ready bool
	if err := conn.QueryRow(ctx, `SELECT instance_id,schema_version,ready,to_regclass('public.article_cleanup') IS NOT NULL,
		EXISTS(SELECT FROM pg_catalog.pg_constraint WHERE conrelid=to_regclass('public.discoveries') AND conname='discovery_reaction_v1' AND convalidated)
		FROM public.library_meta WHERE singleton`).Scan(&l.id, &version, &ready, &l.deletion, &l.reactions); err != nil {
		return nil, cmp.Or(ctx.Err(), ErrDatabase)
	}
	if (version == 10 || version == 11) && ready {
		return nil, store.ErrUpgradeRequired
	}
	if version != SchemaVersion || !ready {
		return nil, ErrBinding
	}
	if err := l.checkMarker(ctx); err != nil {
		return nil, err
	}
	return l, nil
}

// Session binds another dedicated connection to the same installation, never a new library.
func (l *Library) Session(ctx context.Context, conn *pgx.Conn) (*Library, error) {
	if conn == nil || conn == l.conn {
		return nil, store.ErrInvalid
	}
	session := &Library{conn: conn, objects: l.objects, id: l.id, deletion: l.deletion, reactions: l.reactions}
	if err := session.checkBinding(ctx); err != nil {
		return nil, err
	}
	return session, nil
}

func (l *Library) checkBinding(ctx context.Context) error {
	var valid bool
	err := l.conn.QueryRow(ctx, `SELECT instance_id=$1 AND schema_version=$2 FROM public.library_meta WHERE singleton`, l.id, SchemaVersion).Scan(&valid)
	if err != nil {
		return cmp.Or(ctx.Err(), ErrDatabase)
	}
	if !valid {
		return ErrBinding
	}
	return l.checkMarker(ctx)
}

func (l *Library) checkMarker(ctx context.Context) error {
	return l.checkObjectMarker(ctx, l.objects)
}

func (l *Library) checkObjectMarker(ctx context.Context, b archive.BlobReader) error {
	r, err := b.Open(ctx, markerKey)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cmp.Or(ctx.Err(), ErrBinding)
		}
		return cmp.Or(ctx.Err(), ErrBucket)
	}
	want := marker(l.id)
	got, err := io.ReadAll(io.LimitReader(r, int64(len(want)+1)))
	if errors.Join(err, r.Close()) != nil {
		return cmp.Or(ctx.Err(), ErrBucket)
	}
	if !bytes.Equal(got, want) {
		return ErrBinding
	}
	return nil
}
