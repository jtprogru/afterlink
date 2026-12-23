import sqlite3
import time
from collections import Counter
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from ..ports import Conflict
from .catalog import MANUAL_RETRY, MANUAL_SAVED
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
    titles: dict[int, str]


@dataclass(frozen=True)
class Entry:
    id: int
    article_id: int
    state: str
    error: str | None
    next_at: float
    seq: int
    stage: str
    attempts: int
    updated_at: float
    mode: str


_ENTRIES = """
    SELECT j.batch_id,j.id,j.article_id,j.state,j.error,j.next_at,a.seq,
           j.stage,j.attempts,j.updated_at,
           CASE WHEN j.stage='images' OR (j.state='succeeded' AND j.html IS NULL) THEN 'images'
                WHEN j.mode='refresh' AND j.html_origin='manual' THEN 'upload'
                ELSE j.mode END
    FROM jobs j JOIN articles a ON a.id=j.article_id
"""


@dataclass(frozen=True)
class Batch:
    id: int | None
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


@dataclass(frozen=True)
class Schedule:
    period: int
    zone: str
    cap: int
    next_at: int

    @classmethod
    def plan(cls, period: int, zone: str, cap: int, now: float) -> "Schedule":
        if not (1 <= period <= 525600 and 1 <= cap <= 2**63 - 1):
            raise Conflict("Укажите период от 1 до 525600 минут и положительный лимит")
        try:
            ZoneInfo(zone)
        except (ValueError, ZoneInfoNotFoundError, OSError) as exc:
            raise Conflict("Неизвестный часовой пояс. Пример: Europe/Moscow") from exc
        return cls(period, zone, cap, int(now) + period * 60)

    @property
    def local_time(self) -> str:
        return datetime.fromtimestamp(self.next_at, ZoneInfo(self.zone)).strftime(
            "%d.%m.%Y %H:%M:%S %z"
        )


@dataclass(frozen=True)
class Run:
    reason: str
    run_at: float
    scheduled_at: int | None = None
    batch_id: int | None = None

    @property
    def message(self) -> str:
        return {
            "disabled": "Расписание выключено",
            "early": "Срок ещё не наступил",
            "overlap": "Пропуск: есть активная или приостановленная партия",
            "empty": "Нет новых ожидающих статей",
            "scheduled": "Запуск по расписанию",
            "catchup": "Догоняющий запуск",
        }[self.reason]


def _candidates(conn: sqlite3.Connection, after: int = 0) -> list[sqlite3.Row]:
    return conn.execute(
        f"""
        SELECT articles.id, articles.seq, articles.title, articles.html IS NULL AS needs_http,
            retry.mode, retry.stage, retry.html, retry.html_origin,
            CASE WHEN j.state IN ('queued','running','retry_wait') THEN 'busy'
                 WHEN articles.status='check' THEN 'check'
                 WHEN retry.state='failed' THEN 'failed'
                 WHEN {MANUAL_SAVED} THEN 'saved'
                 WHEN articles.error IS NOT NULL THEN 'failed'
                 WHEN articles.status='saved' THEN 'saved'
                 ELSE 'waiting' END AS category
        FROM articles LEFT JOIN jobs j ON j.id=(
            SELECT id FROM jobs WHERE article_id=articles.id AND state!='cancelled'
            ORDER BY id DESC LIMIT 1
        )
        LEFT JOIN jobs retry ON retry.id=CASE WHEN {MANUAL_SAVED} THEN {MANUAL_RETRY} ELSE j.id END
        WHERE articles.seq>? ORDER BY articles.seq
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
        """INSERT INTO jobs(article_id,mode,batch_id,updated_at,html,html_origin,stage)
        VALUES (?,?,?,?,?,?,?)""",
        [
            (
                r["id"],
                r["mode"] if kind == "retry" and r["mode"] else "process",
                batch,
                now,
                r["html"] if kind == "retry" else None,
                r["html_origin"] if kind == "retry" else None,
                "images" if kind == "retry" and r["stage"] == "images" else "queued",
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
                    WHERE b.state='done' AND b.kind!='single' GROUP BY b.id
                ) WHERE seconds>0
            """).fetchone()[0]
        waiting = _waiting(rows, limit)
        return Preview(
            tuple(r["id"] for r in waiting),
            tuple(r["id"] for r in rows if r["category"] == "failed"),
            Counter(r["category"] for r in rows if r["category"] != "waiting"),
            sum(r["needs_http"] for r in waiting),
            avg * len(waiting) if avg else None,
            {r["id"]: r["title"] for r in rows if r["title"]},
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
            batches = {r["id"]: Batch(**r, jobs=[]) for r in conn.execute("SELECT * FROM batches")}
            history = []
            for row in conn.execute(_ENTRIES + " ORDER BY j.id"):
                job = Entry(*row[1:])
                if row["batch_id"] is None:
                    # Older single jobs only recorded the last update, not the enqueue time.
                    state = {"succeeded": "done", "failed": "done", "cancelled": "stopped"}
                    history.append(
                        Batch(None, state.get(job.state, "active"), "single", job.updated_at, [job])
                    )
                else:
                    batch = batches[row["batch_id"]]
                    if not batch.jobs:
                        history.append(batch)
                    batch.jobs.append(job)
            history.reverse()
            return history

    def schedule(self) -> Schedule | None:
        with connect(self.root) as conn:
            row = conn.execute(
                "SELECT period,zone,cap,next_at FROM schedules WHERE enabled=1"
            ).fetchone()
            return Schedule(*row) if row else None

    def enable(self, period: int, zone: str, cap: int, now: float) -> None:
        plan = Schedule.plan(period, zone, cap, now)
        with connect(self.root, write=True) as conn:
            conn.execute(
                """INSERT INTO schedules(period,zone,cap,boundary,cursor,next_at)
                SELECT ?,?,?,coalesce(max(seq),0),coalesce(max(seq),0),? FROM articles""",
                (period, zone, cap, plan.next_at),
            )

    def tick(self, now: float) -> Run:
        with connect(self.root, write=True) as conn:
            s = conn.execute("SELECT * FROM schedules WHERE enabled=1").fetchone()
            if not s:
                return Run("disabled", now)
            if now < s["next_at"]:
                return Run("early", now)
            cursor = s["cursor"]
            batch = None
            if conn.execute(
                "SELECT 1 FROM batches WHERE kind!='single' AND state IN ('active','paused')"
            ).fetchone():
                reason = "overlap"
            else:
                rows = _candidates(conn, cursor)
                chosen = _waiting(rows, s["cap"])
                if chosen:
                    batch = _create(conn, chosen, "timer", now)
                reason = "scheduled" if batch else "empty"
                if rows:
                    cursor = chosen[-1]["seq"] if len(chosen) == s["cap"] else rows[-1]["seq"]
            interval = s["period"] * 60
            missed = (int(now) - s["next_at"]) // interval
            due = s["next_at"] + missed * interval
            if missed and batch:
                reason = "catchup"
            conn.execute(
                "INSERT INTO timer_runs VALUES (?,?,?,?,?)", (s["id"], due, now, reason, batch)
            )
            conn.execute(
                "UPDATE schedules SET cursor=?,next_at=? WHERE id=?",
                (cursor, due + interval, s["id"]),
            )
            return Run(reason, now, due, batch)

    def disable(self) -> None:
        with connect(self.root, write=True) as conn:
            conn.execute("UPDATE schedules SET enabled=0 WHERE enabled=1")

    def runs(self) -> list[Run]:
        with connect(self.root) as conn:
            return [
                Run(**row)
                for row in conn.execute("""
                SELECT reason,run_at,scheduled_at,batch_id FROM timer_runs ORDER BY run_at DESC
            """)
            ]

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
