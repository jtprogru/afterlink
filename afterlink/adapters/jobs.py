import json
import secrets
import sqlite3
import time
from dataclasses import asdict, replace
from pathlib import Path

from ..catalog import merge_record
from ..ports import Artifact, Conflict, HTMLOrigin, Job, Record, StorageError
from .catalog import MANUAL_RETRY, MANUAL_SAVED, read_article, save_publication
from .db import connect

SCHEMA = """
CREATE TABLE jobs (
    id INTEGER PRIMARY KEY,
    article_id INTEGER NOT NULL REFERENCES articles(id),
    mode TEXT NOT NULL CHECK (mode IN ('process','refresh','rebuild')),
    state TEXT NOT NULL DEFAULT 'queued'
        CHECK (state IN ('queued','running','retry_wait','failed','cancelled','succeeded')),
    stage TEXT NOT NULL DEFAULT 'queued',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at REAL NOT NULL DEFAULT 0,
    owner TEXT,
    token TEXT,
    lease_until REAL NOT NULL DEFAULT 0,
    html TEXT,
    error TEXT,
    batch_id INTEGER REFERENCES batches(id),
    updated_at REAL NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX one_active_job ON jobs(article_id)
    WHERE state IN ('queued','running','retry_wait');
CREATE INDEX article_jobs ON jobs(article_id,id);
CREATE INDEX batch_jobs ON jobs(batch_id,state);
CREATE TABLE archive_versions (
    replaced_by INTEGER PRIMARY KEY REFERENCES jobs(id),
    article_id INTEGER NOT NULL REFERENCES articles(id),
    html TEXT,
    md TEXT,
    status TEXT NOT NULL,
    error TEXT,
    updated_at REAL NOT NULL
);
CREATE TABLE worker_status (
    id INTEGER PRIMARY KEY CHECK(id=1),
    next_request_at REAL NOT NULL DEFAULT 0,
    last_seen REAL
);
INSERT INTO worker_status(id) VALUES(1);
"""


def _dump(artifact: Artifact | None) -> str | None:
    return json.dumps(asdict(artifact)) if artifact else None


def _job(row: sqlite3.Row) -> Job:
    fields = dict(row)
    del fields["owner"]
    fields["source_failure"] = bool(fields["source_failure"])
    if row["html"] is not None:
        try:
            fields["html"] = Artifact(**json.loads(row["html"]))
        except (ValueError, TypeError) as exc:
            raise StorageError("Ошибка в данных HTML задания") from exc
    return Job(**fields)


def _latest(db: sqlite3.Connection, article_id: int) -> Job | None:
    row = db.execute(
        "SELECT * FROM jobs WHERE article_id=? ORDER BY id DESC LIMIT 1", (article_id,)
    ).fetchone()
    return _job(row) if row else None


def _retry_candidate(db: sqlite3.Connection, article_id: int) -> Job | None:
    row = db.execute(
        f"""SELECT j.* FROM articles JOIN jobs j ON j.id=CASE
            WHEN {MANUAL_SAVED} THEN {MANUAL_RETRY}
            ELSE (SELECT max(id) FROM jobs WHERE article_id=articles.id) END
        WHERE articles.id=? AND j.state='failed'""",
        (article_id,),
    ).fetchone()
    return _job(row) if row else None


def _update(db: sqlite3.Connection, job: Job, now: float, changes: str, *args: object) -> Job:
    row = db.execute(
        f"""UPDATE jobs SET {changes}, updated_at=?
        WHERE id=? AND article_id=? AND state='running' AND token=? AND lease_until>?
        RETURNING *""",
        (*args, now, job.id, job.article_id, job.token, now),
    ).fetchone()
    if not row:
        raise Conflict("Захват задания утрачен")
    return _job(row)


def _finish_batch(db: sqlite3.Connection, job: Job) -> None:
    if job.batch_id is not None:
        db.execute(
            """UPDATE batches SET state='done' WHERE id=? AND state!='stopped'
            AND NOT EXISTS (SELECT 1 FROM jobs WHERE batch_id=batches.id
                            AND state IN ('queued','running','retry_wait'))""",
            (job.batch_id,),
        )


def _request_after(db: sqlite3.Connection) -> float:
    return float(db.execute("SELECT next_request_at FROM worker_status").fetchone()[0])


class Jobs:
    def __init__(self, root: Path):
        self.root = root

    def enqueue(
        self, article_id: int, mode: str = "process", *, html: Artifact | None = None
    ) -> Job:
        if html and (
            mode != "refresh"
            or not html.key.startswith(f"{article_id}/")
            or not html.key.endswith(".html")
        ):
            raise Conflict("Файл HTML не соответствует заданию обновления")
        if mode not in ("process", "refresh", "rebuild", "retry", "images"):
            raise Conflict("Неизвестный режим задания")
        with connect(self.root, write=True) as db:
            latest = _latest(db, article_id)
            if latest and latest.state in ("queued", "running", "retry_wait"):
                if html:
                    raise Conflict("Дождитесь завершения текущего задания статьи")
                return latest
            article = db.execute("SELECT html FROM articles WHERE id=?", (article_id,)).fetchone()
            if article is None:
                raise Conflict("Статья не найдена")
            stage = "queued"
            origin: HTMLOrigin | None = "manual" if html else None
            if mode == "images":
                if not article["html"]:
                    raise Conflict("Сначала загрузите HTML статьи")
                # Resume directly at the optional image stage, without HTML or Markdown work.
                mode, stage = "process", "images"
            if mode == "retry":
                retry = _retry_candidate(db, article_id)
                if retry is None:
                    raise Conflict("Нет неудачного задания для повтора")
                mode, html, origin = retry.mode, retry.html, retry.html_origin
                if retry.stage == "images":
                    stage = "images"
            if mode == "rebuild" and not (article["html"] or html):
                raise Conflict("Сначала загрузите HTML статьи")
            now = time.time()
            batch_id = db.execute(
                "INSERT INTO batches(kind,created_at) VALUES ('single',?)", (now,)
            ).lastrowid
            row = db.execute(
                """INSERT INTO jobs(article_id,mode,stage,html,html_origin,updated_at,batch_id)
                VALUES(?,?,?,?,?,?,?) RETURNING *""",
                (article_id, mode, stage, _dump(html), origin, now, batch_id),
            ).fetchone()
            return _job(row)

    def latest(self, article_id: int) -> Job | None:
        with connect(self.root) as db:
            return _latest(db, article_id)

    def retry_candidate(self, article_id: int) -> Job | None:
        with connect(self.root) as db:
            return _retry_candidate(db, article_id)

    def active_states(self, article_ids: list[int]) -> dict[int, str]:
        if not article_ids:
            return {}
        params = ",".join("?" for _ in article_ids)
        with connect(self.root) as db:
            return dict(
                db.execute(
                    f"""SELECT j.article_id,
                    CASE WHEN b.state='paused' AND j.state!='running' THEN 'paused' ELSE j.state END
                    FROM jobs j LEFT JOIN batches b ON b.id=j.batch_id
                    WHERE j.state IN ('queued','running','retry_wait')
                    AND j.article_id IN ({params})""",
                    article_ids,
                )
            )

    def claim(self, owner: str, now: float, ttl: float) -> Job | None:
        with connect(self.root, write=True) as db:
            db.execute(
                """UPDATE jobs SET state='cancelled',token=NULL,owner=NULL,lease_until=0,
                updated_at=? WHERE state='running' AND lease_until<=?
                AND batch_id IN (SELECT id FROM batches WHERE state='stopped')""",
                (now, now),
            )
            row = db.execute(
                """UPDATE jobs SET state='running',owner=?,token=?,lease_until=?,
                    updated_at=?,next_at=0
                WHERE id=(
                    SELECT j.id FROM jobs j LEFT JOIN batches b ON b.id=j.batch_id
                    WHERE j.state IN ('queued','running','retry_wait')
                    AND next_at<=? AND lease_until<=?
                    AND (j.batch_id IS NULL OR b.state='active')
                    AND (j.batch_id IS NULL OR b.kind='single'
                         OR (SELECT next_request_at FROM worker_status)<=?
                         OR html IS NOT NULL OR (mode!='refresh' AND EXISTS (
                             SELECT 1 FROM articles WHERE id=j.article_id AND html IS NOT NULL
                         )))
                    ORDER BY j.id LIMIT 1
                ) RETURNING *""",
                (owner, secrets.token_hex(16), now + ttl, now, now, now, now),
            ).fetchone()
            return _job(row) if row else None

    def renew(self, job: Job, now: float, ttl: float) -> None:
        with connect(self.root, write=True) as db:
            _update(db, job, now, "lease_until=?", now + ttl)

    def record_check(
        self, job: Job, now: float, error: str | None = None, *, unavailable: bool = False
    ) -> None:
        with connect(self.root, write=True) as db:
            _update(db, job, now, "stage='download'")
            db.execute(
                """UPDATE articles SET checked_at=?, check_error=?, unavailable_since=CASE
                    WHEN ? IS NULL THEN NULL
                    WHEN ? THEN coalesce(unavailable_since, ?)
                    ELSE unavailable_since END WHERE id=?""",
                (now, error, error, unavailable, now, job.article_id),
            )

    def checkpoint(
        self,
        job: Job,
        stage: str,
        now: float,
        *,
        html: Artifact | None = None,
        html_origin: HTMLOrigin | None = None,
        details: Record | None = None,
        attempt: bool = False,
    ) -> Job:
        if html is not None and html == job.html and html_origin is None:
            html_origin = job.html_origin
        with connect(self.root, write=True) as db:
            data = _dump(html)
            saved = _update(
                db,
                job,
                now,
                """stage=?, attempts=attempts+?, html=coalesce(?,html),
                html_origin=CASE WHEN ? IS NULL THEN html_origin ELSE ? END""",
                stage,
                attempt,
                data,
                data,
                html_origin,
            )
            if html:
                if details is not None and details.id != job.article_id:
                    raise Conflict("Статья не соответствует заданию")
                inserted = db.execute(
                    """UPDATE articles SET html=?,html_origin=?,status='html',updated_at=?
                    WHERE id=? AND html IS NULL AND md IS NULL""",
                    (data, html_origin, now, job.article_id),
                )
                if details is not None:
                    db.execute(
                        """UPDATE articles SET title=? WHERE id=? AND html=?
                        AND (title IS NULL OR title='')""",
                        (details.title, job.article_id, data),
                    )
                    if inserted.rowcount:
                        save_publication(db, details)
            return saved

    def finish_images(self, job: Job, now: float, warning: str | None) -> None:
        with connect(self.root, write=True) as db:
            _update(
                db,
                job,
                now,
                """state='succeeded', stage='done',error=?,token=NULL,owner=NULL,lease_until=0""",
                warning,
            )
            _finish_batch(db, job)

    def complete(
        self,
        job: Job,
        record: Record,
        html: Artifact,
        md: Artifact,
        now: float,
        warning: str | None = None,
    ) -> None:
        if record.id != job.article_id:
            raise Conflict("Статья не соответствует заданию")
        data = _dump(html)
        with connect(self.root, write=True) as db:
            published = _update(
                db,
                job,
                now,
                """state='succeeded', stage='done',html=?,error=?,
                html_origin=CASE WHEN html=? THEN html_origin END,
                token=NULL,owner=NULL,lease_until=0""",
                data,
                warning,
                data,
            )
            row = db.execute("SELECT * FROM articles WHERE id=?", (job.article_id,)).fetchone()
            previous = read_article(row)
            if job.mode == "refresh":
                # A verified new edition takes precedence over the old snapshot, not its URL.
                merged, _ = merge_record(replace(record, url=previous.record.url), previous.record)
            else:
                merged, _ = merge_record(previous.record, record)
            save_publication(db, record)
            if previous.md or previous.error or (previous.html and previous.html != html):
                db.execute(
                    """INSERT INTO archive_versions
                    (replaced_by,article_id,html,html_origin,md,status,error,updated_at)
                    SELECT ?,id,html,html_origin,md,status,error,updated_at
                    FROM articles WHERE id=?""",
                    (job.id, job.article_id),
                )
            db.execute(
                """UPDATE articles SET html=?,html_origin=?,md=?,status='saved',error=NULL,
                updated_at=?,title=?,author=?,published_at=?,hubs=?,page=? WHERE id=?""",
                (
                    data,
                    published.html_origin,
                    _dump(md),
                    now,
                    merged.title,
                    merged.author,
                    merged.published_at,
                    json.dumps(merged.hubs) if merged.hubs is not None else None,
                    merged.page,
                    job.article_id,
                ),
            )
            _finish_batch(db, job)

    def fail(
        self,
        job: Job,
        error: str,
        now: float,
        *,
        next_at: float | None = None,
        source_failure: bool = False,
    ) -> None:
        with connect(self.root, write=True) as db:
            state = "failed" if next_at is None else "retry_wait"
            if (
                next_at is not None
                and job.batch_id is not None
                and db.execute(
                    "SELECT 1 FROM batches WHERE id=? AND state='stopped'", (job.batch_id,)
                ).fetchone()
            ):
                state, next_at = "cancelled", 0
            failed = _update(
                db,
                job,
                now,
                "state=?,error=?,next_at=?,source_failure=?,token=NULL,owner=NULL,lease_until=0",
                state,
                error,
                next_at or 0,
                state == "failed" and source_failure,
            )
            if state == "failed" and failed.stage != "images":
                db.execute(
                    f"""UPDATE articles SET error=CASE WHEN error LIKE 'legacy:%' THEN error
                       ELSE ? END, updated_at=? WHERE id=? AND NOT (? AND {MANUAL_SAVED})""",
                    (error, now, job.article_id, failed.source_only),
                )
            if state == "failed":
                _finish_batch(db, job)

    def request_after(self) -> float:
        with connect(self.root) as db:
            return _request_after(db)

    def reserve_request(self, now: float, delay: float) -> float:
        with connect(self.root, write=True) as db:
            available = _request_after(db)
            if available > now:
                return available
            db.execute("UPDATE worker_status SET next_request_at=?", (now + delay,))
            return 0

    def defer_requests(self, until: float) -> None:
        with connect(self.root, write=True) as db:
            db.execute("UPDATE worker_status SET next_request_at=max(next_request_at,?)", (until,))

    def heartbeat(self, now: float) -> None:
        with connect(self.root, write=True) as db:
            db.execute(
                "UPDATE worker_status SET last_seen=? WHERE last_seen IS NULL OR last_seen<?",
                (now, now),
            )

    def last_seen(self) -> float | None:
        with connect(self.root) as db:
            seen = db.execute("SELECT last_seen FROM worker_status").fetchone()[0]
            return float(seen) if seen is not None else None

    def archive_bytes(self) -> int:
        with connect(self.root) as db:
            # Rebuilds can share HTML with multiple versions and checkpoints.
            row = db.execute("""
                WITH refs(file) AS (
                    SELECT html FROM articles UNION SELECT md FROM articles
                    UNION SELECT html FROM archive_versions UNION SELECT md FROM archive_versions
                    UNION SELECT html FROM jobs
                )
                SELECT coalesce(sum(json_extract(file,'$.size')),0) FROM refs
            """).fetchone()
            return int(row[0])

    def summary(self) -> dict[str, int]:
        with connect(self.root) as db:
            counts = dict.fromkeys(
                ("queued", "running", "retry_wait", "failed", "cancelled", "succeeded"), 0
            )
            counts.update(db.execute("SELECT state,count(*) FROM jobs GROUP BY state"))
            return counts
