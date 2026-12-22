import os
import shutil
import signal
import socket
import subprocess
import time
from contextlib import contextmanager, suppress
from dataclasses import replace

from bs4 import BeautifulSoup

from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.adapters.jobs import Jobs
from afterlink.ports import Record


def prepare(root):
    catalog = Catalog(root)
    catalog.merge_batch([Record(17, "https://habr.com/ru/articles/17/")], "legacy")
    raw = (
        b'<article data-article-id="17"><h1>Local</h1>'
        b'<div id="post-content-body">Archive</div></article>'
    )
    html = Files(root).put(17, "cached", "html", raw)
    catalog.import_snapshot([replace(catalog.get(17), html=html, status="html")])
    return Jobs(root).enqueue(17, "rebuild")


def test_offline_worker_without_web(server, tmp_path, port):
    with server():
        initial = prepare(tmp_path)
    with socket.create_server(("127.0.0.1", port)):
        command = [
            "make",
            "afterlink-worker-once",
            f"AFTERLINK_DATA_DIR={tmp_path}",
            f"AFTERLINK_PORT={port}",
        ]
        subprocess.run(command, timeout=30, check=True)
    latest = Jobs(tmp_path).latest(17)
    assert latest.id == initial.id and latest.state == "succeeded" and latest.attempts == 0
    with server() as client:
        assert "Сохранена" in client.get("/articles/17").text
        assert b"Archive" in client.get("/articles/17/files/md").content


@contextmanager
def running_worker(root):
    env = dict(os.environ, AFTERLINK_DATA_DIR=str(root), PATH=f"{root}:{os.environ['PATH']}")
    worker = subprocess.Popen(["make", "afterlink-worker"], env=env, start_new_session=True)

    def until(ready):
        deadline = time.monotonic() + 15
        while not ready():
            assert worker.poll() is None, "Обработчик неожиданно остановился"
            assert time.monotonic() < deadline, "Нет ожидаемого изменения в очереди"
            time.sleep(0.05)

    try:
        yield until
    finally:
        (root / "release").touch()
        with suppress(ProcessLookupError):
            os.killpg(worker.pid, signal.SIGTERM)
        try:
            worker.wait(timeout=12)
        finally:
            with suppress(ProcessLookupError):
                os.killpg(worker.pid, signal.SIGKILL)
            worker.wait()


def test_stop_web_mid_conversion(server, tmp_path):
    pandoc = shutil.which("pandoc")
    assert pandoc
    with server():
        prepare(tmp_path)
    gate = tmp_path / "pandoc"
    gate.write_text(
        '#!/bin/sh\ncase "$*" in *--version*) ;; *)\n'
        '  touch "$AFTERLINK_DATA_DIR/started"\n'
        '  while [ ! -f "$AFTERLINK_DATA_DIR/release" ]; do sleep 0.05; done ;;\nesac\n'
        f'exec "{pandoc}" "$@"\n'
    )
    gate.chmod(0o700)
    with running_worker(tmp_path) as until:
        with server() as client:
            until((tmp_path / "started").exists)
            assert "В работе" in client.get("/articles/17").text
        (tmp_path / "release").touch()
        until(lambda: Jobs(tmp_path).latest(17).state == "succeeded")
    with server() as client:
        assert "Сохранена" in client.get("/articles/17").text


def csrf(client, path="/"):
    page = BeautifulSoup(client.get(path).text, "html.parser")
    return page.select_one("input[name=csrf]")["value"]


def test_stop_worker_web_stays_available(server, tmp_path):
    with server() as client:
        jobs = Jobs(tmp_path)
        with running_worker(tmp_path) as until:
            until(lambda: jobs.last_seen() is not None)
        prepare(tmp_path)
        form = {"url": "https://habr.com/en/articles/22/", "csrf": csrf(client)}
        assert client.post("/articles", data=form).status_code == 303
        assert "В очереди" in client.get("/articles/17").text
        with running_worker(tmp_path) as until:
            until(lambda: jobs.latest(17).state == "succeeded")
        assert client.get("/articles/22").status_code == 200
        assert "Сохранена" in client.get("/articles/17").text


def test_queued_until_worker(server):
    with server() as client:
        form = {"url": "https://habr.com/ru/articles/123/", "csrf": csrf(client)}
        assert client.post("/articles", data=form).status_code == 303
        for _ in range(2):
            job = client.post("/articles/123/jobs", data={"csrf": csrf(client), "mode": "process"})
            assert job.status_code == 303
            card = client.get(job.headers["location"]).text
            assert "Задание №1" in card and "В очереди" in card
    with server() as client:
        card = client.get("/articles/123").text
        assert "Задание №1" in card and "В очереди" in card
        assert "make afterlink-worker" in card and "Попыток HTTP: 0" in card
