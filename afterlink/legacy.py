"""One-way import of a stopped bookmark archive."""

import argparse
import hashlib
import os
import shutil
import sqlite3
import tempfile
from collections import Counter
from collections.abc import Iterator
from contextlib import closing
from dataclasses import dataclass, replace
from pathlib import Path

from .adapters import db
from .adapters.catalog import Catalog, backfill_publications
from .adapters.files import Files
from .catalog import parse_url, plan_merge
from .config import data_dir
from .imports import MAX_BYTES, parse_snapshot
from .ports import Artifact, ArtifactStore, CatalogStore, Record, StorageError


@dataclass(frozen=True)
class Entry:
    error: str | None
    html_size: int | None
    md_size: int | None


def read_journal(path: Path) -> dict[int, Entry]:
    # Even read-only SQLite can write a -shm file. Recover and back up a private copy.
    with tempfile.TemporaryDirectory() as tmp, closing(sqlite3.connect(":memory:")) as db:
        for suffix in ("", "-wal", "-journal"):
            file = path.with_name(path.name + suffix)
            if file.is_symlink():
                raise ValueError("Символическая ссылка вместо старой БД")
            if not suffix or file.exists():
                shutil.copyfile(file, Path(tmp) / file.name)
        with closing(sqlite3.connect(Path(tmp) / path.name)) as src:
            src.backup(db)
        required = {"error", "html_size", "md_size", "request_time"}
        candidates = []
        tables = {row[1] for row in db.execute("PRAGMA table_list") if row[2] == "table"}
        for table in tables & {"articles", "bookmarks", "downloads", "requests", "results"}:
            columns = {row[1] for row in db.execute(f"PRAGMA table_info({table})")}
            if required <= columns:
                for key in ("article_id", "id"):
                    if key in columns:
                        candidates.append((table, key, "url" if "url" in columns else "NULL"))
                        break
        if len(candidates) != 1:
            raise ValueError("Неизвестная или неоднозначная схема старого журнала")
        table, key, url_field = candidates[0]
        rows = db.execute(f"SELECT {key}, error, html_size, md_size, {url_field} FROM {table}")
        entries: dict[int, Entry] = {}
        for raw, error, html, md, url in rows:
            if not str(raw).isascii() or not str(raw).isdigit():
                raise ValueError("Некорректный ID в журнале")
            article_id = int(raw)
            if not 0 < article_id < 2**63 or article_id in entries:
                raise ValueError("Некорректный или повторный ID в журнале")
            if url is not None and (not isinstance(url, str) or parse_url(url)[0] != article_id):
                raise ValueError("ID журнала не совпадает с адресом")
            if error is not None and not isinstance(error, str):
                raise ValueError("Некорректное поле error в журнале")
            if any(n is not None and (not isinstance(n, int) or n < 0) for n in (html, md)):
                raise ValueError("Некорректный размер файла в журнале")
            entries[article_id] = Entry(error, html, md)
        return entries


@dataclass(frozen=True)
class Part:
    path: Path
    size: int


@dataclass(frozen=True)
class Item:
    status: str
    html: Part | None
    md: Part | None
    error: str | None


def _files(root: Path) -> Iterator[Path]:
    for path in root.iterdir():
        if path.is_file(follow_symlinks=False):
            yield path
        elif path.is_dir(follow_symlinks=False):
            yield from _files(path)
        else:
            raise ValueError(f"Ссылка или специальный файл в архиве: {path!r}")


def _item(article_id: int, entry: Entry, root: Path, unused: set[Path]) -> Item:
    mismatch = False

    def match(fmt: str, expected: int | None) -> Part | None:
        nonlocal mismatch
        stems = [
            str(article_id),
            f"{fmt}/{article_id}",
            f"{article_id}/{article_id}",
            f"{article_id}/article",
            f"{article_id}/index",
        ]
        stems.append(f"markdown/{article_id}" if fmt == "md" else f"{article_id}/source")
        found = unused.intersection(root / f"{stem}.{fmt}" for stem in stems)
        if not found and not expected:
            return None
        if len(found) == 1 and expected:
            path = found.pop()
            if path.stat().st_size == expected:
                unused.remove(path)
                return Part(path, expected)
        mismatch = True
        return None

    html = match("html", entry.html_size)
    md = match("md", entry.md_size)
    if mismatch or (md and not html):
        status = "check"
    elif html:
        status = "saved" if md else "html"
    else:
        status = "waiting"
    return Item(status, html, md, f"legacy: {entry.error}" if entry.error else None)


def _copy(files: ArtifactStore, article_id: int, fmt: str, part: Part | None) -> Artifact | None:
    if not part:
        return None
    data = part.path.read_bytes()
    if len(data) != part.size:
        raise ValueError(f"Изменился размер {article_id}.{fmt}")
    artifact = files.put(article_id, "legacy", fmt, data)
    expected = Artifact(artifact.key, part.size, hashlib.sha256(data).hexdigest())
    if artifact != expected or files.inspect(artifact.key) != expected:
        raise StorageError(f"Не совпала контрольная сумма {article_id}.{fmt}")
    return artifact


def _transfer(
    target: Path, data: bytes, records: list[Record], items: dict[int, Item], counts: Counter[str]
) -> None:
    target.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=target.parent, prefix=".afterlink-import-") as tmp:
        stage = Path(tmp)
        db.initialize(stage)
        (stage / "source.json").write_bytes(data)
        catalog: CatalogStore = Catalog(stage)
        files = Files(stage)
        catalog.merge_batch(records, "legacy")
        articles = catalog.list_page(1, len(records))
        if {a.record.id for a in articles} != {record.id for record in records}:
            raise StorageError("Не совпали ID после переноса")
        updates = []
        for article in articles:
            n = article.record.id
            if item := items.get(n):
                updates.append(
                    replace(
                        article,
                        status=item.status,
                        error=item.error,
                        html=_copy(files, n, "html", item.html),
                        html_origin="legacy" if item.html else None,
                        md=_copy(files, n, "md", item.md),
                    )
                )
        catalog.import_snapshot(updates)
        with db.connect(stage, write=True) as conn:
            backfill_publications(conn, files)
        if catalog.summary() != dict(counts):
            raise StorageError("Не совпали счётчики каталога")
        if (stage / "source.json").read_bytes() != data:
            raise StorageError("Не совпала копия source.json")
        stage.rename(target)


def main() -> None:
    parser = argparse.ArgumentParser(description="Перенос архива закладок Хабра")
    parser.add_argument("command", choices=("preview", "import"))
    args = parser.parse_args()
    try:
        target = data_dir()
        # Внешний архив старого формата, только для чтения.
        root = Path(os.getenv("AFTERLINK_LEGACY_DIR", "data/habr_bookmarks")).resolve(strict=True)
        if target.is_symlink() or (
            target.exists() and (not target.is_dir() or any(target.iterdir()))
        ):
            raise ValueError("Целевой каталог не пуст или недоступен")
        target = target.resolve()
        if any(p.exists() and p.samefile(root) for p in (target, *target.parents)):
            raise ValueError("Нельзя переносить архив внутрь исходного каталога")
        if (
            not (root / "source.json").is_file(follow_symlinks=False)
            or (root / "target").is_symlink()
        ):
            raise ValueError("Проверьте source.json и target: ссылки недопустимы")
        with (root / "source.json").open("rb") as stream:
            data = stream.read(MAX_BYTES + 1)
        records = parse_snapshot(data)
        ids = {record.id for record in records}
        entries = read_journal(root / "db.sqlite3")
        archive = root / "target"
        unused = set(_files(archive)) if archive.exists() else set()
        items = {n: _item(n, entries[n], archive, unused) for n in sorted(ids & entries.keys())}
        size = sum(part.size for item in items.values() for part in (item.html, item.md) if part)
        required = size + 3 * len(data) + 1024**2  # JSON, metadata, SQLite journal and schema
        free = shutil.disk_usage(next(p for p in target.parents if p.exists())).free
        if free < required:
            raise ValueError(f"Недостаточно места: нужно около {required} байт, доступно {free}")
        counts = Counter({key: 0 for key in ("saved", "html", "waiting", "check")})
        counts.update(item.status for item in items.values())
        counts["waiting"] += len(ids) - len(items)
        counts["errors"] = sum(bool(item.error) for item in items.values())
        counts["total"] = len(ids)
        print(
            f"{args.command}:",
            *(
                f"{key}={counts[key]}"
                for key in ("total", "saved", "html", "check", "waiting", "errors")
            ),
        )
        print("ID вне JSON:", *sorted(entries.keys() - ids))
        print("Требуют проверки:", *(n for n, item in items.items() if item.status == "check"))
        print("Ошибки журнала:", *(n for n, item in items.items() if item.error))
        for path in sorted(unused):
            print("Не учтён:", repr(str(path.relative_to(archive))))
        _, report = plan_merge(records, {})
        print(f"Повторы в JSON: {report.duplicates}")
        for warning in report.warnings:
            print(warning)
        if args.command == "import":
            _transfer(target, data, records, items, counts)
            print("Перенос завершён")
    except (ValueError, sqlite3.Error, OSError, StorageError) as exc:
        parser.exit(1, f"Ошибка переноса: {exc}\n")


if __name__ == "__main__":
    main()
