import os
import subprocess
import sys

import httpx
import pytest

from afterlink import worker
from afterlink.adapters import db
from afterlink.adapters.batches import Batches
from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.adapters.jobs import Jobs
from afterlink.catalog import parse_url
from afterlink.ports import Record


def run_once(root, **env):
    return subprocess.run(
        [sys.executable, "-m", "afterlink.worker", "--once"],
        capture_output=True,
        text=True,
        timeout=10,
        env=dict(os.environ, AFTERLINK_DATA_DIR=str(root), **env),
    )


def test_worker_idle_cli(tmp_path):
    db.initialize(tmp_path)
    result = run_once(tmp_path)
    assert result.returncode == 0, result.stderr
    assert "Обработчик запущен" in result.stderr
    assert "Очередь пуста" in result.stderr
    assert "Обработчик остановлен" in result.stderr


def test_batch_http_pause_is_not_an_empty_queue(tmp_path, caplog):
    db.initialize(tmp_path)
    catalog = Catalog(tmp_path)
    catalog.merge_batch([Record(42, URL)], "test")
    Batches(tmp_path).start()
    jobs = Jobs(tmp_path)
    jobs.defer_requests(104)
    caplog.set_level("INFO", logger="afterlink.worker")
    assert not execute(tmp_path, jobs, offline, now=100)
    assert "Пауза HTTP: ещё 4 с" in caplog.text
    assert "в очереди: 1" in caplog.text
    assert "Нет доступных заданий" not in caplog.text
    assert execute(tmp_path, jobs, now=104)
    assert jobs.latest(42).state == "succeeded"


def test_idle_heartbeat_once_per_minute(tmp_path, caplog):
    db.initialize(tmp_path)
    jobs = Jobs(tmp_path)
    jobs.defer_requests(130)
    caplog.set_level("INFO", logger="afterlink.worker")
    with httpx.Client() as client:
        runner = worker.Worker(Catalog(tmp_path), Files(tmp_path), jobs, client, lambda: now)
        for now in (100, 101, 159, 160):
            assert not runner.run_once()
            assert jobs.last_seen() == now
    assert caplog.messages == ["Очередь пуста", "Очередь пуста"]


def test_p01a_no_database(tmp_path):
    result = run_once(tmp_path)
    assert result.returncode != 0 and "make afterlink-migrate" in result.stderr
    assert not list(tmp_path.iterdir())


URL = "https://habr.com/ru/articles/42/"
PAGE = (
    b'<article data-article-id="42"><h1>Title</h1><div id="post-content-body">Body</div></article>'
)


@pytest.fixture
def queue(tmp_path):
    db.initialize(tmp_path)
    Catalog(tmp_path).merge_batch([Record(42, URL)], "test")
    jobs = Jobs(tmp_path)
    jobs.enqueue(42)
    return jobs


def test_p01a_refusal_without_pandoc(tmp_path, queue):
    queue.defer_requests(4_000_000_000)
    result = run_once(tmp_path, PATH=str(tmp_path))
    assert result.returncode != 0 and "Pandoc" in result.stderr
    assert queue.latest(42).state == "queued"


def test_p04_restart(tmp_path, queue, caplog):
    caplog.set_level("INFO", logger="afterlink.worker")
    now = 100.0
    requests = []

    def reply(request):
        requests.append(now)
        assert queue.latest(42).attempts == len(requests)
        if len(requests) == 1:
            return httpx.Response(429, headers={"Retry-After": "60"})
        if len(requests) == 2:
            raise httpx.ReadTimeout("timeout")
        return httpx.Response(503)

    def restart():
        with httpx.Client(transport=httpx.MockTransport(reply)) as client:
            return worker.Worker(
                Catalog(tmp_path), Files(tmp_path), Jobs(tmp_path), client, lambda: now
            ).run_once()

    assert restart()
    assert queue.latest(42).next_at == 160.0
    assert queue.reserve_request(159, 5) == 160.0
    now = 159.0
    assert not restart()
    now = 160.0
    assert restart()
    assert queue.latest(42).state == "retry_wait"
    now = queue.latest(42).next_at
    assert now > 160
    assert restart()
    assert queue.latest(42).state == "failed" and "503" in queue.latest(42).error
    assert not restart()
    assert requests == [100, 160, now]
    assert "HTTP 429" in caplog.text and "повтор через 60 с" in caplog.text
    assert "попытка 3/3" in caplog.text
    article = Catalog(tmp_path).get(42)
    assert article.checked_at == now and article.check_error == "HTTP 503"
    assert article.unavailable_since is None
    assert "Ошибка на этапе download: HTTP 503" in caplog.text
    assert URL not in caplog.text


def test_p04_no_attempt_while_throttled(tmp_path, queue):
    queue.defer_requests(160)
    with httpx.Client(
        transport=httpx.MockTransport(lambda req: pytest.fail("Early request"))
    ) as client:
        worker.Worker(Catalog(tmp_path), Files(tmp_path), queue, client, lambda: 100).run_once()
    job = queue.latest(42)
    assert job.attempts == 0 and job.state == "retry_wait" and job.next_at == 160
    assert not job.source_failure
    assert Catalog(tmp_path).get(42).checked_at is None


def response(request):
    return httpx.Response(200, headers={"content-type": "text/html; charset=UTF-8"}, content=PAGE)


def execute(root, jobs, reply=response, now=100):
    with httpx.Client(transport=httpx.MockTransport(reply)) as client:
        return worker.Worker(Catalog(root), Files(root), jobs, client, lambda: now).run_once()


def test_p02_publish(tmp_path, queue):
    assert execute(tmp_path, queue)
    job = queue.latest(42)
    assert job.state == "succeeded" and job.attempts == 1
    article = Catalog(tmp_path).get(42)
    assert article.status == "saved" and article.record.title == "Title"
    assert job.html_origin == article.html_origin == "auto"
    assert Files(tmp_path).open(article.html.key) == PAGE
    assert b"# Title" in Files(tmp_path).open(article.md.key)


def offline(request):
    pytest.fail("Unexpected HTTP")


def publish_manual(root, record, raw):
    db.initialize(root)
    Catalog(root).merge_batch([record], "test")
    jobs = Jobs(root)
    html = Files(root).put(record.id, "browser", "html", raw)
    jobs.enqueue(record.id, "refresh", html=html)
    assert execute(root, jobs, offline)
    article = Catalog(root).get(record.id)
    assert article.status == "saved" and article.html_origin == "manual"
    assert article.html == html and article.md
    return jobs, article


@pytest.mark.parametrize(
    ("response", "error", "source_failure"),
    [
        (httpx.Response(403), "HTTP 403", True),
        (httpx.Response(204), "HTTP 204", False),
        (httpx.Response(400), "HTTP 400", False),
        (httpx.Response(405), "HTTP 405", False),
        (httpx.Response(200, text="oops"), "Ожидался HTML", False),
        (httpx.Response(200, html=PAGE.decode().replace("42", "99")), "ID", False),
        (httpx.Response(302, headers={"location": "/ru/articles/99/"}), "переход", False),
    ],
)
def test_manual_refresh_failure(tmp_path, response, error, source_failure):
    jobs, before = publish_manual(tmp_path, Record(42, URL), PAGE)
    jobs.enqueue(42, "refresh")
    assert execute(tmp_path, jobs, lambda req: response, now=200)
    job = jobs.latest(42)
    assert job.state == "failed" and job.attempts == 1 and job.html is None
    assert job.source_failure is source_failure and error in job.error
    after = Catalog(tmp_path).get(42)
    assert after.checked_at == 200 and after.check_error == job.error
    assert after.unavailable_since == (200 if source_failure else None)
    assert after.error == (None if source_failure else job.error)
    assert after.status == "saved" and after.html_origin == "manual"
    assert after.html == before.html and after.md == before.md


@pytest.mark.parametrize("status", [429, 503, None])
def test_manual_refresh_exhausted(tmp_path, status):
    jobs, before = publish_manual(tmp_path, Record(42, URL), PAGE)
    jobs.enqueue(42, "refresh")

    def reply(request):
        if status is None:
            raise httpx.ReadTimeout("timeout")
        return httpx.Response(status)

    for attempt, now in enumerate((200, 300, 400), 1):
        assert execute(tmp_path, jobs, reply, now=now)
        job = jobs.latest(42)
        assert job.attempts == attempt and job.html is None
        assert job.state == ("failed" if attempt == 3 else "retry_wait")
        assert job.source_failure is (attempt == 3)
        assert job.error == (f"HTTP {status}" if status else "Таймаут сети")
        after = Catalog(tmp_path).get(42)
        assert after.checked_at == now and after.check_error == job.error
        assert after.unavailable_since is None and after.error is None
        assert after.status == "saved" and after.html_origin == "manual"
        assert after.html == before.html and after.md == before.md


@pytest.mark.parametrize("local", [False, True])
def test_paywall_is_source_failure_only_on_download(tmp_path, local):
    record = Record(*parse_url("https://medium.com/p/9f9e6005e9ed"))
    raw = f'<link rel="canonical" href="{record.url}"><article><h1>T</h1>Body</article>'.encode()
    preview = raw + b'<div class="paywall">Subscribe</div>'
    jobs, before = publish_manual(tmp_path, record, raw)
    html = Files(tmp_path).put(record.id, "preview", "html", preview) if local else None
    jobs.enqueue(record.id, "refresh", html=html)

    def reply(request):
        return httpx.Response(200, headers={"content-type": "text/html"}, content=preview)

    assert execute(tmp_path, jobs, offline if local else reply, now=200)
    job = jobs.latest(record.id)
    assert job.state == "failed" and "подписка" in job.error and job.html == html
    assert job.source_failure is not local
    after = Catalog(tmp_path).get(record.id)
    assert after.checked_at == after.unavailable_since == (None if local else 200)
    assert after.check_error == (None if local else job.error)
    assert after.error == (job.error if local else None)
    assert after.status == "saved" and after.html_origin == "manual"
    assert after.html == before.html and after.md == before.md


def test_restart_after_last_check_cannot_infer_source_failure(tmp_path):
    jobs, before = publish_manual(tmp_path, Record(42, URL), PAGE)
    jobs.enqueue(42, "refresh")
    job = jobs.claim("interrupted", 200, 60)
    for _ in range(worker.MAX_ATTEMPTS):
        job = jobs.checkpoint(job, "download", 201, attempt=True)
    jobs.record_check(job, 202, "HTTP 403", unavailable=True)
    assert execute(tmp_path, jobs, offline, now=300)
    failed = jobs.latest(42)
    assert failed.state == "failed" and not failed.source_failure
    after = Catalog(tmp_path).get(42)
    assert after.check_error == "HTTP 403" and after.unavailable_since == 202
    assert after.error == failed.error == "Исчерпаны попытки загрузки"
    assert after.html == before.html and after.md == before.md


def test_p06_retry_conversion(tmp_path, queue, monkeypatch):
    binary = tmp_path / "pandoc"
    binary.write_text("#!/bin/sh\nexit 9\n")
    binary.chmod(0o700)
    with monkeypatch.context() as env:
        env.setenv("PATH", str(tmp_path))
        assert execute(tmp_path, queue)
    failed = queue.latest(42)
    assert failed.state == "failed" and failed.stage == "convert" and "Pandoc" in failed.error
    assert not failed.source_failure and failed.html_origin == "auto"
    assert Files(tmp_path).open(failed.html.key) == PAGE
    queue.enqueue(42, "retry")
    assert execute(tmp_path, queue, offline, now=200)
    assert queue.latest(42).state == "succeeded"
    article = Catalog(tmp_path).get(42)
    assert article.html == failed.html and article.html_origin == "auto"


@pytest.mark.parametrize("mode", ["process", "rebuild"])
def test_p06_reuse(tmp_path, queue, mode):
    execute(tmp_path, queue)
    before = Catalog(tmp_path).get(42)
    queue.enqueue(42, mode)
    assert execute(tmp_path, queue, offline, now=200)
    after = Catalog(tmp_path).get(42)
    assert before.html == after.html and before.md != after.md
    assert queue.latest(42).attempts == 0


def test_manual_rebuild_then_network_refresh(tmp_path):
    jobs, before = publish_manual(tmp_path, Record(42, URL), PAGE)
    jobs.enqueue(42, "rebuild")
    assert execute(tmp_path, jobs, offline, now=200)
    rebuilt = Catalog(tmp_path).get(42)
    assert rebuilt.html == before.html and rebuilt.md != before.md
    assert jobs.latest(42).html_origin == rebuilt.html_origin == "manual"
    jobs.enqueue(42, "refresh")
    assert execute(tmp_path, jobs, now=300)
    current = Catalog(tmp_path).get(42)
    assert current.html != before.html and current.html.sha256 == before.html.sha256
    assert jobs.latest(42).html_origin == current.html_origin == "auto"


def test_p06_failed_refresh(tmp_path, queue):
    execute(tmp_path, queue)
    before = Catalog(tmp_path).get(42)
    queue.enqueue(42, "refresh")
    execute(tmp_path, queue, lambda req: httpx.Response(404), now=200)
    latest = queue.latest(42)
    assert latest.state == "failed" and latest.attempts == 1 and "404" in latest.error
    after = Catalog(tmp_path).get(42)
    assert latest.source_failure and after.error == latest.error
    assert after.status == "saved" and after.html == before.html and after.md == before.md
    assert Files(tmp_path).open(after.html.key) == PAGE and Files(tmp_path).open(after.md.key)


def test_p01a_cached_cli(tmp_path, queue):
    execute(tmp_path, queue)
    job = queue.enqueue(42, "rebuild")
    result = run_once(tmp_path)
    assert result.returncode == 0, result.stderr
    done = queue.latest(42)
    assert done.id == job.id and done.attempts == 0 and done.state == "succeeded"
    assert f"job={job.id} article=42" in result.stderr
    assert "Сохранённый HTML" in result.stderr and "Pandoc" in result.stderr
    assert "Готово" in result.stderr and "Markdown" in result.stderr
    assert not any(value in result.stderr for value in (URL, "Title", "Body", done.html.key))


def test_p01c_stop_between_jobs(tmp_path, queue):
    execute(tmp_path, queue)
    queue.enqueue(42, "rebuild")
    Catalog(tmp_path).merge_batch([Record(43, URL.replace("42", "43"))], "test")
    queue.enqueue(43)
    queue.defer_requests(4_000_000_000)
    binary = tmp_path / "pandoc"
    binary.write_text(f"""#!{sys.executable}
import os, signal, sys
if '--version' not in sys.argv:
    os.kill(os.getppid(), signal.SIGINT)
    print('# Title')
""")
    binary.chmod(0o700)
    result = subprocess.run(
        [sys.executable, "-m", "afterlink.worker"],
        timeout=10,
        env=dict(os.environ, AFTERLINK_DATA_DIR=str(tmp_path), PATH=str(tmp_path)),
        capture_output=True,
    )
    assert result.returncode == 0, result.stderr
    assert queue.latest(42).state == "succeeded" and queue.latest(43).state == "queued"


def test_p07_stop_stuck_pandoc(tmp_path, queue):
    execute(tmp_path, queue)
    queue.enqueue(42, "rebuild")
    binary = tmp_path / "pandoc"
    pid_path = tmp_path / "child.pid"
    binary.write_text(f"""#!{sys.executable}
import os, signal, sys
if '--version' not in sys.argv:
    with open({str(pid_path)!r}, 'w') as f:
        f.write(str(os.getpid()))
    os.kill(os.getppid(), signal.SIGTERM)
    signal.pause()
""")
    binary.chmod(0o700)
    try:
        result = run_once(tmp_path, PATH=str(tmp_path))
        assert result.returncode == 0, result.stderr
        assert queue.latest(42).state == "running"
        with pytest.raises(ProcessLookupError):
            os.kill(int(pid_path.read_text()), 0)
    finally:
        if pid_path.exists():
            try:
                os.kill(int(pid_path.read_text()), 9)
            except ProcessLookupError:
                pass


def test_p05_renew_during_download(tmp_path, queue, monkeypatch):
    from threading import Event

    monkeypatch.setattr(worker, "RENEW_INTERVAL", 0.01)
    now = 100.0
    renewed = Event()
    heartbeat = queue.heartbeat

    def notify_after_commit(timestamp):
        heartbeat(timestamp)
        if timestamp == 150.0:
            renewed.set()

    monkeypatch.setattr(queue, "heartbeat", notify_after_commit)

    def reply(request):
        nonlocal now
        now = 150.0
        assert renewed.wait(timeout=2), "No heartbeat during processing"
        assert queue.last_seen() == now
        now = 170.0
        assert Jobs(tmp_path).claim("competitor", now, 60) is None
        return response(request)

    with httpx.Client(transport=httpx.MockTransport(reply)) as client:
        worker.Worker(Catalog(tmp_path), Files(tmp_path), queue, client, lambda: now).run_once()
    assert queue.latest(42).state == "succeeded"


@pytest.mark.parametrize("bad", ["damage", "missing"])
def test_p07_bad_source(tmp_path, queue, bad):
    execute(tmp_path, queue)
    article = Catalog(tmp_path).get(42)
    source = tmp_path / "target" / article.html.key
    if bad == "damage":
        source.write_bytes(PAGE.replace(b"Body", b"Fake"))
    else:
        source.unlink()
    queue.enqueue(42, "rebuild")
    execute(tmp_path, queue, offline, now=200)
    latest = queue.latest(42)
    assert latest.state == "failed" and "Обновите статью с сайта" in latest.error
    assert Catalog(tmp_path).get(42).status == "check"
    assert Files(tmp_path).open(article.md.key)


def test_p03_malformed_page_does_not_stop_queue(tmp_path, queue):
    execute(
        tmp_path,
        queue,
        lambda req: httpx.Response(200, headers={"content-type": "text/html"}, content=b"\xff"),
    )
    latest = queue.latest(42)
    assert latest.state == "failed" and latest.next_at == 0 and "HTML" in latest.error
    assert Catalog(tmp_path).get(42).html is None


def test_p07_publication_rollback(tmp_path, queue):
    from afterlink.ports import StorageError

    with db.connect(tmp_path, write=True) as conn:
        conn.execute("""CREATE TRIGGER interrupt BEFORE UPDATE OF state ON jobs
            WHEN NEW.state='succeeded' BEGIN SELECT RAISE(ABORT, 'disk full'); END""")
    with pytest.raises(StorageError):
        execute(tmp_path, queue)
    partial = Catalog(tmp_path).get(42)
    assert partial.status == "html" and partial.md is None
    assert queue.latest(42).html_origin == partial.html_origin == "auto"
    assert Files(tmp_path).open(partial.html.key) == PAGE
    assert queue.latest(42).state == "running"
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("DROP TRIGGER interrupt")
    assert execute(tmp_path, queue, offline, now=200)
    assert queue.latest(42).state == "succeeded"
    assert not execute(tmp_path, queue, offline, now=300)
    published = Catalog(tmp_path).get(42)
    assert published.html == partial.html and published.html_origin == "auto"


def test_p07_storage_failure_stops_worker(tmp_path, queue):
    execute(tmp_path, queue)
    original = Catalog(tmp_path).get(42)
    queue.enqueue(42, "rebuild")
    Catalog(tmp_path).merge_batch([Record(43, URL.replace("42", "43"))], "test")
    queue.enqueue(43)
    queue.defer_requests(4_000_000_000)
    binary = tmp_path / "pandoc"
    binary.write_text(f"""#!{sys.executable}
import sys
from pathlib import Path
if '--version' not in sys.argv:
    directory = Path({str(tmp_path)!r}) / 'target'
    directory.rename(directory.with_name('offline'))
    directory.touch()
    print('# Title')
""")
    binary.chmod(0o700)
    result = subprocess.run(
        [sys.executable, "-m", "afterlink.worker"],
        timeout=10,
        env=dict(os.environ, AFTERLINK_DATA_DIR=str(tmp_path), PATH=str(tmp_path)),
        capture_output=True,
        text=True,
    )
    assert result.returncode != 0 and "архива" in result.stderr
    assert queue.latest(42).state == "running" and queue.latest(43).state == "queued"
    (tmp_path / "target").unlink()
    (tmp_path / "offline").rename(tmp_path / "target")
    assert Catalog(tmp_path).get(42).md == original.md
    assert execute(tmp_path, queue, offline, now=queue.latest(42).lease_until + 1)
    assert queue.latest(42).state == "succeeded"


def test_p04_unusable_retry_after(tmp_path, queue):
    execute(tmp_path, queue, lambda req: httpx.Response(429, headers={"Retry-After": "9" * 40}))
    assert 105 <= queue.latest(42).next_at <= 107


def test_p06_retry_refresh(tmp_path, queue, monkeypatch):
    execute(tmp_path, queue)
    original = Catalog(tmp_path).get(42)
    queue.enqueue(42, "refresh")
    binary = tmp_path / "pandoc"
    binary.write_text("#!/bin/sh\nexit 9\n")
    binary.chmod(0o700)
    newer = PAGE.replace(b"Title", b"New title").replace(b"Body", b"Changed")
    with monkeypatch.context() as env:
        env.setenv("PATH", str(tmp_path))

        def updated(request):
            return httpx.Response(200, headers={"content-type": "text/html"}, content=newer)

        execute(tmp_path, queue, updated, now=200)
    failed = queue.latest(42)
    assert failed.state == "failed" and failed.html != original.html
    assert Catalog(tmp_path).get(42).record.title == original.record.title == "Title"
    assert Catalog(tmp_path).get(42).html == original.html
    assert Catalog(tmp_path).get(42).md == original.md
    queue.enqueue(42, "retry")
    execute(tmp_path, queue, offline, now=300)
    current = Catalog(tmp_path).get(42)
    assert current.record.title == "New title"
    assert current.html == failed.html and b"Changed" in Files(tmp_path).open(current.md.key)
    assert current.checked_at == 200 and current.check_error is None


def test_p04_redirect_throttle(tmp_path, queue, monkeypatch):
    now = 100.0
    requests = []

    def reply(request):
        requests.append((str(request.url), now))
        if len(requests) == 1:
            return httpx.Response(301, headers={"location": "/en/articles/42/"})
        return response(request)

    def advance(delay):
        nonlocal now
        now += delay

    monkeypatch.setattr(worker, "sleep", advance)
    with httpx.Client(transport=httpx.MockTransport(reply)) as client:
        worker.Worker(Catalog(tmp_path), Files(tmp_path), queue, client, lambda: now).run_once()
    assert requests == [(URL, 100.0), ("https://habr.com/en/articles/42/", now)]
    assert 104.2 <= now <= 106 and queue.latest(42).attempts == 1
    assert queue.latest(42).state == "succeeded"
