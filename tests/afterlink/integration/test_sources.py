import json
from itertools import count

import httpx
import pytest
from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink import processing, sources, worker
from afterlink.adapters import db
from afterlink.adapters.batches import Batches
from afterlink.app import create_app
from afterlink.catalog import parse_url, plan_merge
from afterlink.imports import parse_snapshot
from afterlink.ports import Conflict, Record

NEWS = "https://xakep.ru/2026/12/14/ai-games/"
POST = "https://xakep.ru/2026/12/21/htb-enigma/"
MEDIUM = (
    "https://medium.com/insiden26/what-does-a-technical-program-manager-do-"
    "with-meysam-sarabadani-9f9e6005e9ed"
)
SHORT = "https://medium.com/p/9f9e6005e9ed"
NEWS_IMAGE = "https://xakep.ru/wp-content/uploads/cover.png"
MEDIUM_IMAGE = "https://miro.medium.com/v2/resize:fit:800/photo.png"
PNG = b"\x89PNG\r\n\x1a\nexample"
NEWS_HTML = f'''<link rel="canonical" href="{NEWS}">
<article class="entry entry--news"><header><h1 class="entry__title">Example</h1>
<span class="meta__authors"><a>Writer</a></span><time datetime="2026-12-14"></time></header>
<figure class="entry__cover"><img src="/wp-content/uploads/cover.png"></figure>
<div class="entry__content prose"><div id="current_issue_box">Advert</div>
<p>First paragraph</p><a href="/news/">More</a><script>noise()</script>
<img src="{MEDIUM_IMAGE}"></div><footer>Noise</footer></article>'''.encode()
MEDIUM_HTML = f'''<meta property="og:url" content="{MEDIUM}"><link rel="canonical" href="{SHORT}">
<meta property="article:published_time" content="2026-12-14"><article>
<section><h1>Example</h1><a data-testid="authorName">Writer</a><button>Follow</button>
<p>First paragraph</p><figure><img data-src="{MEDIUM_IMAGE}" src="data:image/png,...">
<figcaption>Caption</figcaption></figure></section>
<section><h2>Second section</h2><pre><code>print(1)</code></pre></section>
<footer>Noise</footer></article>'''.encode()


def test_mixed_import_and_stable_keys():
    urls = [NEWS, POST, MEDIUM, SHORT, "https://habr.com/ru/articles/1/"]
    rows = parse_snapshot(json.dumps([{"url": url} for url in urls]).encode())
    records, report = plan_merge(rows, {})
    assert report.added == 4 and report.duplicates == 1
    assert rows[-1].id == 1 and rows[2].id == rows[3].id
    assert parse_url(NEWS[:-1] + "?from=feed#x") == (rows[0].id, NEWS)
    assert parse_url("https://user.medium.com/another-title-9f9e6005e9ed")[0] == rows[2].id
    assert parse_url("https://medium.com/@writer/another-9f9e6005e9ed/")[0] == rows[2].id
    assert all(0 < item.id < 2**63 for item in records)
    collision = Record(rows[0].id, f"https://habr.com/ru/articles/{rows[0].id}/")
    with pytest.raises(Conflict):
        plan_merge([collision], {rows[0].id: rows[0]})


@pytest.mark.parametrize(
    "url",
    [
        NEWS.replace("https:", "http:"),
        NEWS.replace("xakep.ru", "xakep.ru.evil"),
        NEWS.replace("14/", "32/"),
        NEWS.replace("ai-games", ".."),
        MEDIUM.replace("medium.com", "medium.com:443"),
        MEDIUM.replace("medium.com", "evil@medium.com"),
        MEDIUM.replace("medium.com", "notmedium.com"),
        "https://medium.com/@writer",
        "https://xakep.ru/tag/news/",
    ],
)
def test_reject_non_articles(url):
    with pytest.raises(ValueError):
        parse_url(url)


@pytest.mark.parametrize("other", [NEWS, SHORT.replace("9f9e", "aaaa"), "https://localhost/"])
def test_redirect_and_html_must_match_source_and_key(other):
    record = Record(*parse_url(MEDIUM))

    def reply(request):
        assert str(request.url) == MEDIUM
        return httpx.Response(302, headers={"Location": other})

    with httpx.Client(transport=httpx.MockTransport(reply)) as client:
        with pytest.raises(processing.ProcessingError, match="переход"):
            processing.fetch(record, client, lambda _: None)
    with pytest.raises(processing.ProcessingError, match="ID"):
        processing.extract_body(record, MEDIUM_HTML.replace(SHORT.encode(), other.encode()))


def test_member_preview_is_not_a_saved_article():
    preview = f'''<meta property="og:url" content="{POST}"><article class="entry">
        <h1>Example</h1><div class="entry__content"><article class="xmd"><p>Intro</p></article>
        <div class="xakepcut paycut">Subscribe</div></div></article>'''
    with pytest.raises(processing.UnavailableError, match="подписка"):
        processing.extract_body(Record(*parse_url(POST)), preview.encode())
    full = preview.replace('class="xakepcut paycut"', 'class="rest"').replace("Subscribe", "End")
    assert "End" in processing.extract(Record(*parse_url(POST)), full.encode())[1]


@pytest.mark.parametrize(
    ("url", "raw", "image"), [(NEWS, NEWS_HTML, NEWS_IMAGE), (MEDIUM, MEDIUM_HTML, MEDIUM_IMAGE)]
)
def test_add_process_read_offline_and_rebuild(tmp_path, monkeypatch, url, raw, image):
    seen = []

    def respond(request):
        seen.append(str(request.url))
        if str(request.url) == url:
            return httpx.Response(200, headers={"content-type": "text/html"}, content=raw)
        assert str(request.url) == image
        return httpx.Response(200, headers={"content-type": "image/png"}, content=PNG)

    with (
        TestClient(create_app(tmp_path)) as client,
        httpx.Client(transport=httpx.MockTransport(respond)) as http,
    ):
        state = client.app.state
        csrf = BeautifulSoup(client.get("/").text, "html.parser").select_one("[name=csrf]")["value"]
        card = client.post("/articles", data={"url": url + "?ref=x", "csrf": csrf})
        article_id = parse_url(url)[0]
        path = f"/articles/{article_id}"
        assert card.url.path == path and url in card.text
        duplicate = client.post("/articles", data={"url": url, "csrf": csrf})
        assert "Уже в библиотеке" in duplicate.text
        client.post(path + "/jobs", data={"csrf": csrf})
        now = 100.0

        def advance(delay):
            nonlocal now
            now += delay

        monkeypatch.setattr(worker, "sleep", advance)
        runner = worker.Worker(state.catalog, state.files, state.jobs, http, lambda: now)
        assert runner.run_once()
        item = state.catalog.get(article_id)
        assert item.status == "saved" and item.record.author == "Writer"
        assert item.record.published_at == "2026-12-14"
        page = BeautifulSoup(client.get(path + "/read").text, "html.parser")
        assert page.h1.text == "Example" and "First paragraph" in page.text
        assert client.get(page.select_one(".prose img")["src"]).content == PNG
        markdown = client.get(path + "/files/md").text
        assert "First paragraph" in markdown and markdown.count("# Example") == 1
        assert not any(word in markdown for word in ("Advert", "Noise", "Follow", "noise()"))
        assert (
            "Second section" in markdown if url == MEDIUM else "https://xakep.ru/news/" in markdown
        )
        state.jobs.enqueue(article_id, "rebuild")
        assert runner.run_once() and state.jobs.latest(article_id).state == "succeeded"
        assert seen == [url, image]


def test_browser_html_after_403(tmp_path):
    def respond(request):
        assert str(request.url) == MEDIUM
        return httpx.Response(403)

    with (
        TestClient(create_app(tmp_path), follow_redirects=False) as client,
        httpx.Client(transport=httpx.MockTransport(respond)) as http,
    ):
        state = client.app.state
        record = Record(*parse_url(MEDIUM))
        state.catalog.merge_batch([record], "manual")
        batches = Batches(tmp_path)

        def check_lists(errors, retry):
            library = state.catalog.library()
            assert (
                state.catalog.summary()["errors"],
                len(library.select({"attention": "1"})),
                record.id in batches.preview().failed,
            ) == (errors, errors, retry)
            for params in ("status=errors", "attention=1"):
                assert (
                    f'id="article-{record.id}"' in client.get("/catalog?" + params).text
                ) == bool(errors)

        state.jobs.enqueue(record.id)
        now = 100.0
        runner = worker.Worker(state.catalog, state.files, state.jobs, http, lambda: now)
        assert runner.run_once() and state.jobs.latest(record.id).state == "failed"
        check_lists(1, True)
        path = f"/articles/{record.id}"
        card = BeautifulSoup(client.get(path).text, "html.parser")
        form = card.select_one("#html-file").find_parent("form")
        csrf = {"csrf": form.select_one("[name=csrf]")["value"]}
        raw = MEDIUM_HTML.split(b"<figure>")[0] + b"</section></article>"
        files = {"file": ("page.html", raw, "text/html")}
        assert client.post(form["action"], files=files).status_code == 403
        wrong = {"file": ("wrong.html", NEWS_HTML, "text/html")}
        assert client.post(form["action"], files=wrong, data=csrf).status_code == 422
        assert "20 МиБ" in card.text
        limit = 20 * 1024 * 1024
        for size in (limit + 1, 22 * 1024 * 1024):
            oversized = {"file": ("big.html", b"x" * size, "text/html")}
            refusal = client.post(form["action"], files=oversized, data=csrf)
            assert refusal.status_code == 413 and "20 МиБ" in refusal.text
            assert state.jobs.latest(record.id).state == "failed"
        raw = raw.ljust(limit)
        files = {"file": ("page.html", raw, "text/html")}
        assert client.post(form["action"], files=files, data=csrf).status_code == 303
        assert client.post(form["action"], files=files, data=csrf).status_code == 409
        check_lists(1, False)
        assert state.catalog.get(record.id).html_origin is None
        assert state.jobs.latest(record.id).html_origin == "manual"
        assert runner.run_once() and state.jobs.latest(record.id).attempts == 0
        assert client.get(path + "/files/html").content == raw
        assert "First paragraph" in client.get(path + "/read").text
        assert state.catalog.get(record.id).check_error == "HTTP 403"
        check_lists(0, False)
        saved = state.catalog.get(record.id)
        state.jobs.enqueue(record.id, "images")
        assert runner.run_once() and state.jobs.latest(record.id).state == "succeeded"
        check_lists(0, False)
        now = state.jobs.request_after() + 1
        state.jobs.enqueue(record.id, "refresh")
        assert runner.run_once()
        failed = state.jobs.latest(record.id)
        assert failed.state == "failed" and failed.error == "HTTP 403"
        assert state.jobs.summary()["failed"] == state.jobs.summary()["succeeded"] == 2
        current = state.catalog.get(record.id)
        assert current.error is None and current.check_error == "HTTP 403"
        assert (current.html, current.md) == (saved.html, saved.md)
        assert "First paragraph" in client.get(path + "/read").text
        check_lists(0, False)
        card = BeautifulSoup(client.get(path).text, "html.parser")
        assert "Из браузера" in card.text and "HTTP 403" in card.text
        assert card.select_one("#reload") and not card.select_one('[value="retry"], [role="alert"]')
        assert client.post(path + "/jobs", data={**csrf, "mode": "retry"}).status_code == 409
        with pytest.raises(Conflict):
            batches.start(retry=(record.id,))


@pytest.mark.parametrize("failure", ["convert", "images"])
@pytest.mark.parametrize("action", ["single", "batch", "replace"])
def test_retry_behind_source_failure(tmp_path, monkeypatch, failure, action):
    record = Record(*parse_url(MEDIUM))
    raw = MEDIUM_HTML.split(b"<figure>")[0] + b"</section></article>"
    updated = raw.replace(b"First paragraph", b"Second version")
    responses = [httpx.Response(403)]
    if failure == "convert":
        responses.insert(
            0, httpx.Response(200, headers={"content-type": "text/html"}, content=updated)
        )

    def reply(request):
        assert str(request.url) == MEDIUM
        return responses.pop(0)

    def fail(*args):
        raise processing.ProcessingError("Pandoc" if failure == "convert" else "Broken images")

    with (
        TestClient(create_app(tmp_path), follow_redirects=False) as client,
        httpx.Client(transport=httpx.MockTransport(reply)) as http,
    ):
        state = client.app.state
        jobs, catalog = state.jobs, state.catalog
        batches = Batches(tmp_path)
        batches.enable(1, "UTC", 10, 0)
        catalog.merge_batch([record], "json")
        path = f"/articles/{record.id}"
        html = state.files.put(record.id, "browser", "html", raw)
        jobs.enqueue(record.id, "refresh", html=html)
        runner = worker.Worker(catalog, state.files, jobs, http, count(100, 2).__next__)
        assert runner.run_once()
        original = catalog.get(record.id)
        assert original.manual_saved and original.source == "json"
        jobs.enqueue(record.id, "refresh" if failure == "convert" else "images")
        with monkeypatch.context() as patch:
            patch.setattr(worker, "convert" if failure == "convert" else "save_images", fail)
            assert runner.run_once()
        failed = jobs.latest(record.id)
        assert failed.state == "failed" and failed.stage == failure and not failed.source_failure
        if failure == "convert":
            assert failed.html != html and failed.html_origin == "auto"
        else:
            assert failed.html is None and catalog.get(record.id).error is None
            jobs.enqueue(record.id, "rebuild")
            assert runner.run_once() and catalog.get(record.id).manual_saved
        jobs.enqueue(record.id, "refresh")
        assert runner.run_once() and jobs.latest(record.id).source_only
        assert not responses
        current = catalog.get(record.id)
        assert current.manual_saved and current.html == html and current.check_error == "HTTP 403"
        assert current.error == (failed.error if failure == "convert" else None)
        assert "First paragraph" in client.get(path + "/read").text
        card = BeautifulSoup(client.get(path).text, "html.parser")
        assert "HTTP 403" in card.text and failed.error in card.text
        assert f"№{failed.id}" in card.select_one("#retry").text
        assert catalog.library().errors == {record.id}
        assert catalog.summary()["errors"] == 1
        assert catalog.list_page(1, status="errors") == [current]
        assert batches.tick(160).reason == "empty"
        assert batches.preview().failed == (record.id,)
        if action == "replace":
            replacement = state.files.put(record.id, "another", "html", raw)
            jobs.enqueue(record.id, "refresh", html=replacement)
        elif action == "batch":
            batches.start(retry=(record.id,))
        else:
            csrf = card.select_one("[name=csrf]")["value"]
            result = client.post(path + "/jobs", data={"mode": "retry", "csrf": csrf})
            assert result.status_code == 303
        if action != "replace":
            retry = jobs.latest(record.id)
            assert (retry.html, retry.html_origin) == (failed.html, failed.html_origin)
            assert not retry.source_failure and retry.attempts == 0
            assert retry.stage == ("images" if failure == "images" else "queued")
        assert runner.run_once() and jobs.latest(record.id).state == "succeeded"
        saved = catalog.get(record.id)
        assert saved.error is None and not batches.preview().failed
        assert jobs.retry_candidate(record.id) is None
        if action != "replace" and failure == "convert":
            assert saved.html == failed.html and saved.html_origin == "auto"
            assert "Second version" in client.get(path + "/read").text
            # The last site check still failed, and this is no longer a manual pair.
            assert catalog.library().errors == {record.id}
        else:
            assert saved.manual_saved and not catalog.library().errors
        with db.connect(tmp_path) as conn:
            origins = conn.execute("SELECT DISTINCT html_origin FROM archive_versions")
            assert [row[0] for row in origins] == ["manual"]


def test_fourth_source_only_needs_registration(tmp_path, monkeypatch):
    class Example:
        domain = "example.org"
        image_hosts = frozenset({"img.example.org"})

        def topics(self, record):
            return ("Robotics",)

        def publication_types(self, record):
            return ("Research",)

        def parse(self, host, path):
            if host == self.domain and path == "/example":
                return "example", path

        def extract(self, address, page):
            address.verify(page)
            return Record(address.id, address.url, "Example"), page.main

    url = "https://example.org/example"
    image = "https://img.example.org/photo.png"
    raw = f'<link rel="canonical" href="/example"><main>Hi<img src="{image}"></main>'
    seen = []

    def reply(request):
        seen.append(str(request.url))
        if str(request.url) == url:
            return httpx.Response(200, headers={"content-type": "text/html"}, content=raw.encode())
        assert str(request.url) == image
        return httpx.Response(200, headers={"content-type": "image/png"}, content=PNG)

    with (
        TestClient(create_app(tmp_path)) as client,
        httpx.Client(transport=httpx.MockTransport(reply)) as http,
    ):
        state = client.app.state
        assert "example.org" not in client.get("/").text
        monkeypatch.setattr(sources, "SOURCES", (*sources.SOURCES, Example()))
        page = BeautifulSoup(client.get("/").text, "html.parser")
        assert "example.org" in page.select_one(".add").text
        csrf = page.select_one("[name=csrf]")["value"]
        card = client.post("/articles", data={"url": url, "csrf": csrf})
        article_id, _ = parse_url(url)
        path = f"/articles/{article_id}"
        assert card.url.path == path and 'id="read"' not in card.text

        data = json.dumps([{"url": url}, {"url": url + "?from=feed"}]).encode()
        preview = client.post(
            "/imports/preview", data={"csrf": csrf}, files={"file": ("links.json", data)}
        )
        token = BeautifulSoup(preview.text, "html.parser").select_one("[name=token]")["value"]
        report = client.post("/imports/confirm", data={"csrf": csrf, "token": token})
        assert "Без изменений: 1" in report.text and "Повторов: 1" in report.text
        assert state.catalog.summary()["total"] == 1
        filters = {"site": "example.org", "topic": "Robotics", "label": "Research"}
        catalog = client.get("/catalog", params=filters)
        assert catalog.status_code == 200 and f'id="article-{article_id}"' in catalog.text
        assert 'value="example.org"' in catalog.text

        client.post(path + "/jobs", data={"csrf": csrf})
        runner = worker.Worker(state.catalog, state.files, state.jobs, http, count(100, 2).__next__)
        assert runner.run_once() and state.catalog.get(article_id).status == "saved"
        state.jobs.enqueue(article_id, "rebuild")
        assert runner.run_once() and state.jobs.latest(article_id).state == "succeeded"
        reader = BeautifulSoup(client.get(path + "/read").text, "html.parser")
        assert "Hi" in reader.select_one(".prose").text
        src = reader.select_one(".prose img")["src"]
        assert src.startswith(path + "/assets/") and client.get(src).content == PNG
        assert seen == [url, image]
