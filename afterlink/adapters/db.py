import argparse
import shutil
import sqlite3
import sys
from collections.abc import Generator
from contextlib import closing, contextmanager
from pathlib import Path
from tempfile import TemporaryDirectory

from ..config import data_dir
from ..ports import Busy, Conflict, StorageError


@contextmanager
def _transaction(root: Path, mode: str) -> Generator[sqlite3.Connection]:
    uri = (root / "db.sqlite3").absolute().as_uri() + f"?mode={mode}"
    try:
        with closing(sqlite3.connect(uri, uri=True, timeout=1, autocommit=True)) as conn:
            conn.row_factory = sqlite3.Row
            conn.execute("PRAGMA foreign_keys = ON")
            conn.execute("BEGIN" if mode == "ro" else "BEGIN IMMEDIATE")
            yield conn
            conn.execute("COMMIT")
    except sqlite3.IntegrityError as exc:
        raise Conflict("Нарушена целостность данных каталога") from exc
    except sqlite3.Error as exc:
        if getattr(exc, "sqlite_errorcode", 0) & 255 in (
            sqlite3.SQLITE_BUSY,
            sqlite3.SQLITE_LOCKED,
        ):
            raise Busy("База занята, повторите позже") from exc
        raise StorageError(
            "Ошибка базы каталога. Проверьте доступ и схему: make afterlink-migrate"
        ) from exc


@contextmanager
def connect(root: Path, *, write: bool = False) -> Generator[sqlite3.Connection]:
    with _transaction(root, "rw" if write else "ro") as conn:
        yield conn


ARTICLES = """
CREATE TABLE articles (
    id INTEGER PRIMARY KEY CHECK(id > 0),
    seq INTEGER UNIQUE NOT NULL,
    display_batch INTEGER NOT NULL DEFAULT 0,
    url TEXT NOT NULL,
    title TEXT,
    author TEXT,
    published_at TEXT,
    hubs TEXT,
    page INTEGER,
    source TEXT NOT NULL,
    created_at REAL NOT NULL,
    updated_at REAL NOT NULL,
    status TEXT NOT NULL DEFAULT 'waiting' CHECK(status IN ('waiting','html','saved','check')),
    html TEXT,
    md TEXT,
    error TEXT
);
CREATE INDEX display_order ON articles(display_batch DESC, seq);
"""
PUBLICATIONS = """
ALTER TABLE articles ADD COLUMN labels TEXT;
ALTER TABLE articles ADD COLUMN complexity TEXT;
ALTER TABLE articles ADD COLUMN modified_at REAL;
ALTER TABLE articles ADD COLUMN checked_at REAL;
ALTER TABLE articles ADD COLUMN unavailable_since REAL;
ALTER TABLE articles ADD COLUMN check_error TEXT;
"""
HTML_ORIGINS = """
ALTER TABLE articles ADD COLUMN html_origin TEXT CHECK(html_origin IN ('auto','manual','legacy'));
ALTER TABLE jobs ADD COLUMN html_origin TEXT CHECK(html_origin IN ('auto','manual','legacy'));
ALTER TABLE archive_versions ADD COLUMN html_origin TEXT
    CHECK(html_origin IN ('auto','manual','legacy'));
ALTER TABLE jobs ADD COLUMN source_failure INTEGER NOT NULL DEFAULT 0
    CHECK(source_failure IN (0,1));
"""
VERSION = 4


def _queue_schema() -> str:
    from . import batches, jobs

    return batches.SCHEMA + jobs.SCHEMA


def _schema(conn: sqlite3.Connection) -> dict[str, str]:
    return dict(conn.execute("SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL"))


def _version(conn: sqlite3.Connection) -> int:
    version = int(conn.execute("PRAGMA user_version").fetchone()[0])
    with closing(sqlite3.connect(":memory:")) as reference:
        if version >= 1:
            reference.executescript(ARTICLES)
        if version >= 2:
            reference.executescript(_queue_schema())
        if version >= 3:
            reference.executescript(PUBLICATIONS)
        if version >= 4:
            reference.executescript(HTML_ORIGINS)
        if not 0 <= version <= VERSION or _schema(conn) != _schema(reference):
            raise StorageError(
                f"Неизвестная схема (версия {version}). Проверьте make afterlink-migrate"
            )
    return version


def _backup(root: Path, version: int) -> Path:
    from .catalog import read_article
    from .files import Files

    backups = root / "backups"
    target, source = root / "target", root / "source.json"
    if any(path.is_symlink() for path in (backups, target, source)):
        raise StorageError("Символические ссылки в резервной копии запрещены")
    backups.mkdir(exist_ok=True)
    with TemporaryDirectory(dir=backups) as tmp:
        stage = Path(tmp)
        with connect(root) as src, closing(sqlite3.connect(stage / "db.sqlite3")) as dest:
            src.backup(dest)
            if (
                dest.execute("PRAGMA integrity_check").fetchone()[0] != "ok"
                or _version(dest) != version
            ):
                raise StorageError("Не удалось проверить резервную копию БД")
        if target.exists():
            shutil.copytree(target, stage / "target", symlinks=True)
            if any(path.is_symlink() for path in (stage / "target").rglob("*")):
                raise StorageError("Символические ссылки в резервной копии запрещены")
        if source.exists():
            shutil.copyfile(source, stage / "source.json")
        files = Files(stage)
        with connect(stage) as copy:
            for row in copy.execute("SELECT * FROM articles"):
                article = read_article(row)
                if row["html"] is not None and article.html is None:
                    raise StorageError(f"Ошибка в данных HTML статьи №{article.record.id}")
                for artifact in (article.html, article.md):
                    if artifact and (
                        not isinstance(artifact.key, str) or files.inspect(artifact.key) != artifact
                    ):
                        raise StorageError(f"Повреждён файл статьи №{article.record.id}")
        return stage.rename(backups / f"v{version}-{stage.name}")


def initialize(root: Path, *, create: bool = True) -> None:
    _prepare(root, create=create, migrate=False)


def _has_database(root: Path) -> bool:
    try:
        try:
            size = (root / "db.sqlite3").stat().st_size
        except FileNotFoundError:
            if any(root.iterdir()):
                raise StorageError(
                    "Каталог данных не пуст, но db.sqlite3 не найден. "
                    "Проверьте путь и полноту копии библиотеки"
                ) from None
            return False
    except FileNotFoundError:
        return False
    except OSError as exc:
        raise StorageError("Не удалось проверить каталог данных") from exc
    if not size:
        raise StorageError("Файл db.sqlite3 пуст. Проверьте путь и полноту копии библиотеки")
    return True


def _prepare(root: Path, *, create: bool, migrate: bool) -> None:
    try:
        exists = _has_database(root)
        if create and not exists:
            root.mkdir(exist_ok=True, parents=True)
        mode = ("rw" if exists else "rwc") if create else "ro"
        with _transaction(root, mode) as conn:
            version = _version(conn)
            if version == VERSION:
                return
            if not create or (version and not migrate):
                raise StorageError(f"Схема версии {version}. Выполните make afterlink-migrate")
            if version:
                print(f"Резервная копия: {_backup(root, version)}")
            if version == 0:
                conn.executescript(ARTICLES)
            if version < 2:
                conn.executescript(_queue_schema())
            if version < 3:
                conn.executescript(PUBLICATIONS)
                if version:
                    from .catalog import backfill_publications
                    from .files import Files

                    backfill_publications(conn, Files(root))
            conn.executescript(HTML_ORIGINS)
            if version:
                from .backfill import backfill_html_origins

                summary = backfill_html_origins(conn)
            conn.execute(f"PRAGMA user_version = {VERSION}")
        if version:
            print(summary)
    except OSError as exc:
        raise StorageError("Ошибка доступа к каталогу. Проверьте make afterlink-migrate") from exc


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=("status", "migrate"))
    args = parser.parse_args()
    try:
        root = data_dir()
        if args.command == "migrate":
            _prepare(root, create=True, migrate=True)
        version = 0
        if _has_database(root):
            with connect(root) as conn:
                version = _version(conn)
        step = "обновлений нет"
        if version != VERSION:
            metadata = "метаданные статей, " if version < 3 else ""
            step = f"{version} → {VERSION}: {metadata}происхождение HTML"
        print(f"Версия схемы: {version}; {step}")
    except StorageError as exc:
        sys.exit(str(exc))


if __name__ == "__main__":
    main()
