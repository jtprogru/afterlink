import os
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor
from dataclasses import replace
from datetime import datetime

import pytest
from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink.adapters import db
from afterlink.adapters.batches import Batches
from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.adapters.jobs import Jobs
from afterlink.app import create_app
from afterlink.ports import Conflict, Record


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
    report, *previous = queue.history()
    assert [b.kind for b in previous] == ["single"] * 3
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


def test_manual_error_without_retry_candidate(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 1)
    catalog, jobs, batches = Catalog(tmp_path), Jobs(tmp_path), Batches(tmp_path)
    files = Files(tmp_path)
    catalog.import_snapshot(
        [
            replace(
                catalog.get(1),
                status="saved",
                html_origin="manual",
                error="unknown",
                html=files.put(1, "browser", "html", b"html"),
                md=files.put(1, "browser", "md", b"md"),
            )
        ]
    )
    jobs.enqueue(1, "refresh")
    jobs.fail(jobs.claim("worker", 10, 30), "HTTP 403", 11, source_failure=True)
    assert catalog.get(1).error == "unknown" and catalog.library().errors == {1}
    assert jobs.retry_candidate(1) is None
    assert batches.preview().failed == batches.preview().ids == ()
    with pytest.raises(Conflict):
        batches.start(retry=(1,))
    with pytest.raises(Conflict):
        jobs.enqueue(1, "retry")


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


def test_timer_only_new(tmp_path):
    db.initialize(tmp_path)
    add(tmp_path, 22, 23)
    batches = Batches(tmp_path)
    assert batches.schedule() is None
    assert batches.tick(100).reason == "disabled"
    batches.enable(1, "UTC", 2, 100)
    add(tmp_path, 24, 26, 25)
    assert batches.tick(159).reason == "early"
    run = batches.tick(160)
    assert run.reason == "scheduled"
    (report,) = batches.history()
    assert run.batch_id == report.id
    assert [j.article_id for j in report.jobs] == [24, 26]
    assert report.counts == {"queued": 2}
    worker = Jobs(tmp_path)
    complete(tmp_path, worker.claim("one", 161, 10), 162)
    complete(tmp_path, worker.claim("one", 163, 10), 164)
    add(tmp_path, 22, 23)
    batches.tick(220)
    assert [j.article_id for j in batches.history()[0].jobs] == [25]
    assert Jobs(tmp_path).latest(22) is None


def test_timer_overlap(tmp_path):
    db.initialize(tmp_path)
    batches = Batches(tmp_path)
    batches.enable(1, "UTC", 1, 100)
    add(tmp_path, 22, 23)
    with ThreadPoolExecutor(max_workers=2) as pool:
        runs = list(pool.map(batches.tick, [160, 160]))
    assert {r.reason for r in runs} == {"early", "scheduled"}
    (first,) = batches.runs()
    assert batches.tick(220).reason == "overlap"
    batches.control(first.batch_id, "pause")
    assert batches.tick(280).reason == "overlap"
    batches.control(first.batch_id, "stop")
    assert batches.tick(340).reason == "scheduled"
    assert batches.history()[0].jobs[0].article_id == 23


def test_timer_rollback(tmp_path):
    db.initialize(tmp_path)
    batches = Batches(tmp_path)
    batches.enable(1, "UTC", 2, 100)
    add(tmp_path, 22, 23)
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("""CREATE TRIGGER stop BEFORE UPDATE ON schedules
            BEGIN SELECT RAISE(ABORT,'stop'); END""")
    with pytest.raises(Conflict):
        batches.tick(160)
    assert batches.history() == []
    assert batches.schedule().next_at == 160
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("DROP TRIGGER stop")
    batches.tick(160)
    assert [j.article_id for j in batches.history()[0].jobs] == [22, 23]


def test_timer_catchup(tmp_path):
    start = datetime.fromisoformat("2026-03-29T00:30:00+00:00").timestamp()
    db.initialize(tmp_path)
    batches = Batches(tmp_path)
    batches.enable(60, "Europe/Berlin", 1, start)
    add(tmp_path, 22, 23)
    assert batches.schedule().local_time == "29.03.2026 03:30:00 +0200"
    run = batches.tick(start + 3 * 3600 + 5)
    assert run.reason == "catchup"
    assert batches.schedule().next_at == start + 4 * 3600
    assert batches.tick(start + 3 * 3600 + 10).reason == "early"
    assert len(batches.history()[0].jobs) == 1
    batches.disable()
    assert batches.tick(start + 4 * 3600).reason == "disabled"
    assert batches.runs() == [run]


def test_timer_cli(tmp_path):
    db.initialize(tmp_path)
    batches = Batches(tmp_path)
    batches.enable(1, "UTC", 1, 100)
    add(tmp_path, 22, 23)
    cmd = [
        "uv",
        "run",
        "--locked",
        "python",
        "-m",
        "afterlink.scheduler",
        "--at",
        "1970-01-01T03:02:40+03:00",
    ]
    env = dict(os.environ, AFTERLINK_DATA_DIR=str(tmp_path))
    result = subprocess.run(cmd, env=env, check=True, capture_output=True, text=True, timeout=10)
    assert "№1" in result.stdout
    assert Jobs(tmp_path).latest(22).state == "queued"
    assert Jobs(tmp_path).latest(22).attempts == 0
    assert Jobs(tmp_path).latest(23) is None


def test_new_arrivals_never_expand_a_previewed_batch(tmp_path):
    with TestClient(create_app(tmp_path), follow_redirects=False) as client:
        add(tmp_path, 22, 23)
        preview = BeautifulSoup(client.get("/processing").text, "html.parser")
        start = preview.select_one('form[action="/processing/batches"]')
        form = {i["name"]: i["value"] for i in start.select("input")}
        add(tmp_path, 24)
        assert client.post("/processing/batches", data=form).status_code == 303
        assert Jobs(tmp_path).latest(24) is None
        assert Jobs(tmp_path).summary()["queued"] == 2


def test_processing_refresh_skips_unchanged_history(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        add(tmp_path, 22)
        batches = Batches(tmp_path)
        batch_id = batches.start(1)
        first = client.get("/processing")
        headers = {"If-None-Match": first.headers["etag"]}
        same = client.get("/processing", headers=headers)
        assert same.status_code == 304 and not same.content
        batches.control(batch_id, "pause")
        changed = client.get("/processing", headers=headers)
        assert changed.status_code == 200 and "Продолжить" in changed.text
        assert changed.headers["etag"] != first.headers["etag"]
        assert "На паузе" in client.get("/catalog").text
        assert "На паузе" in client.get("/articles/22").text


def test_processing_title_before_conversion_finishes(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        add(tmp_path, 22)
        Batches(tmp_path).start()
        jobs = Jobs(tmp_path)
        job = jobs.claim("worker", 100, 30)
        first = client.get("/processing")
        assert BeautifulSoup(first.text, "html.parser").select_one("#job-1").text == "Статья №22"
        html = Files(tmp_path).put(22, "test", "html", b"local")
        title = "Про <HTML> и Markdown"
        details = replace(Catalog(tmp_path).get(22).record, title=title)
        jobs.checkpoint(job, "convert", 101, html=html, details=details)
        changed = client.get("/processing", headers={"If-None-Match": first.headers["etag"]})
        assert changed.status_code == 200
        page = BeautifulSoup(changed.text, "html.parser")
        assert page.select_one("#running-22").text == title
        assert page.select_one("#batches #job-1").text == title
        assert "Конвертация в Markdown" in page.select_one("#batches").text
        jobs.fail(job, "Pandoc", 102)
        page = BeautifulSoup(client.get("/processing").text, "html.parser")
        assert title in page.select_one("#retries label").text
        assert page.select_one("#job-1").text == title


def test_individual_jobs_in_processing(queue, tmp_path):
    queue.start(1)
    jobs = Jobs(tmp_path)
    jobs.enqueue(11)
    with TestClient(create_app(tmp_path)) as client:
        page = BeautifulSoup(client.get("/processing").text, "html.parser")
        assert not page.select("#individual")
        cards = page.select("#batches > .batch")
        assert [c.select_one("a")["href"] for c in cards] == [
            "/articles/11",
            "/articles/15",
            "/articles/17",
            "/articles/14",
            "/articles/16",
        ]
        assert all(c.select_one("progress")["max"] == "1" for c in cards)
        assert [c for c in cards if "Точечная обработка вручную" not in c.text] == [cards[1]]
        assert "Партия №" in cards[1].text
        assert "В очереди" in cards[2].select_one("#job-3").parent.text
        failed = cards[3].select_one("#job-2").parent.text
        assert "Обновление с сайта" in failed and "Pandoc" in failed
        assert "Выполнено" in cards[4].select_one("#job-1").parent.text
        jobs.fail(jobs.claim("worker", 100, 30), "HTTP 503", 101, next_at=160)
        page = BeautifulSoup(client.get("/processing").text, "html.parser")
        retry = page.select_one("#batch-3 #job-3").parent.text
        assert "HTTP 503" in retry and "Повтор: 01.01.1970 00:02 UTC" in retry


def test_single_controls_do_not_block_schedule(tmp_path):
    with TestClient(create_app(tmp_path), follow_redirects=False) as client:
        add(tmp_path, 1)
        jobs, batches = Jobs(tmp_path), Batches(tmp_path)
        single = jobs.enqueue(1)
        assert jobs.enqueue(1) == single and len(batches.history()) == 1
        page = BeautifulSoup(client.get("/processing").text, "html.parser")
        form = page.select_one("#batch-1 form")
        csrf = {"csrf": form.select_one("[name=csrf]")["value"]}
        assert client.post(form["action"], data=csrf).status_code == 303
        assert jobs.claim("worker", 100, 30) is None
        batches.enable(1, "UTC", 1, 100)
        add(tmp_path, 2)
        assert batches.tick(160).reason == "scheduled"
        assert client.post("/processing/batches/1/resume", data=csrf).status_code == 303
        assert client.post(form.select_one("#stop-1")["formaction"], data=csrf).status_code == 303
        assert jobs.latest(1).state == "cancelled"
        assert jobs.claim("worker", 161, 30).article_id == 2


def test_older_unbatched_jobs_keep_their_place(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        add(tmp_path, 1, 2, 3)
        with db.connect(tmp_path, write=True) as conn:
            conn.execute("INSERT INTO jobs(article_id,mode,state) VALUES(1,'process','failed')")
        Batches(tmp_path).start()
        page = BeautifulSoup(client.get("/processing").text, "html.parser")
        bulk, older = page.select("#batches > .batch")
        assert len(bulk.select("li")) == 2 and bulk.select_one("form")
        assert older.select_one("#job-1") and not older.select_one("form")
        assert "Точечная обработка вручную" in older.text
        assert "Завершена с ошибками" in older.text
        assert bulk["id"] != older["id"]


def test_processing_page(tmp_path):
    client = TestClient(create_app(tmp_path), follow_redirects=False)
    add(tmp_path, 22, 23, 24)
    page = client.get("/processing?limit=2")
    assert page.status_code == 200
    assert "В партию войдут: 2" in page.text
    assert "4.2–6" in page.text
    csrf = BeautifulSoup(page.text, "html.parser").select_one("[name=csrf]")["value"]
    assert client.post("/processing/batches").status_code == 403
    form = {"limit": "2", "csrf": csrf}
    assert client.post("/processing/batches", data=form).status_code == 303
    assert "В очереди: 2" in client.get("/processing").text
    for action in ("pause", "resume", "stop"):
        url = f"/processing/batches/1/{action}"
        assert client.post(url, data=form).status_code == 303
    assert "Остановлена пользователем" in client.get("/processing").text


def test_schedule_page(tmp_path):
    client = TestClient(create_app(tmp_path), follow_redirects=False)
    add(tmp_path, 22)
    page = client.get("/processing?period=10&zone=Europe/Moscow&cap=5")
    assert "Ближайший запуск" in page.text
    assert "Сейчас попадут: 0" in page.text
    csrf = BeautifulSoup(page.text, "html.parser").select_one("[name=csrf]")["value"]
    opts = {"period": "10", "zone": "Europe/Moscow", "cap": "5"}
    assert client.post("/processing/schedule", data=opts).status_code == 403
    assert client.post("/processing/schedule", data={**opts, "csrf": csrf}).status_code == 303
    schedule = Batches(tmp_path).schedule()
    assert schedule.local_time in client.get("/processing").text
    add(tmp_path, 24)
    Batches(tmp_path).tick(schedule.next_at)
    worker = Jobs(tmp_path)
    worker.fail(worker.claim("one", schedule.next_at, 30), "HTTP 404", schedule.next_at + 1)
    assert client.post("/processing/schedule/disable", data={"csrf": csrf}).status_code == 303
    page = client.get("/processing").text
    assert "Расписание выключено" in page
    assert "Запуск по расписанию" in page
    journal = (
        BeautifulSoup(page, "html.parser").find("h2", string="Журнал запусков").find_next("ul")
    )
    assert "Поступления: 2–2" in journal.text and "Ошибок: 1" in journal.text
    assert "Задание №1" in page and "Статья №24" in page and "Партия №1" in page
    assert "habr.com" not in page


def test_activity_and_retry(queue, tmp_path):
    client = TestClient(create_app(tmp_path), follow_redirects=False)
    worker = Jobs(tmp_path)
    worker.heartbeat(100)
    worker.defer_requests(time.time() + 60)
    worker.fail(worker.claim("first", 100, 10), "HTTP 503", 101, next_at=160)
    page = client.get("/processing")
    assert "Лимит запросов" in page.text
    assert "Ближайшая попытка: 01.01.1970 00:02 UTC" in page.text
    csrf = BeautifulSoup(page.text, "html.parser").select_one("[name=csrf]")["value"]
    form = {"mode": "retry", "csrf": csrf}
    assert client.post("/processing/batches", data=form).status_code == 422
    assert client.post("/processing/batches", data={**form, "retry": 14}).status_code == 303
    assert worker.latest(14).html.key == "14/test.html"
    assert "Задание №4" in client.get("/articles/14").text
    assert "В очереди" in client.get("/articles/14").text


def test_invalid_limits_do_not_start(queue, tmp_path):
    before = queue.history()
    with pytest.raises(Conflict):
        queue.start(-1)
    client = TestClient(create_app(tmp_path), follow_redirects=False)
    page = client.get("/processing")
    csrf = BeautifulSoup(page.text, "html.parser").select_one("[name=csrf]")["value"]
    assert client.post("/processing/batches", data={"limit": "0", "csrf": csrf}).status_code == 422
    opts = {"period": "1", "zone": "../UTC", "cap": "2", "csrf": csrf}
    assert client.post("/processing/schedule", data=opts).status_code == 409
    assert queue.history() == before and queue.schedule() is None
