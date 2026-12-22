from base64 import b64decode
from dataclasses import replace

import pytest
from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from habr_web import images
from habr_web.app import create_app
from habr_web.ports import Record, StorageError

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


def test_read_html_only_and_no_untrusted_markup(client, tmp_path):
    assert client.get("/articles/17/read").status_code == 404
    assert client.get("/articles/999/read").status_code == 404
    assert "/articles/17/read" not in client.get("/").text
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
    assert "/articles/17/read" in client.get("/").text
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


def test_no_symlinks_in_image_archive(client, tmp_path):
    item = archive(client)
    root = tmp_path / "target/17/assets"
    root.symlink_to(tmp_path)
    files = client.app.state.files
    with pytest.raises(StorageError):
        files.put(17, f"{item.html.sha256}.{images.image_id(IMAGE)}", "img", PNG)
    assert not read(client).select("img")
