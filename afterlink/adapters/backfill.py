"""One-time reconstruction of HTML provenance for schema 4."""

import json
import re
import sqlite3
from collections import Counter, defaultdict
from dataclasses import dataclass, field

from ..ports import Artifact, HTMLOrigin, StorageError


def _html(article_id: int, data: str) -> Artifact:
    try:
        html = Artifact(**json.loads(data))
        if (
            not re.fullmatch(rf"{article_id}/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.html", html.key)
            or type(html.size) is not int
            or html.size < 0
            or not re.fullmatch("[0-9a-f]{64}", html.sha256)
        ):
            raise ValueError
        return html
    except (TypeError, ValueError, RecursionError) as exc:
        raise StorageError(f"Ошибка в данных HTML статьи №{article_id}") from exc


@dataclass
class _History:
    artifacts: set[Artifact] = field(default_factory=set)
    jobs: list[sqlite3.Row] = field(default_factory=list)
    versions: list[sqlite3.Row] = field(default_factory=list)

    def origin(self, article: sqlite3.Row) -> HTMLOrigin | None:
        if len(self.artifacts) != 1:
            return None
        (html,) = self.artifacts
        if html.key == f"{article['id']}/legacy.html":
            if article["source"] == "legacy" and not any(
                j["attempts"] or j["mode"] == "refresh" for j in self.jobs
            ):
                return "legacy"
            return None
        if not self.jobs:
            return None
        first, *later = self.jobs
        if (
            first["mode"] not in ("process", "refresh")
            or first["stage"] == "images"
            or any(j["attempts"] for j in later)
            # A first checkpoint can itself be archived by complete() after an earlier error.
            or any(
                v["replaced_by"] < first["id"]
                or (v["replaced_by"] == first["id"] and v["status"] != "html")
                for v in self.versions
            )
        ):
            return None
        if first["attempts"] > 0:
            return "auto"
        if (
            first["mode"] == "refresh"
            and first["attempts"] == 0
            and first["batch_id"] is None
            and any(j["state"] == "succeeded" for j in self.jobs)
        ):
            return "manual"
        return None


def _repair_error(
    conn: sqlite3.Connection, article: sqlite3.Row, current: _History, jobs: list[sqlite3.Row]
) -> bool:
    """Return whether an apparent duplicate was left intact due to ambiguous history."""
    if (
        article["status"] != "saved"
        or article["md"] is None
        or article["error"] is None
        or article["error"] != article["check_error"]
    ):
        return False
    # finish_images neither publishes a pair nor writes articles.error on failure.
    failures = []
    for job in reversed(jobs):
        if job["state"] == "succeeded" and job["html"] is not None:
            if job not in current.jobs:
                return True
            break
        if job["state"] == "failed" and job["stage"] != "images":
            failures.append(job)
    if (
        not failures
        or not failures[0]["source_failure"]
        or failures[0]["error"] != article["error"]
    ):
        return True
    independent = [j for j in failures if not j["source_failure"]]
    error = None
    if independent:
        failed = independent[0]
        if (
            len(independent) != 1
            or failed["stage"] != "convert"
            or failed["html"] is None
            or not failed["error"]
        ):
            return True
        error = failed["error"]
    conn.execute("UPDATE articles SET error=? WHERE id=?", (error, article["id"]))
    return False


def backfill_html_origins(conn: sqlite3.Connection) -> str:
    conn.execute("""UPDATE jobs SET source_failure=1
        WHERE state='failed' AND mode='refresh' AND stage='download'
        AND attempts>0 AND html IS NULL
        AND error IN ('HTTP 401','HTTP 403','HTTP 404','HTTP 410','HTTP 451')""")
    files: defaultdict[tuple[int, str], _History] = defaultdict(_History)

    def history(article_id: int, data: str) -> _History:
        html = _html(article_id, data)
        file = files[article_id, html.key]
        file.artifacts.add(html)
        return file

    jobs: defaultdict[int, list[sqlite3.Row]] = defaultdict(list)
    for row in conn.execute("SELECT * FROM jobs ORDER BY id"):
        jobs[row["article_id"]].append(row)
        if row["html"] is not None:
            history(row["article_id"], row["html"]).jobs.append(row)
    for row in conn.execute("SELECT * FROM archive_versions WHERE html IS NOT NULL"):
        history(row["article_id"], row["html"]).versions.append(row)
    articles = {row["id"]: row for row in conn.execute("SELECT * FROM articles")}
    current = {
        a["id"]: history(a["id"], a["html"]) for a in articles.values() if a["html"] is not None
    }

    counts: Counter[HTMLOrigin | None] = Counter()
    ambiguous = 0
    for (article_id, _), file in files.items():
        article = articles.get(article_id)
        if not article:
            raise StorageError(f"Не найдена статья №{article_id}")
        origin = file.origin(article)
        counts[origin] += 1
        if origin is None:
            continue
        conn.executemany(
            "UPDATE jobs SET html_origin=? WHERE id=?", ((origin, j["id"]) for j in file.jobs)
        )
        conn.executemany(
            "UPDATE archive_versions SET html_origin=? WHERE replaced_by=?",
            ((origin, v["replaced_by"]) for v in file.versions),
        )
        if file is current.get(article_id):
            conn.execute("UPDATE articles SET html_origin=? WHERE id=?", (origin, article_id))
            if origin == "manual":
                ambiguous += _repair_error(conn, article, file, jobs[article_id])
    return (
        f"Происхождение HTML: auto={counts['auto']}, manual={counts['manual']}, "
        f"legacy={counts['legacy']}, неизвестно={counts[None]}; неоднозначных ошибок: {ambiguous}"
    )
