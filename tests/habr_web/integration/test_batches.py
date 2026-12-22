from dataclasses import replace

import pytest

from habr_web.adapters import db
from habr_web.adapters.batches import Batches
from habr_web.adapters.catalog import Catalog
from habr_web.adapters.files import Files
from habr_web.adapters.jobs import Jobs
from habr_web.ports import Conflict, Record


def add(root, *ids):
    Catalog(root).merge_batch(
        [Record(i, f"https://habr.com/ru/articles/{i}/") for i in ids], "json"
    )


def complete(root, job, now=102):
    article_id = job.article_id
    record = Catalog(root).get(article_id).record
    html = Files(root).put(article_id, "test", "html", b"<p>local</p>")
    md = Files(root).put(article_id, "test", "md", b"local")
    Jobs(root).complete(job, record, html, md, now)


@pytest.fixture
def queue(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 15, 16, 17, 11, 14, 10)
    worker = Jobs(tmp_path)
    worker.enqueue(16)
    complete(tmp_path, worker.claim("one", 100, 10))
    worker.enqueue(14, "refresh")
    failed = worker.claim("one", 103, 10)
    html = Files(tmp_path).put(14, "test", "html", b"<p>cached</p>")
    worker.checkpoint(failed, "convert", 104, html=html)
    worker.fail(failed, "Pandoc", 105)
    worker.enqueue(17)
    return Batches(tmp_path)


def test_no_batch_churn_during_http_pause(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 1, 2, 3)
    catalog = Catalog(tmp_path)
    cached = Files(tmp_path).put(2, "cached", "html", b"local")
    catalog.import_snapshot([replace(catalog.get(2), status="html", html=cached)])
    Batches(tmp_path).start()
    jobs = Jobs(tmp_path)
    jobs.defer_requests(160)
    assert jobs.claim("first", 100, 30).article_id == 2
    assert jobs.claim("second", 101, 30) is None
    assert jobs.latest(1).state == jobs.latest(3).state == "queued"
    assert jobs.claim("second", 160, 30).article_id == 1


def test_first_two_waiting(queue, tmp_path):
    batch = queue.start(limit=2)
    add(tmp_path, 19)
    (report,) = queue.history()
    assert report.id == batch
    assert [j.article_id for j in report.jobs] == [15, 11]


def test_all_waiting(queue, tmp_path):
    add(tmp_path, 19, 20)
    catalog = Catalog(tmp_path)
    catalog.record_verification(19, "check")
    catalog.import_snapshot([replace(catalog.get(20), error="old")])
    preview = queue.preview()
    assert preview.ids == (15, 11, 10)
    assert preview.excluded == {"saved": 1, "busy": 1, "check": 1, "failed": 2}
    assert preview.failed == (14, 20)
    queue.start()
    assert tuple(j.article_id for j in queue.history()[0].jobs) == preview.ids


def test_retry_selected(queue, tmp_path):
    add(tmp_path, 19)
    catalog = Catalog(tmp_path)
    catalog.import_snapshot([replace(catalog.get(19), error="old")])
    old = Jobs(tmp_path).latest(14)
    batch = queue.start(retry=(14,))
    new = Jobs(tmp_path).latest(14)
    assert old.state == "failed" and new.state == "queued" and new.batch_id == batch
    assert old.id != new.id and new.mode == "refresh" and new.html == old.html
    assert queue.preview().failed == (19,)


def test_pause_resume(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 22, 23)
    batches = Batches(tmp_path)
    batch = batches.start()
    first = Jobs(tmp_path).claim("first", 100, 10)
    batches.control(batch, "pause")
    complete(tmp_path, first)
    worker = Jobs(tmp_path)
    assert worker.claim("second", 103, 10) is None
    Batches(tmp_path).control(batch, "resume")
    assert worker.claim("second", 104, 10).article_id == 23


def test_stop_and_requeue(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 22, 23, 24)
    batches = Batches(tmp_path)
    batch = batches.start()
    worker = Jobs(tmp_path)
    worker.fail(worker.claim("first", 100, 10), "temporary", 101, next_at=150)
    current = worker.claim("first", 102, 10)
    batches.control(batch, "pause")
    batches.control(batch, "stop")
    complete(tmp_path, current, 103)
    assert Files(tmp_path).open(Catalog(tmp_path).get(23).md.key) == b"local"
    assert worker.latest(22).state == worker.latest(24).state == "cancelled"
    assert Batches(tmp_path).preview().ids == (22, 24)
    with pytest.raises(Conflict):
        batches.control(batch, "resume")
    assert batches.start() != batch


def test_restart_partial_result(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 22, 23, 24)
    batch = Batches(tmp_path).start()
    worker = Jobs(tmp_path)
    complete(tmp_path, worker.claim("first", 100, 10))
    stale = worker.claim("first", 103, 10)
    html = Files(tmp_path).put(23, "test", "html", b"<p>cached</p>")
    worker.checkpoint(stale, "convert", 104, html=html)
    worker = Jobs(tmp_path)
    retry = worker.claim("second", 114, 10)
    assert retry.article_id == 23 and retry.html == html and retry.stage == "convert"
    worker.fail(retry, "Pandoc", 115)
    complete(tmp_path, worker.claim("second", 116, 10), 117)
    assert worker.claim("second", 118, 10) is None
    (report,) = Batches(tmp_path).history()
    assert report.id == batch
    assert report.counts == {"succeeded": 2, "failed": 1}
    assert report.jobs[1].error == "Pandoc"
    assert report.result == "Частичный успех"
