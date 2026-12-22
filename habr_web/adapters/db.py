import argparse
import os
import shutil
import sqlite3
import sys
from collections.abc import Generator
from contextlib import closing, contextmanager
from pathlib import Path
from tempfile import TemporaryDirectory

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
            "Ошибка базы каталога. Проверьте доступ и схему: make habr-migrate"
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
VERSION = 2


def _queue_schema() -> str:
    from . import batches, jobs

    return batches.SCHEMA + jobs.SCHEMA


def _schema(conn: sqlite3.Connection) -> dict[str, str]:
    return dict(conn.execute("SELECT name, sql FROM sqlite_master WHERE sql IS NOT NULL"))


def _version(conn: sqlite3.Connection) -> int:
    version = int(conn.execute("PRAGMA user_version").fetchone()[0])
    with closing(sqlite3.connect(":memory:")) as reference:
        if version in (1, VERSION):
            reference.executescript(ARTICLES)
        if version == VERSION:
            reference.executescript(_queue_schema())
        if version not in (0, 1, VERSION) or _schema(conn) != _schema(reference):
            raise StorageError(f"Неизвестная схема (версия {version}). Проверьте make habr-migrate")
    return version


def _backup(root: Path) -> Path:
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
            if dest.execute("PRAGMA integrity_check").fetchone()[0] != "ok" or _version(dest) != 1:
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
                for artifact in (article.html, article.md):
                    if artifact and files.inspect(artifact.key) != artifact:
                        raise StorageError(f"Повреждён файл статьи №{article.record.id}")
        return stage.rename(backups / f"v1-{stage.name}")


def initialize(root: Path, *, create: bool = True) -> None:
    _prepare(root, create=create, migrate=False)


def _prepare(root: Path, *, create: bool, migrate: bool) -> None:
    try:
        if create:
            root.mkdir(exist_ok=True, parents=True)
        with _transaction(root, "rwc" if create else "ro") as conn:
            version = _version(conn)
            if version == 0 and create or version == 1 and migrate:
                if version == 1:
                    print(f"Резервная копия: {_backup(root)}")
                initial = ARTICLES if version == 0 else ""
                conn.executescript(initial + _queue_schema() + f"PRAGMA user_version = {VERSION};")
            elif version != VERSION:
                raise StorageError(f"Схема версии {version}. Выполните make habr-migrate")
    except OSError as exc:
        raise StorageError("Ошибка доступа к каталогу. Проверьте make habr-migrate") from exc


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=("status", "migrate"))
    root = Path(os.environ.get("HABR_DATA_DIR", "data/habr_web"))
    args = parser.parse_args()
    try:
        if args.command == "migrate":
            _prepare(root, create=True, migrate=True)
        version = 0
        if (root / "db.sqlite3").exists():
            with connect(root) as conn:
                version = _version(conn)
        step = (
            "обновлений нет" if version == VERSION else f"{version} → {VERSION}: каталог и очередь"
        )
        print(f"Версия схемы: {version}; {step}")
    except StorageError as exc:
        sys.exit(str(exc))


if __name__ == "__main__":
    main()
