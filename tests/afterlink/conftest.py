import os
import signal
import socket
import subprocess
import time
from contextlib import contextmanager, suppress
from dataclasses import replace

import httpx
import pytest

from afterlink.app import create_app
from afterlink.catalog import parse_url
from afterlink.ports import Record


@pytest.fixture
def library(tmp_path):
    state = create_app(tmp_path).state
    c = parse_url("https://xakep.ru/2020/08/20/example/")
    d = parse_url("https://medium.com/p/9f9e6005e9ed")
    records = [
        Record(
            1,
            "https://habr.com/ru/articles/1/",
            "Alpha",
            "Анна",
            "2020-05-01",
            ("DevOps *", "DevOps", "Python"),
            labels=("Туториал",),
            complexity="Средний",
        ),
        Record(
            2,
            "https://habr.com/ru/articles/2/",
            "Beta",
            "Борис",
            "2024-01-03",
            ("Python",),
            labels=("Обзор",),
            complexity="Простой",
        ),
        Record(*c, "Gamma", "Анна", "2020-08-20", labels=("devops", "Linux")),
        Record(*d, "Delta", "Chen", "2025-03-01"),
        Record(
            5,
            "https://habr.com/ru/articles/5/",
            "Echo",
            "Анна",
            "2018-02-01",
            ("Linux",),
            labels=("Обзор",),
        ),
        Record(6, "https://habr.com/ru/articles/6/"),
    ]
    state.catalog.merge_batch(records, "json")
    for i, status in [(1, "saved"), (c[0], "saved"), (d[0], "html"), (5, "check")]:
        item = state.catalog.get(i)
        title = item.record.title
        if i == c[0]:
            body = (
                '<article class="entry"><h1>Gamma</h1>'
                '<div class="entry__content"><p>Local Gamma</p></div></article>'
            )
        elif i == d[0]:
            body = "<article><section><h1>Delta</h1><p>Local Delta</p></section></article>"
        else:
            body = (
                f'<article data-article-id="{i}"><h1>{title}</h1>'
                f'<div id="post-content-body"><p>Local {title}</p></div></article>'
            )
        raw = f'<link rel="canonical" href="{item.record.url}">{body}'
        html = state.files.put(i, "v1", "html", raw.encode())
        md = state.files.put(i, "v1", "md", title.encode()) if status == "saved" else None
        state.catalog.import_snapshot(
            [replace(item, status=status, html=html, md=md, error="broken" if i == 5 else None)]
        )
    for i in (c[0], 6):
        state.jobs.enqueue(i, "refresh")
        job = state.jobs.claim("test", 10, 30)
        state.jobs.record_check(job, 11, "offline", unavailable=i == c[0])
        state.jobs.fail(job, "offline", 12)
    return tuple(r.id for r in records)


@pytest.fixture
def large_library(tmp_path, library):
    state = create_app(tmp_path).state
    state.catalog.merge_batch(
        [
            Record(
                i,
                f"https://habr.com/ru/articles/{i}/",
                f"Запись {i}",
                f"Автор {i}",
                "2010-05-01",
                (f"Тема {i % 20}",),
                labels=(f"Тип {i % 10}",),
            )
            for i in range(7, 5001)
        ],
        "json",
    )
    return state


@pytest.fixture(autouse=True)
def isolate_make(monkeypatch):
    # Command-line overrides inherited via MAKEFLAGS beat the temporary data directory.
    for name in os.environ.copy():
        if name in ("MAKEFLAGS", "GNUMAKEFLAGS", "MAKEOVERRIDES") or name.startswith(
            ("HABR_", "AFTERLINK_")
        ):
            monkeypatch.delenv(name)


@pytest.fixture
def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


@pytest.fixture
def server(tmp_path, port):
    @contextmanager
    def run(stop=signal.SIGTERM):
        url = f"http://127.0.0.1:{port}"
        env = dict(os.environ, AFTERLINK_DATA_DIR=str(tmp_path), AFTERLINK_PORT=str(port))
        process = subprocess.Popen(["make", "afterlink-run"], env=env, start_new_session=True)
        try:
            deadline = time.monotonic() + 30
            with httpx.Client(base_url=url, trust_env=False, timeout=1) as client:
                while time.monotonic() < deadline:
                    assert process.poll() is None, "afterlink-run exited before readiness"
                    try:
                        if client.get("/healthz").status_code == 200:
                            break
                    except httpx.TransportError:
                        pass
                    time.sleep(0.05)
                else:
                    pytest.fail("/healthz not ready")
                yield client
        finally:
            with suppress(ProcessLookupError):
                os.killpg(process.pid, stop)
            try:
                process.wait(timeout=10)
                with pytest.raises(ProcessLookupError):
                    os.killpg(process.pid, 0)
            finally:
                with suppress(ProcessLookupError):
                    os.killpg(process.pid, signal.SIGKILL)
                process.wait()

    return run
