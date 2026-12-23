import sqlite3
from concurrent.futures import ThreadPoolExecutor
from dataclasses import replace
from pathlib import Path
from threading import Barrier

import pytest

from afterlink.adapters.batches import Batches
from afterlink.adapters.catalog import Catalog
from afterlink.adapters.db import connect, initialize
from afterlink.adapters.jobs import Jobs
from afterlink.ports import Artifact, Conflict, Job, Record

ARTICLE = Record(1, "https://habr.com/ru/articles/1/")


@pytest.fixture
def jobs(tmp_path: Path) -> Jobs:
    initialize(tmp_path)
    Catalog(tmp_path).merge_batch([ARTICLE], "url")
    return Jobs(tmp_path)


def running(jobs: Jobs, mode: str = "process") -> Job:
    jobs.enqueue(1, mode)
    job = jobs.claim("a", 10, 10)
    assert job
    return job


def test_active_job_unique(jobs: Jobs) -> None:
    with connect(jobs.root, write=True) as db:
        db.execute("INSERT INTO jobs(article_id,mode,state) VALUES (1,'process','failed')")
        db.execute("INSERT INTO jobs(article_id,mode,state) VALUES (1,'process','retry_wait')")
        with pytest.raises(sqlite3.IntegrityError, match="UNIQUE"):
            db.execute("INSERT INTO jobs(article_id,mode) VALUES (1,'refresh')")


def test_enqueue_after_restart(jobs: Jobs) -> None:
    assert jobs.latest(1) is None
    job = jobs.enqueue(1)
    reopened = Jobs(jobs.root)
    assert reopened.enqueue(1) == reopened.latest(1) == job
    assert job.state == "queued" and job.attempts == 0


def test_legacy_error_survives_new_attempts(jobs: Jobs) -> None:
    catalog = Catalog(jobs.root)
    catalog.import_snapshot([replace(catalog.get(1), error="legacy: old error")])
    jobs.fail(running(jobs), "HTTP 503", 12)
    assert catalog.get(1).error == "legacy: old error"
    assert jobs.latest(1).error == "HTTP 503"
    jobs.complete(running(jobs, "retry"), ARTICLE, NEW_HTML, NEW_MD, 15)
    assert catalog.summary()["errors"] == 0
    with connect(jobs.root) as db:
        history = db.execute("SELECT error FROM archive_versions WHERE article_id=1").fetchone()
        assert history[0] == "legacy: old error"


def test_rebuild_requires_html(jobs: Jobs) -> None:
    with pytest.raises(Conflict, match="HTML"):
        jobs.enqueue(1, "rebuild")
    assert jobs.latest(1) is None


def test_concurrent_claim(jobs: Jobs) -> None:
    job = jobs.enqueue(1)
    start = Barrier(2, timeout=5)

    def claim(worker: str) -> bool:
        start.wait()
        return Jobs(jobs.root).claim(worker, 10, 5) is not None

    with ThreadPoolExecutor(2) as pool:
        assert sum(pool.map(claim, ["a", "b"])) == 1
    running = jobs.latest(1)
    assert running and running.id == job.id and running.token and running.state == "running"


def test_renew_until_expiry(jobs: Jobs) -> None:
    jobs.enqueue(1)
    job = jobs.claim("a", 10, 5)
    assert job
    jobs.renew(job, 14, 5)
    assert jobs.claim("b", 15, 5) is None
    with pytest.raises(Conflict):
        jobs.renew(job, 19, 5)
    other = jobs.claim("a", 19, 5)
    assert other and other.id == job.id and other.token != job.token


def test_permanent_failure(jobs: Jobs) -> None:
    job = jobs.checkpoint(running(jobs), "http", 11, attempt=True)
    jobs.fail(job, "HTTP 404", 12)
    failed = jobs.latest(1)
    assert failed and (failed.state, failed.stage, failed.error) == ("failed", "http", "HTTP 404")
    assert jobs.claim("b", 99, 5) is None
    article = Catalog(jobs.root).get(1)
    assert article and article.status == "waiting" and article.error == failed.error


def test_retry_wait_after_restart(jobs: Jobs) -> None:
    job = jobs.checkpoint(running(jobs), "http", 11, attempt=True)
    jobs.fail(job, "HTTP 503", 12, next_at=30)
    jobs = Jobs(jobs.root)
    waiting = jobs.enqueue(1)
    assert (waiting.id, waiting.state, waiting.next_at) == (job.id, "retry_wait", 30)
    assert jobs.claim("b", 29, 10) is None
    retry = jobs.claim("b", 30, 10)
    assert retry and retry.id == job.id and retry.attempts == 1 and retry.next_at == 0
    assert jobs.checkpoint(retry, "http", 31, attempt=True).attempts == 2


def test_shared_request_limit(jobs: Jobs) -> None:
    other = Jobs(jobs.root)
    with ThreadPoolExecutor(2) as pool:
        slots = pool.map(lambda store: store.reserve_request(10, 5), [jobs, other])
        assert sorted(slots) == [0, 15]
    assert other.reserve_request(14, 5) == 15
    assert jobs.request_after() == 15
    assert jobs.reserve_request(15, 5) == 0


def test_retry_after_never_shortens_pause(jobs: Jobs) -> None:
    jobs.defer_requests(40)
    Jobs(jobs.root).defer_requests(20)
    assert jobs.reserve_request(25, 5) == 40


def test_last_heartbeat(jobs: Jobs) -> None:
    assert jobs.last_seen() is None
    jobs.heartbeat(20)
    Jobs(jobs.root).heartbeat(19)
    assert jobs.last_seen() == 20


def test_job_counts(jobs: Jobs) -> None:
    jobs.fail(running(jobs), "HTTP 404", 11)
    jobs.enqueue(1)
    assert jobs.summary() == {
        "queued": 1,
        "failed": 1,
        "running": 0,
        "retry_wait": 0,
        "cancelled": 0,
        "succeeded": 0,
    }


HTML = Artifact("1/a.html", 1, "a" * 64)
MD = Artifact("1/a.md", 2, "b" * 64)
NEW_HTML = Artifact("1/b.html", 3, "c" * 64)
NEW_MD = Artifact("1/b.md", 4, "d" * 64)


def test_html_checkpoint_on_reclaim(jobs: Jobs) -> None:
    job = jobs.checkpoint(running(jobs), "convert", 11, html=HTML)
    assert job.html == HTML
    reclaimed = Jobs(jobs.root).claim("b", 20, 10)
    assert reclaimed and reclaimed.stage == "convert" and reclaimed.html == HTML
    article = Catalog(jobs.root).get(1)
    assert article and article.html == HTML and not article.md and article.status == "html"


def test_first_manual_checkpoint_and_retry(jobs: Jobs) -> None:
    jobs.enqueue(1, "refresh", html=HTML)
    job = jobs.claim("first", 10, 10)
    assert job and job.html_origin == "manual"
    job = jobs.checkpoint(job, "convert", 11, html=HTML)
    jobs.fail(job, "Pandoc", 12)
    article = Catalog(jobs.root).get(1)
    assert article and article.status == "html" and not article.manual_saved
    assert article.html_origin == "manual" and article.error == "Pandoc"
    assert Batches(jobs.root).preview().failed == (1,)
    retry = running(jobs, "retry")
    assert retry.html_origin == "manual" and retry.html == HTML
    jobs.complete(retry, ARTICLE, HTML, MD, 15)
    assert Catalog(jobs.root).get(1).manual_saved


def test_unknown_replacement_does_not_inherit_manual_origin(jobs: Jobs) -> None:
    catalog = Catalog(jobs.root)
    jobs.enqueue(1, "refresh", html=HTML)
    job = jobs.claim("first", 10, 10)
    jobs.complete(job, ARTICLE, HTML, MD, 11)
    assert catalog.get(1).manual_saved
    job = running(jobs, "refresh")
    jobs.checkpoint(job, "convert", 11, html=NEW_HTML)
    jobs.complete(job, ARTICLE, NEW_HTML, NEW_MD, 12)
    assert catalog.get(1).html_origin is None
    failed = running(jobs, "refresh")
    jobs.fail(failed, "HTTP 403", 11, source_failure=True)
    assert catalog.library().errors == {1}
    assert Batches(jobs.root).preview().failed == (1,)


def test_retry_reuses_refresh_checkpoint(jobs: Jobs) -> None:
    refresh = jobs.checkpoint(running(jobs, "refresh"), "http", 11, attempt=True)
    job = jobs.checkpoint(refresh, "convert", 12, html=HTML)
    jobs.fail(job, "Pandoc", 13)
    retry = Jobs(jobs.root).enqueue(1, "retry")
    assert retry.id != job.id and retry.mode == "refresh" and retry.attempts == 0
    assert retry.html == HTML
    assert jobs.claim("b", 14, 5) == jobs.latest(1)


def test_merge_on_publication(jobs: Jobs) -> None:
    job = running(jobs)
    catalog = Catalog(jobs.root)
    imported = Record(1, ARTICLE.url, "Из импорта", hubs=())
    catalog.merge_batch([imported], "json")
    parsed = Record(1, "https://habr.com/en/articles/1/", "Из HTML", "Автор", hubs=("Python",))
    jobs.complete(job, parsed, HTML, MD, 12)
    article = catalog.get(1)
    assert article and article.status == "saved" and (article.html, article.md) == (HTML, MD)
    assert article.record == Record(1, ARTICLE.url, "Из импорта", "Автор", hubs=())
    assert article.source == "url"
    finished = jobs.latest(1)
    assert finished and finished.state == "succeeded" and finished.token is None


def test_refresh_history(jobs: Jobs) -> None:
    jobs.complete(running(jobs), ARTICLE, HTML, MD, 11)
    fresh = jobs.enqueue(1, "refresh")
    assert fresh.html is None
    job = jobs.claim("b", 12, 10)
    assert job
    job = jobs.checkpoint(job, "convert", 13, html=NEW_HTML)
    jobs.fail(job, "Pandoc", 14)
    catalog = Catalog(jobs.root)
    previous = catalog.get(1)
    assert previous and previous.status == "saved" and previous.error == "Pandoc"
    assert (previous.html, previous.md) == (HTML, MD)
    jobs.enqueue(1, "retry")
    retry = jobs.claim("c", 15, 10)
    assert retry and retry.html == NEW_HTML
    jobs.complete(retry, ARTICLE, NEW_HTML, NEW_MD, 16)
    saved = catalog.get(1)
    assert saved and (saved.html, saved.md, saved.error) == (NEW_HTML, NEW_MD, None)
    with connect(jobs.root) as db:
        history = db.execute("""SELECT json_extract(html,'$.key'),json_extract(md,'$.key')
            FROM archive_versions WHERE article_id=1""").fetchall()
        assert list(map(tuple, history)) == [(HTML.key, MD.key)]


def test_old_owner_cannot_write_after_reclaim(jobs: Jobs) -> None:
    old = running(jobs)
    current = jobs.claim("b", 20, 10)
    assert current
    with pytest.raises(Conflict):
        jobs.complete(old, ARTICLE, HTML, MD, 21)
    with pytest.raises(Conflict):
        jobs.checkpoint(old, "convert", 21, html=HTML)
    with pytest.raises(Conflict):
        jobs.fail(old, "timeout", 21)
    with pytest.raises(Conflict):
        jobs.renew(old, 21, 30)
    assert jobs.latest(1) == current
    article = Catalog(jobs.root).get(1)
    assert article and article.status == "waiting" and not article.html


def test_rollback_publication(jobs: Jobs) -> None:
    jobs.complete(running(jobs), ARTICLE, HTML, MD, 11)
    catalog = Catalog(jobs.root)
    previous = catalog.get(1)
    jobs.enqueue(1, "refresh")
    claimed = jobs.claim("b", 12, 10)
    assert claimed
    job = jobs.checkpoint(claimed, "convert", 13, html=NEW_HTML, html_origin="auto")
    with connect(jobs.root, write=True) as db:
        db.execute("""CREATE TRIGGER stop_publish BEFORE UPDATE OF md ON articles
            BEGIN SELECT RAISE(ABORT,'stop'); END""")
    with pytest.raises(Conflict):
        jobs.complete(job, ARTICLE, NEW_HTML, NEW_MD, 14)
    assert jobs.latest(1) == job
    assert catalog.get(1) == previous
    with connect(jobs.root, write=True) as db:
        db.execute("DROP TRIGGER stop_publish")
        assert db.execute("SELECT count(*) FROM archive_versions").fetchone()[0] == 0
    resumed = Jobs(jobs.root).claim("c", 22, 10)
    assert resumed and resumed.html == NEW_HTML and resumed.html_origin == "auto"
    jobs.complete(resumed, ARTICLE, NEW_HTML, NEW_MD, 23)
    with pytest.raises(Conflict):
        jobs.complete(resumed, ARTICLE, NEW_HTML, NEW_MD, 24)
    current = catalog.get(1)
    assert current and current.md == NEW_MD and current.html == NEW_HTML
    assert current.html_origin == "auto"


def test_paused_batch_loses_lease(jobs: Jobs) -> None:
    batches = Batches(jobs.root)
    batch = batches.start()
    current = jobs.claim("a", 10, 10)
    assert current
    batches.control(batch, "pause")
    assert Jobs(jobs.root).claim("b", 20, 10) is None
    batches.control(batch, "resume")
    claimed = jobs.claim("b", 21, 10)
    assert claimed and claimed.id == current.id


def test_stopped_batch_lease_expiry(jobs: Jobs) -> None:
    batches = Batches(jobs.root)
    batch = batches.start()
    current = jobs.claim("a", 10, 10)
    assert current
    batches.control(batch, "stop")
    assert jobs.claim("b", 19, 10) is None
    assert jobs.latest(1) == current
    assert jobs.claim("b", 20, 10) is None
    assert jobs.summary()["cancelled"] == 1
    assert jobs.enqueue(1).id != current.id


def test_stop_does_not_leave_retry_wait(jobs: Jobs) -> None:
    batches = Batches(jobs.root)
    batch = batches.start()
    current = jobs.claim("a", 10, 10)
    assert current
    batches.control(batch, "stop")
    jobs.fail(current, "HTTP 503", 11, next_at=30)
    assert jobs.summary()["cancelled"] == 1
    assert batches.history()[0].state == "stopped"


def test_last_job_finishes_batch(jobs: Jobs) -> None:
    batches = Batches(jobs.root)
    batch = batches.start()
    current = jobs.claim("a", 10, 10)
    assert current
    batches.control(batch, "pause")
    jobs.complete(current, ARTICLE, HTML, MD, 11)
    assert batches.history()[0].state == "done"


def test_last_failure_finishes_batch(jobs: Jobs) -> None:
    batches = Batches(jobs.root)
    batches.start()
    current = jobs.claim("a", 10, 10)
    assert current
    jobs.fail(current, "HTTP 503", 11, next_at=12)
    assert batches.history()[0].state == "active"
    retry = jobs.claim("a", 12, 10)
    assert retry
    jobs.fail(retry, "HTTP 404", 13)
    assert batches.history()[0].state == "done"
