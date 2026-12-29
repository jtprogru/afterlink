package backup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jtprogru/afterlink/internal/postgres"
	"github.com/jtprogru/afterlink/internal/store"
)

var (
	errOffline = errors.New("проверьте доступ к PostgreSQL и остановите остальные процессы библиотеки")
	errDump    = errors.New("не удалось создать или прочитать дамп. Проверьте pg_dump, pg_restore и свободное место")
	errTarget  = errors.New("не подтверждена пустота PostgreSQL и RustFS. Нужна новая пустая пара")
	errRestore = errors.New("восстановление не подтверждено. Проверьте pg_restore и хранилища. Повторяйте на новой пустой паре")
	errInvalid = errors.New("комплект не прошёл проверку. Проверьте версию схемы, путь, права и целостность файлов")
)

func Diagnostic(err error) string {
	for _, safe := range []error{errOffline, errDump, errTarget, errRestore, errInvalid} {
		if errors.Is(err, safe) {
			return "Ошибка: " + safe.Error() + "."
		}
	}
	return "Копия не создана. Проверьте новый путь, права, свободное место и доступность архива."
}

// Настройки libpq формируем заново: без PGHOSTADDR, сервисов, прокси и ключей RustFS.
func pgTool(ctx context.Context, cfg *pgx.ConnConfig, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, append([]string{"--no-password"}, args...)...)
	// Не открывать /dev/null на запись в процессе с ограничениями sandbox.
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.Env = []string{"PGHOST=" + cfg.Host, "PGPORT=" + strconv.Itoa(int(cfg.Port)), "PGUSER=" + cfg.User, "PGPASSWORD=" + cfg.Password, "PGDATABASE=" + cfg.Database, "PGSSLMODE=disable", "PGGSSENCMODE=disable", "PGCONNECT_TIMEOUT=5", "LC_ALL=C"}
	return cmd
}

func (f *Files) captureDump(ctx context.Context, cfg *pgx.ConnConfig, run func(*exec.Cmd) error) (string, error) {
	sum := sha256.New()
	err := f.Write("postgres.dump", func(w io.Writer) error {
		cmd := pgTool(ctx, cfg, "pg_dump", "--format=custom", "--exclude-table-data=public.search_documents", "--exclude-table-data=public.search_parts", "--dbname="+cfg.Database)
		cmd.Stdout = io.MultiWriter(w, sum)
		return run(cmd)
	})
	if err != nil {
		return "", errDump
	}
	dump, err := f.Read("postgres.dump")
	if err != nil {
		return "", errDump
	}
	check := pgTool(ctx, cfg, "pg_restore", "--format=custom", "--file=-", "--no-owner", "--no-acl")
	check.Stdin = dump
	if err := errors.Join(run(check), dump.Close()); err != nil {
		return "", errDump
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

func restoreDump(ctx context.Context, cfg *pgx.ConnConfig, dump io.Reader, run func(*exec.Cmd) error) error {
	cmd := pgTool(ctx, cfg, "pg_restore", "--format=custom", "--exit-on-error", "--no-owner", "--no-acl", "--single-transaction", "--dbname="+cfg.Database)
	cmd.Stdin = dump
	if err := run(cmd); err != nil {
		return errRestore
	}
	return nil
}

func offline(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, errOffline
	}
	if err := postgres.LockOffline(ctx, c); err != nil {
		_ = c.Close(ctx)
		return nil, errOffline
	}
	return c, nil
}

func exports(ctx context.Context, l *postgres.Library, articles, feeds io.Writer) error {
	if _, err := l.ExportArticles(ctx, articles); err != nil {
		return err
	}
	_, _, err := l.ExportFeeds(ctx, feeds, "")
	return err
}

func Capture(ctx context.Context, dir, build string, cfg *pgx.ConnConfig, b postgres.Objects) (Manifest, error) {
	c, err := offline(ctx, cfg)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = c.Close(ctx) }()
	l, err := postgres.Open(ctx, c, b)
	if err != nil {
		return Manifest{}, err
	}
	m := Manifest{Created: time.Now().UTC(), Schema: postgres.SchemaVersion, Build: build}
	err = Create(ctx, dir, func(f *Files) (Manifest, error) {
		m.Library, m.Snapshots, m.Unfinished, err = l.BackupState(ctx)
		if err != nil {
			return Manifest{}, err
		}
		// Сравниваем контрольные суммы записанного потока с повторным чтением файлов.
		m.DumpSHA256, err = f.captureDump(ctx, cfg, (*exec.Cmd).Run)
		if err != nil {
			return Manifest{}, err
		}
		articlesSum, feedsSum := sha256.New(), sha256.New()
		err = f.Write("articles.txt", func(articles io.Writer) error {
			return f.Write("feeds.json", func(feeds io.Writer) error {
				return exports(ctx, l, io.MultiWriter(articles, articlesSum), io.MultiWriter(feeds, feedsSum))
			})
		})
		if err != nil {
			return Manifest{}, err
		}
		m.ArticlesSHA256 = fmt.Sprintf("%x", articlesSum.Sum(nil))
		m.FeedsSHA256 = fmt.Sprintf("%x", feedsSum.Sum(nil))
		m.Stats, err = l.WalkArchive(ctx, func(a store.Artifact, data []byte) error {
			if err := f.SaveObject(a, data); err != nil {
				return err
			}
			m.Objects = append(m.Objects, a)
			return nil
		})
		if err != nil {
			return Manifest{}, err
		}
		return m, l.Health(ctx)
	})
	return m, err
}

type Timing struct{ Archive, Index time.Duration }

func Restore(ctx context.Context, dir string, cfg *pgx.ConnConfig, b postgres.Objects) (Manifest, Timing, error) {
	return restore(ctx, dir, cfg, b, currentSchema)
}

// Upgrade возвращает манифест исходной копии. Меняется только новая пара.
func Upgrade(ctx context.Context, dir string, cfg *pgx.ConnConfig, b postgres.Objects) (Manifest, Timing, error) {
	if postgres.SchemaVersion != 12 {
		return Manifest{}, Timing{}, errRestore
	}
	return restore(ctx, dir, cfg, b, legacySchema)
}

func restore(ctx context.Context, dir string, cfg *pgx.ConnConfig, b postgres.Objects, acceptSchema func(int) bool) (Manifest, Timing, error) {
	start := time.Now()
	f, err := Open(dir)
	if err != nil {
		return Manifest{}, Timing{}, errInvalid
	}
	defer func() { _ = f.Close() }()
	m, err := f.verify(ctx, acceptSchema)
	if err != nil {
		return Manifest{}, Timing{}, errInvalid
	}
	timing, err := f.restore(ctx, m, cfg, b, start)
	return m, timing, err
}

func (f *Files) restore(ctx context.Context, m Manifest, cfg *pgx.ConnConfig, b postgres.Objects, start time.Time) (Timing, error) {
	var timing Timing
	// Сверяем именно тот дескриптор, который попадёт в pg_restore, до записи в БД.
	dump, err := f.Read("postgres.dump")
	if err != nil {
		return timing, errRestore
	}
	defer func() { _ = dump.Close() }()
	h := sha256.New()
	if _, err = io.Copy(h, contextReader{ctx, dump}); err != nil || fmt.Sprintf("%x", h.Sum(nil)) != m.DumpSHA256 {
		return timing, errRestore
	}
	if _, err = dump.Seek(0, io.SeekStart); err != nil {
		return timing, errRestore
	}
	c, err := offline(ctx, cfg)
	if err != nil {
		return timing, err
	}
	defer func() { _ = c.Close(ctx) }()
	if err = postgres.CheckUnused(ctx, c, b); err != nil {
		return timing, errTarget
	}
	if err := restoreDump(ctx, cfg, dump, (*exec.Cmd).Run); err != nil {
		return timing, err
	}
	if m.Schema != postgres.SchemaVersion {
		err = pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error { return upgradeSchema(ctx, tx, m) })
		if err != nil {
			return timing, errRestore
		}
	}
	opened, err := postgres.RestoreCold(ctx, c, b, m.Library, m.Objects, f, func(l *postgres.Library) error {
		id, versions, jobs, err := l.BackupState(ctx)
		if err != nil || id != m.Library || versions != m.Snapshots || jobs != m.Unfinished {
			return store.ErrConflict
		}
		articles, feeds := sha256.New(), sha256.New()
		if err := exports(ctx, l, articles, feeds); err != nil {
			return err
		}
		if fmt.Sprintf("%x", articles.Sum(nil)) != m.ArticlesSHA256 || fmt.Sprintf("%x", feeds.Sum(nil)) != m.FeedsSHA256 {
			return store.ErrConflict
		}
		var objects []store.Artifact
		stats, err := l.WalkArchive(ctx, func(a store.Artifact, _ []byte) error { objects = append(objects, a); return nil })
		if err != nil || stats != m.Stats || !slices.Equal(objects, m.Objects) {
			return store.ErrConflict
		}
		return nil
	})
	if !opened.IsZero() {
		timing = Timing{Archive: opened.Sub(start), Index: time.Since(opened)}
	}
	if err != nil {
		return timing, errRestore
	}
	return timing, nil
}

// Сверяем версию и установку в самом дампе до первого PUT в RustFS.
func upgradeSchema(ctx context.Context, tx pgx.Tx, m Manifest) error {
	if !legacySchema(m.Schema) {
		return postgres.ErrBinding
	}
	step := func(from int, ddl string) error {
		tag, err := tx.Exec(ctx, `UPDATE public.library_meta SET schema_version=$1
			WHERE singleton AND ready AND instance_id=$2 AND schema_version=$3`, from+1, m.Library, from)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return postgres.ErrBinding
		}
		_, err = tx.Exec(ctx, ddl)
		return err
	}
	if m.Schema == 10 {
		if err := step(10, postgres.FeedOriginsSchema); err != nil {
			return err
		}
	}
	return step(11, postgres.SectionSchema)
}
