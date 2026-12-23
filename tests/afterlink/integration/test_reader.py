import time
from base64 import b64decode
from dataclasses import replace

import httpx
import pytest
from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink import images, worker
from afterlink.app import create_app
from afterlink.ports import Record, StorageError

ARTICLE = "https://habr.com/ru/articles/17/"
IMAGE = "https://habrastorage.org/files/example.png"
PNG = b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
)
PAGE = f'''<article data-article-id="17"><h1>Заголовок</h1>
<div id="post-content-body"><h2>Раздел</h2><p>Текст</p>
<figure><img src="{IMAGE}" alt="Схема"><figcaption>Подпись</figcaption></figure>
<img src="{IMAGE}"><a href="/ru/users/name/">Автор</a></div></article>'''.encode()


@pytest.fixture
def client(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch([Record(17, ARTICLE)], "manual")
        yield client


def archive(client, raw=PAGE):
    state = client.app.state
    ref = state.files.put(17, "old", "html", raw)
    item = replace(state.catalog.get(17), html=ref, status="html")
    state.catalog.import_snapshot([item])
    return state.catalog.get(17)


def read(client):
    response = client.get("/articles/17/read")
    assert response.status_code == 200
    assert "script-src 'none'" in response.headers["content-security-policy"]
    return BeautifulSoup(response.text, "html.parser")


def run(client, monkeypatch, respond, now=100):
    state = client.app.state

    def advance(delay):
        nonlocal now
        now += delay

    monkeypatch.setattr(worker, "sleep", advance)
    with httpx.Client(transport=httpx.MockTransport(respond)) as http:
        runner = worker.Worker(state.catalog, state.files, state.jobs, http, lambda: now)
        assert runner.run_once()
    return state.jobs.latest(17)


def test_refresh_tracks_original_separately_from_local_copy(client, monkeypatch):
    monkeypatch.delenv("AFTERLINK_DEFAULT_COMPLEXITY", raising=False)
    state = client.app.state
    state.jobs.enqueue(17)
    raw = """<article data-article-id="17"><h1>Первая версия</h1>
        <script type="application/ld+json">{"@type":"Article",
            "dateModified":"2026-01-03T10:00:00+03:00"}</script>
        <div class="tm-article-labels"><div class="publication-label"><span>Кейс</span></div>
            <div class="publication-label"><a>Перевод</a></div></div>
        <span class="tm-article-complexity__label">Средний</span>
        <div id="post-content-body">Текст</div></article>"""

    real_sleep = time.sleep

    def reply(request):
        # subprocess also uses time.sleep while waiting for Pandoc to exit.
        assert time.sleep is real_sleep
        return httpx.Response(200, headers={"content-type": "text/html"}, content=raw.encode())

    def refresh():
        card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
        button = card.select_one("button#reload")
        form = button.find_parent("form")
        data = {"csrf": form.select_one("[name=csrf]")["value"], button["name"]: button["value"]}
        client.post(form["action"], data=data)
        assert state.jobs.latest(17).mode == "refresh"

    assert run(client, monkeypatch, reply).state == "succeeded"
    first = state.catalog.get(17)
    assert first.checked_at == 100 and first.record.labels == ("Кейс", "Перевод")
    for path in ("/catalog", "/articles/17", "/articles/17/read", "/articles/17/files/md"):
        text = client.get(path).content.decode()
        assert all(value in text for value in ("Кейс", "Перевод", "Средний"))
    assert "03.01.2026 07:00 UTC" in client.get("/articles/17").text
    for now, code in ((200, 404), (300, 410)):
        refresh()
        run(client, monkeypatch, lambda _, code=code: httpx.Response(code), now)
        current = state.catalog.get(17)
        assert (current.checked_at, current.unavailable_since) == (now, 200)
        assert (current.html, current.md, current.record) == (first.html, first.md, first.record)
        assert read(client).h1.text == "Первая версия"
        card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
        assert "С сайта" in card.text and "Из браузера" not in card.text
        assert card.select_one(".job.failed #retry") and card.select_one("[role=alert]")
    state.jobs.enqueue(17, "rebuild")
    run(client, monkeypatch, lambda _: pytest.fail("local rebuild"), 400)
    card = client.get("/articles/17").text
    assert "Оригинал недоступен" in card and "HTTP 410" in card
    assert "Оригинал недоступен" in client.get("/catalog?status=errors").text
    assert "01.01.1970 00:03 UTC" in card and "01.01.1970 00:05 UTC" in card
    assert "01.01.1970 00:06 UTC" in card

    raw = """<article data-article-id="17"><h1>Вторая версия</h1>
        <div id="post-content-body">Обновлено</div></article>"""
    refresh()
    assert run(client, monkeypatch, reply, 500).state == "succeeded"
    restored = state.catalog.get(17)
    assert restored.checked_at == 500 and restored.unavailable_since is None
    assert restored.check_error is None and restored.record.title == "Вторая версия"
    assert state.catalog.summary()["errors"] == 0
    assert not restored.record.labels and not restored.record.complexity
    assert "Не указана" in client.get("/articles/17").text
    monkeypatch.setenv("AFTERLINK_DEFAULT_COMPLEXITY", "Простой")
    for path in ("/catalog", "/articles/17", "/articles/17/read"):
        page = client.get(path).text
        assert "Простой (по умолчанию)" in page and "Оригинал недоступен" not in page


def test_manual_checkpoint_is_not_a_saved_pair(client):
    state = client.app.state
    html = state.files.put(17, "browser", "html", PAGE)
    state.jobs.enqueue(17, "refresh", html=html)
    job = state.jobs.claim("test", 10, 30)
    job = state.jobs.checkpoint(job, "convert", 11, html=html, html_origin="manual")
    state.jobs.fail(job, "Сбой Pandoc", 12)
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    assert "Из браузера" in card.text and card.select_one(".badge.html")
    assert "Сбой Pandoc" in card.select_one("[role=alert]").text and card.select_one("#retry")
    assert 'id="article-17"' not in client.get("/catalog?manual_html=1").text
    assert 'id="article-17"' in client.get("/catalog?status=errors").text


@pytest.fixture
def browser_copy(client, monkeypatch):
    state = client.app.state
    raw = PAGE.split(b"<figure>")[0] + b"</div></article>"
    html = state.files.put(17, "browser", "html", raw)
    state.jobs.enqueue(17, "refresh", html=html)
    assert run(client, monkeypatch, lambda _: pytest.fail("local HTML")).state == "succeeded"
    return state.catalog.get(17)


@pytest.mark.parametrize(
    "stage, error, label",
    [
        ("images", "Сбой изображений", "Загрузка изображений"),
        ("convert", "Сбой Pandoc", "Markdown"),
    ],
)
def test_retry_other_job_after_source_failure(
    client, monkeypatch, browser_copy, stage, error, label
):
    state = client.app.state
    jobs = state.jobs
    jobs.enqueue(17, "images" if stage == "images" else "refresh")
    failed = jobs.claim("test", 200, 30)
    if stage == "convert":
        new = state.files.put(17, "new", "html", PAGE)
        failed = jobs.checkpoint(failed, stage, 201, html=new, html_origin="auto")
    jobs.fail(failed, error, 202)
    jobs.enqueue(17, "refresh")
    latest = run(client, monkeypatch, lambda _: httpx.Response(403), 300)
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    assert f"Задание №{latest.id}" in card.text and not card.select(".job.failed")
    assert "Не удалось обновить с сайта: HTTP 403. Сохранённая копия доступна" in card.text
    assert "Последняя проверка: 01.01.1970 00:05 UTC" in card.text
    alerts = card.select("[role=alert]")
    assert len(alerts) == 1 and error in alerts[0].text
    retry = card.select_one("#retry")
    assert f"задание №{failed.id}" in retry.text and label in retry.text
    assert card.select_one("#reload") and read(client).h1.text == "Заголовок"
    row = BeautifulSoup(client.get("/catalog?attention=1").text, "html.parser").select_one("tbody")
    assert row.select_one(".badge.failed").text == "Ошибка" and "Из браузера" in row.text
    form = retry.find_parent("form")
    data = {"mode": retry["value"], "csrf": form.select_one("[name=csrf]")["value"]}
    active = BeautifulSoup(client.post(form["action"], data=data).text, "html.parser")
    assert active.select_one(".job.queued") and not active.select_one("#retry")
    assert jobs.latest(17).html == failed.html and state.catalog.get(17).html == browser_copy.html


def test_image_warning_does_not_turn_source_notice_into_alert(client, monkeypatch, browser_copy):
    jobs = client.app.state.jobs
    jobs.enqueue(17, "refresh")
    run(client, monkeypatch, lambda _: httpx.Response(403), 200)
    jobs.enqueue(17, "images")
    jobs.finish_images(jobs.claim("test", 300, 30), 301, "Не все изображения скачаны")
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    assert "Не удалось обновить с сайта: HTTP 403" in card.text
    assert "Не все изображения скачаны" in card.text
    assert not card.select("[role=alert], #retry, .failed")


def test_manual_copy_unexpected_response_and_replacement(client, monkeypatch, browser_copy):
    state = client.app.state
    state.jobs.enqueue(17, "refresh")
    run(client, monkeypatch, lambda _: httpx.Response(405), 200)
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    assert "HTTP 405" in card.select_one("[role=alert]").text
    assert card.select_one(".job.failed #retry")
    assert "Из браузера" in card.text and card.select_one("#read")
    state.jobs.enqueue(17, "refresh")
    raw = state.files.open(browser_copy.html.key)
    response = httpx.Response(200, headers={"Content-Type": "text/html"}, content=raw)
    assert run(client, monkeypatch, lambda _: response, 300).state == "succeeded"
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    assert "С сайта" in card.text and "Из браузера" not in card.text
    assert not card.select("#retry, [role=alert]")
    assert 'id="article-17"' not in client.get("/catalog?manual_html=1").text


def test_damaged_browser_copy_is_not_ready(client, monkeypatch, tmp_path, browser_copy):
    state = client.app.state
    state.jobs.enqueue(17, "refresh")
    run(client, monkeypatch, lambda _: httpx.Response(403), 200)
    (tmp_path / "target" / browser_copy.html.key).unlink()
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    assert card.select_one(".badge.check") and "Из браузера" in card.text
    assert "Сохранённая копия доступна" not in card.text and not card.select_one("#read")
    assert "Файл отсутствует или повреждён" in card.text
    assert 'id="article-17"' not in client.get("/catalog?manual_html=1").text
    assert 'id="article-17"' in client.get("/catalog?attention=1").text


def test_read_html_only_and_no_untrusted_markup(client, tmp_path):
    assert client.get("/articles/17/read").status_code == 404
    assert client.get("/articles/999/read").status_code == 404
    assert "/articles/17/read" not in client.get("/catalog").text
    raw = PAGE.replace(
        b"<p>",
        b"""<script>alert(1)</script><style>body{display:none}</style>
        <link rel=prefetch href="https://outside.test/">
        <iframe src="https://outside.test/"></iframe><svg onload="alert(1)"></svg>
        <a href="javascript:alert(1)" ping="https://outside.test/">unsafe</a>
        <img src="/pic" srcset="https://outside.test/" onerror="alert(1)">
        <p onclick="alert(1)" style="background:url(https://outside.test/)">""",
    )
    item = archive(client, raw)
    assert "/articles/17/read" in client.get("/catalog").text
    assert "/articles/17/read" in client.get("/articles/17").text
    page = read(client)
    assert page.select_one(".prose h2").text == "Раздел"
    assert len(page.select("h1")) == 1 and page.h1.text == "Заголовок"
    assert not page.select("script,iframe,style,img,[srcset],[data-live],.prose svg,[ping]")
    assert not page.select("[onclick],[onload],[onerror],[style],.prose link")
    assert not page.find("a", string="unsafe").has_attr("href")
    assert page.find("a", string="Автор")["href"] == "https://habr.com/ru/users/name/"
    assert "Схема" in page.select_one(".prose").text
    assert "Скачать Markdown" not in page.text
    assert client.app.state.jobs.latest(17) is None
    assert client.get("/articles/17/files/html").content == raw
    (tmp_path / "target" / item.html.key).write_bytes(raw.replace(b"17", b"18"))
    assert client.get("/articles/17/read").status_code == 409
    assert "/articles/17/read" not in client.get("/articles/17").text
    assert client.app.state.jobs.latest(17) is None


def test_wrong_article(client):
    archive(client, PAGE.replace(b'="17"', b'="18"'))
    assert client.get("/articles/17/read").status_code == 409


def test_worker_downloads_once_and_rebuild_is_local(client, monkeypatch, tmp_path):
    state = client.app.state
    state.jobs.enqueue(17)
    requests = []

    def respond(request):
        requests.append(str(request.url))
        if str(request.url) == ARTICLE:
            return httpx.Response(200, headers={"Content-Type": "text/html"}, content=PAGE)
        return httpx.Response(200, headers={"Content-Type": "image/png"}, content=PNG)

    assert run(client, monkeypatch, respond).state == "succeeded"
    assert requests == [ARTICLE, IMAGE]
    page = read(client)
    card = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    for view in (page, card):
        for fmt, label in (("html", "HTML"), ("md", "Markdown")):
            link = view.select_one(f'a.button[download][href="/articles/17/files/{fmt}"]')
            assert link.get_text(strip=True) == f"Скачать {label}"
            assert link.select_one('svg[aria-hidden="true"] path')["d"]
    first, second = page.select(".prose img")
    assert first["alt"] == "Схема" and "loading" not in first.attrs
    assert second["alt"] == "" and second["loading"] == "lazy"
    src = first["src"]
    assert src.startswith("/articles/17/assets/")
    image = client.get(src)
    assert image.content == PNG and image.headers["content-type"] == "image/png"
    assert client.get(src.replace("/17/", "/99/")).status_code == 404
    assert client.get("/articles/17/assets/source.html").status_code == 404
    assert client.get("/articles/17/files/img").status_code == 404
    (path,) = (tmp_path / "target/17/assets").iterdir()
    path.write_bytes(PNG[:-1] + b"x")
    assert client.get(src).status_code == 404
    state.jobs.enqueue(17, "rebuild")
    assert run(client, monkeypatch, respond, 200).state == "succeeded"
    assert requests == [ARTICLE, IMAGE]
    before = state.catalog.get(17)
    state.jobs.enqueue(17, "images")
    assert run(client, monkeypatch, respond, 300).state == "succeeded"
    assert state.catalog.get(17) == before
    assert client.get(src).content == PNG and requests == [ARTICLE, IMAGE, IMAGE]
    state.jobs.enqueue(17, "images")
    run(client, monkeypatch, lambda _: pytest.fail("cached"), 400)


def test_refresh_does_not_mix_versions_when_image_times_out(client, monkeypatch):
    before = archive(client)
    state = client.app.state
    state.files.put(17, f"{before.html.sha256}.{images.image_id(IMAGE)}", "img", PNG)
    old = read(client).select_one(".prose img")["src"]
    assert client.get(old).status_code == 200

    def respond(request):
        if str(request.url) == ARTICLE:
            updated = PAGE.replace(b"<p>", b"<p>New: ")
            return httpx.Response(200, headers={"content-type": "text/html"}, content=updated)
        raise httpx.ReadTimeout("timeout")

    state.jobs.enqueue(17, "refresh")
    job = run(client, monkeypatch, respond)
    assert job.state == "succeeded" and job.error
    page = read(client)
    assert "New:" in page.text and not page.select("img")
    assert client.get(old).status_code == 404


def test_backfill_job_without_html_request_or_markdown(client, monkeypatch):
    endpoint = "/articles/17/jobs"
    assert client.post(endpoint, data={"mode": "images"}).status_code == 403
    form = BeautifulSoup(client.get("/articles/17").text, "html.parser")
    data = {"mode": "images", "csrf": form.select_one("[name=csrf]")["value"]}
    assert client.post(endpoint, data=data).status_code == 409
    before = archive(client)
    assert client.post(endpoint, data=data, follow_redirects=False).status_code == 303
    assert client.post(endpoint, data=data, follow_redirects=False).status_code == 303
    jobs = client.app.state.jobs
    assert jobs.summary()["queued"] == 1
    assert jobs.claim("interrupted", 1, 10).stage == "images"
    monkeypatch.setattr(worker, "convert", lambda _: pytest.fail("Pandoc"))

    def respond(request):
        assert str(request.url) == IMAGE
        return httpx.Response(200, headers={"content-type": "image/png"}, content=PNG)

    assert run(client, monkeypatch, respond).state == "succeeded"
    assert client.app.state.catalog.get(17) == before
    assert client.get(read(client).select_one(".prose img")["src"]).content == PNG


def test_image_progress_logs_counts_without_urls(client, monkeypatch, caplog):
    caplog.set_level("INFO", logger="afterlink.worker")
    more = b"""<img src="https://outside.test/blocked"><img src="https://habrastorage.org/a">
              <img src="https://habrastorage.org/b">"""
    item = archive(client, PAGE.replace(b"</figure>", b"</figure>" + more))
    state = client.app.state
    state.files.put(17, f"{item.html.sha256}.{images.image_id(IMAGE)}", "img", PNG)
    job = state.jobs.enqueue(17, "images")

    def respond(request):
        if request.url.path == "/a":
            assert "Изображение 1/2: загрузка" in caplog.text
            return httpx.Response(200, headers={"content-type": "image/png"}, content=PNG)
        assert "скачано 1/2" in caplog.text
        return httpx.Response(404)

    run(client, monkeypatch, respond)
    assert f"job={job.id} article=17 batch={job.batch_id} Дозагрузка изображений" in caplog.text
    assert "найдено 5, повторов 1, пропущено 1, уже локально 1, к загрузке 2" in caplog.text
    assert "Изображение 2/2: не удалось скачать" in caplog.text
    assert "скачано 1/2, ошибок 1, не завершено 0, всего локально 2" in caplog.text
    assert "https://" not in caplog.text


def test_unsupported_hosts_and_redirects(client, monkeypatch):
    refs = [
        "http://habrastorage.org/a",
        "https://habrastorage.org.evil.test/a",
        "https://habrastorage.org@127.0.0.1/a",
        "https://habrastorage.org:888/a",
        "https://localhost/a",
        "//habr.com/ru/articles/17/",
    ]
    archive(
        client, PAGE.replace(b"<p>", ("".join(f'<img src="{u}">' for u in refs) + "<p>").encode())
    )
    client.app.state.jobs.enqueue(17, "images")
    seen = []

    def respond(request):
        seen.append(str(request.url))
        return httpx.Response(302, headers={"location": "http://localhost/"})

    job = run(client, monkeypatch, respond)
    assert seen == [IMAGE] and job.error
    assert not read(client).select("img")


@pytest.mark.parametrize(
    "mime,content",
    [
        ("image/png", b"<html>"),
        ("image/svg+xml", b"<svg/>"),
        ("image/jpeg", PNG),
        ("image/png", PNG * 2),
    ],
)
def test_image_limits(client, monkeypatch, mime, content):
    archive(client)
    client.app.state.jobs.enqueue(17, "images")
    monkeypatch.setattr(images, "MAX_IMAGE", len(PNG))
    job = run(
        client,
        monkeypatch,
        lambda _: httpx.Response(200, headers={"content-type": mime}, content=content),
    )
    assert job.error and not read(client).select("img")


def test_rate_limit_does_not_lose_article(client, monkeypatch, caplog):
    caplog.set_level("INFO", logger="afterlink.worker")
    state = client.app.state
    state.jobs.enqueue(17)

    def respond(request):
        if str(request.url) == ARTICLE:
            return httpx.Response(200, headers={"content-type": "text/html"}, content=PAGE)
        return httpx.Response(429, headers={"Retry-After": "120"})

    job = run(client, monkeypatch, respond)
    assert job.state == "succeeded" and "лимита" in job.error
    assert "Изображение 1/1: HTTP 429" in caplog.text
    assert "скачано 0/1, ошибок 1, не завершено 0" in caplog.text
    assert state.jobs.request_after() >= 224
    assert state.catalog.get(17).status == "saved" and not read(client).select("img")


def test_no_symlinks_in_image_archive(client, tmp_path):
    item = archive(client)
    root = tmp_path / "target/17/assets"
    root.symlink_to(tmp_path)
    files = client.app.state.files
    with pytest.raises(StorageError):
        files.put(17, f"{item.html.sha256}.{images.image_id(IMAGE)}", "img", PNG)
    assert not read(client).select("img")
