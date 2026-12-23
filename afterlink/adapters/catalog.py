import json
import sqlite3
import time
from dataclasses import asdict
from pathlib import Path

from ..catalog import plan_merge
from ..library import Library
from ..ports import Article, Artifact, ArtifactStore, Conflict, Record, Report, StorageError
from ..processing import ProcessingError, extract_body
from .db import connect

MANUAL_SAVED = """(articles.status='saved' AND articles.html_origin IS 'manual'
    AND articles.html IS NOT NULL AND articles.md IS NOT NULL)"""

# Publishing a pair resolves conversion failures. Images belong to the HTML, not the pair:
# a rebuild with the same file does not resolve them, but finish_images (no HTML) does.
MANUAL_RETRY = """(
    SELECT f.id FROM jobs f
    WHERE f.article_id=articles.id AND f.state='failed'
      AND NOT (f.mode='refresh' AND f.source_failure AND f.html IS NULL)
      AND NOT EXISTS (
          SELECT 1 FROM jobs s LEFT JOIN archive_versions v ON v.replaced_by=s.id
          WHERE s.article_id=f.article_id AND s.id>f.id AND s.state='succeeded'
            AND CASE WHEN f.stage='images' THEN s.html IS NULL OR (
                    v.html IS NOT NULL AND
                    json_extract(v.html,'$.key') IS NOT json_extract(s.html,'$.key'))
                ELSE s.html IS NOT NULL END
      )
    ORDER BY f.id DESC LIMIT 1
)"""

HAS_ERROR = f"""articles.error IS NOT NULL OR CASE WHEN {MANUAL_SAVED}
    THEN {MANUAL_RETRY} IS NOT NULL
    ELSE articles.unavailable_since IS NOT NULL OR (
        SELECT state FROM jobs WHERE article_id=articles.id ORDER BY id DESC LIMIT 1
    ) IS 'failed' END"""


def read_article(row: sqlite3.Row) -> Article:
    try:
        # Backups made before schema 3 have no publication or availability fields.
        extra = dict(row)
        record = Record(
            row["id"],
            row["url"],
            row["title"],
            row["author"],
            row["published_at"],
            tuple(json.loads(row["hubs"])) if row["hubs"] else None,
            row["page"],
            tuple(json.loads(row["labels"])) if extra.get("labels") else None,
            extra.get("complexity"),
            extra.get("modified_at"),
        )
        return Article(
            record,
            row["source"],
            row["seq"],
            row["created_at"],
            row["status"],
            Artifact(**json.loads(row["html"])) if row["html"] else None,
            Artifact(**json.loads(row["md"])) if row["md"] else None,
            row["error"],
            row["updated_at"],
            extra.get("checked_at"),
            extra.get("unavailable_since"),
            extra.get("check_error"),
            extra.get("html_origin"),
        )
    except (TypeError, ValueError) as exc:
        raise StorageError("Ошибка в данных статьи") from exc


def save_publication(conn: sqlite3.Connection, record: Record) -> None:
    conn.execute(
        "UPDATE articles SET labels=?, complexity=?, modified_at=? WHERE id=?",
        (
            json.dumps(record.labels) if record.labels else None,
            record.complexity,
            record.modified_at,
            record.id,
        ),
    )


def backfill_publications(conn: sqlite3.Connection, files: ArtifactStore) -> None:
    for row in conn.execute("SELECT * FROM articles WHERE html IS NOT NULL").fetchall():
        article = read_article(row)
        assert article.html
        try:
            record, _ = extract_body(article.record, files.open(article.html.key))
        except ProcessingError, RecursionError:
            # Older archives can contain pages with unsupported markup.
            continue
        save_publication(conn, record)


def _get(conn: sqlite3.Connection, article_id: int) -> Article | None:
    if not 0 < article_id < 2**63:
        return None
    row = conn.execute("SELECT * FROM articles WHERE id=?", (article_id,)).fetchone()
    return read_article(row) if row else None


class Catalog:
    def __init__(self, root: Path):
        self.root = root

    def get(self, article_id: int) -> Article | None:
        with connect(self.root) as conn:
            return _get(conn, article_id)

    def merge_batch(self, records: list[Record], source: str, *, preview: bool = False) -> Report:
        with connect(self.root, write=not preview) as conn:
            existing = {}
            for key in {record.id for record in records}:
                if article := _get(conn, key):
                    existing[key] = article.record
            changes, report = plan_merge(records, existing)
            if preview:
                return report
            seq = conn.execute("SELECT coalesce(max(seq), 0) FROM articles").fetchone()[0]
            now, batch = time.time(), seq + 1
            for record in changes:
                values = (
                    record.title,
                    record.author,
                    record.published_at,
                    json.dumps(record.hubs) if record.hubs is not None else None,
                    record.page,
                    now,
                    record.id,
                )
                if record.id in existing:
                    conn.execute(
                        """UPDATE articles SET title=?,author=?,published_at=?,hubs=?,
                        page=?,updated_at=? WHERE id=?""",
                        values,
                    )
                else:
                    seq += 1
                    conn.execute(
                        """INSERT INTO articles(title, author, published_at, hubs, page,
                        updated_at, id, url, seq, display_batch, source, created_at)
                        VALUES(?,?,?,?,?,?,?,?,?,?,?,?)""",
                        (*values, record.url, seq, batch, source, now),
                    )
                if record.labels or record.complexity or record.modified_at is not None:
                    save_publication(conn, record)
            return report

    def list_page(self, page: int, limit: int = 30, *, status: str = "total") -> list[Article]:
        if page < 1 or limit < 1:
            raise ValueError("Нужны положительные номер страницы и размер выборки")
        offset = (page - 1) * limit
        if offset >= 2**63:
            return []
        where = ""
        args: tuple[str, ...] = ()
        if status == "errors":
            where = f"WHERE {HAS_ERROR}"
        elif status != "total":
            where, args = "WHERE status=?", (status,)
        with connect(self.root) as conn:
            rows = conn.execute(
                f"SELECT * FROM articles {where} ORDER BY display_batch DESC, seq LIMIT ? OFFSET ?",
                (*args, limit, offset),
            )
            return [read_article(row) for row in rows]

    def library(self) -> Library:
        with connect(self.root) as conn:
            rows = conn.execute(
                f"SELECT *, ({HAS_ERROR}) AS has_error FROM articles "
                "ORDER BY display_batch DESC, seq"
            )
            library = Library([], set())
            for row in rows:
                library.articles.append(read_article(row))
                if row["has_error"]:
                    library.errors.add(row["id"])
            return library

    def summary(self) -> dict[str, int]:
        with connect(self.root) as conn:
            return dict(
                conn.execute(f"""SELECT count(*) AS total,
                count(*) FILTER(WHERE status='waiting') AS waiting,
                count(*) FILTER(WHERE status='saved') AS saved,
                count(*) FILTER(WHERE status='html') AS html,
                count(*) FILTER(WHERE status='check') AS "check",
                count(*) FILTER(WHERE {HAS_ERROR}) AS errors FROM articles""").fetchone()
            )

    def import_snapshot(self, articles: list[Article]) -> None:
        with connect(self.root, write=True) as conn:
            for item in articles:
                result = conn.execute(
                    """UPDATE articles SET status=?,html=?,html_origin=?,md=?,error=?,updated_at=?
                    WHERE id=? AND status='waiting' AND html IS NULL
                    AND md IS NULL AND error IS NULL""",
                    (
                        item.status,
                        json.dumps(asdict(item.html)) if item.html else None,
                        item.html_origin if item.html else None,
                        json.dumps(asdict(item.md)) if item.md else None,
                        item.error,
                        time.time(),
                        item.record.id,
                    ),
                )
                if not result.rowcount:
                    raise Conflict("Статья не найдена или уже содержит архивные данные")

    def record_verification(
        self, article_id: int, status: str, *, expected: Article | None = None
    ) -> None:
        with connect(self.root, write=True) as conn:
            current = _get(conn, article_id)
            if not current:
                raise Conflict("Статья не найдена")
            if expected and (current.html, current.md) != (expected.html, expected.md):
                raise Conflict("Версия статьи изменилась, повторите проверку")
            if current.status != status:
                conn.execute(
                    "UPDATE articles SET status=?, updated_at=? WHERE id=?",
                    (status, time.time(), article_id),
                )
