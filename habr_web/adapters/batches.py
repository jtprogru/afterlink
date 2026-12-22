import sqlite3
import time
from collections import Counter
from dataclasses import dataclass
from pathlib import Path

from ..ports import Conflict
from .db import connect

SCHEMA = """
CREATE TABLE batches (
    id INTEGER PRIMARY KEY,
    state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','paused','stopped','done')),
    kind TEXT NOT NULL,
    created_at REAL NOT NULL
);
CREATE TABLE schedules (
    id INTEGER PRIMARY KEY,
    period INTEGER NOT NULL,
    zone TEXT NOT NULL,
    cap INTEGER NOT NULL,
    boundary INTEGER NOT NULL,
    cursor INTEGER NOT NULL,
    next_at INTEGER NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX one_schedule ON schedules(enabled) WHERE enabled=1;
CREATE TABLE timer_runs (
    schedule_id INTEGER NOT NULL REFERENCES schedules(id),
    scheduled_at INTEGER NOT NULL,
    run_at REAL NOT NULL,
    reason TEXT NOT NULL,
    batch_id INTEGER REFERENCES batches(id),
    PRIMARY KEY(schedule_id,scheduled_at)
);
"""


@dataclass(frozen=True)
class Preview:
    ids: tuple[int, ...]
    failed: tuple[int, ...]
    excluded: dict[str, int]
    requests: int
    seconds: float | None


@dataclass(frozen=True)
class Entry:
    id: int
    article_id: int
    state: str
    error: str | None
    next_at: float
    seq: int


@dataclass(frozen=True)
class Batch:
    id: int
    state: str
    kind: str
    created_at: float
    jobs: list[Entry]

    @property
    def counts(self) -> Counter[str]:
        return Counter(j.state for j in self.jobs)

    @property
    def result(self) -> str:
        if self.state == "done":
            if self.counts["failed"]:
                return "Частичный успех" if self.counts["succeeded"] else "Завершена с ошибками"
            return "Завершена без ошибок"
        return {"active": "В работе", "paused": "Пауза", "stopped": "Остановлена пользователем"}[
            self.state
        ]


def _candidates(conn: sqlite3.Connection, after: int = 0) -> list[sqlite3.Row]:
    return conn.execute(
        """
        SELECT a.id, a.seq, a.html IS NULL AS needs_http, j.mode, j.html,
            CASE WHEN j.state IN ('queued','running','retry_wait') THEN 'busy'
                 WHEN a.status='check' THEN 'check'
                 WHEN j.state='failed' OR a.error IS NOT NULL THEN 'failed'
                 WHEN a.status='saved' THEN 'saved'
                 ELSE 'waiting' END AS category
        FROM articles a LEFT JOIN jobs j ON j.id=(
            SELECT id FROM jobs WHERE article_id=a.id AND state!='cancelled'
            ORDER BY id DESC LIMIT 1
        )
        WHERE a.seq>? ORDER BY a.seq
    """,
        (after,),
    ).fetchall()


def _waiting(rows: list[sqlite3.Row], limit: int | None) -> list[sqlite3.Row]:
    if limit is not None and limit < 1:
        raise Conflict("Укажите положительный лимит статей")
    return [r for r in rows if r["category"] == "waiting"][:limit]


def _create(conn: sqlite3.Connection, rows: list[sqlite3.Row], kind: str, now: float) -> int:
    if not rows:
        raise Conflict("Нет подходящих статей")
    batch = conn.execute(
        "INSERT INTO batches(kind,created_at) VALUES (?,?) RETURNING id", (kind, now)
    ).fetchone()[0]
    conn.executemany(
        "INSERT INTO jobs(article_id,mode,batch_id,updated_at,html) VALUES (?,?,?,?,?)",
        [
            (
                r["id"],
                r["mode"] if kind == "retry" and r["mode"] else "process",
                batch,
                now,
                r["html"] if kind == "retry" else None,
            )
            for r in rows
        ],
    )
    return int(batch)


class Batches:
    def __init__(self, root: Path):
        self.root = root

    def preview(self, limit: int | None = None) -> Preview:
        with connect(self.root) as conn:
            rows = _candidates(conn)
            avg = conn.execute("""
                SELECT avg(seconds) FROM (
                    SELECT (max(j.updated_at)-b.created_at)/count(*) AS seconds
                    FROM batches b JOIN jobs j ON j.batch_id=b.id
                    WHERE b.state='done' GROUP BY b.id
                ) WHERE seconds>0
            """).fetchone()[0]
        waiting = _waiting(rows, limit)
        return Preview(
            tuple(r["id"] for r in waiting),
            tuple(r["id"] for r in rows if r["category"] == "failed"),
            Counter(r["category"] for r in rows if r["category"] != "waiting"),
            sum(r["needs_http"] for r in waiting),
            avg * len(waiting) if avg else None,
        )

    def start(
        self,
        limit: int | None = None,
        *,
        retry: tuple[int, ...] | None = None,
        expected: str | None = None,
    ) -> int:
        with connect(self.root, write=True) as conn:
            if retry is not None:
                selected = set(retry)
                rows = [
                    r
                    for r in _candidates(conn)
                    if r["category"] == "failed" and r["id"] in selected
                ]
                if len(rows) != len(retry):
                    raise Conflict("Состав ошибок изменился, обновите страницу")
                return _create(conn, rows, "retry", time.time())
            rows = _waiting(_candidates(conn), limit)
            if expected is not None and expected != ",".join(str(r["id"]) for r in rows):
                raise Conflict("Состав партии изменился. Повторите расчёт перед запуском.")
            return _create(conn, rows, "manual", time.time())

    def control(self, batch_id: int, action: str) -> None:
        state = {"pause": "paused", "resume": "active", "stop": "stopped"}.get(action)
        if not state:
            raise Conflict("Неизвестное действие")
        with connect(self.root, write=True) as conn:
            changed = conn.execute(
                """UPDATE batches SET state=?
                WHERE id=? AND state IN ('active','paused') AND state!=?""",
                (state, batch_id, state),
            )
            if not changed.rowcount:
                raise Conflict("Состояние партии изменилось, обновите страницу")
            if action == "stop":
                conn.execute(
                    """UPDATE jobs SET state='cancelled', updated_at=?
                    WHERE batch_id=? AND state IN ('queued','retry_wait')""",
                    (time.time(), batch_id),
                )

    def history(self) -> list[Batch]:
        with connect(self.root) as conn:
            batches = {
                r["id"]: Batch(**r, jobs=[])
                for r in conn.execute("SELECT * FROM batches ORDER BY id DESC")
            }
            for row in conn.execute("""
                SELECT j.batch_id,j.id,j.article_id,j.state,j.error,j.next_at,a.seq
                FROM jobs j JOIN articles a ON a.id=j.article_id
                WHERE j.batch_id IS NOT NULL ORDER BY j.id
            """):
                batches[row[0]].jobs.append(Entry(*row[1:]))
            return list(batches.values())

    def activity(self) -> tuple[list[int], float | None]:
        with connect(self.root) as conn:
            running = [
                r[0] for r in conn.execute("SELECT article_id FROM jobs WHERE state='running'")
            ]
            next_retry = conn.execute("""
                SELECT min(next_at) FROM jobs WHERE state='retry_wait'
                AND (batch_id IS NULL OR batch_id IN (SELECT id FROM batches WHERE state='active'))
            """).fetchone()[0]
            return running, next_retry
