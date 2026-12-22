import socket
from dataclasses import replace

import pytest
from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink.app import create_app
from afterlink.ports import Record


def collection_ids(response):
    assert response.status_code == 200
    doc = BeautifulSoup(response.text, "html.parser")
    assert doc.select_one("h1").get_text(strip=True) == "Подборка"
    return [int(link["href"].split("/")[2]) for link in doc.select('#collection a[href*="/read"]')]


def test_empty_collection(tmp_path, library):
    a, _, c, *_ = library
    app = create_app(tmp_path)
    for article_id in (a, c):
        app.state.catalog.record_verification(article_id, "check")
    with TestClient(app) as client:
        response = client.get("/collection")
        assert collection_ids(response) == []
        assert "Пока нет готовых статей" in response.text


@pytest.mark.parametrize("count", [1, 2, 5, 8])
def test_random_collection(tmp_path, library, count):
    a, _, c, *_ = library
    app = create_app(tmp_path)
    catalog = app.state.catalog
    if count == 1:
        catalog.record_verification(a, "check")
    allowed = {c} if count == 1 else {a, c}
    for i in range(10, 10 + count - 2):
        catalog.merge_batch([Record(i, f"https://habr.com/ru/articles/{i}/")], "manual")
        body = (
            f'<article data-article-id="{i}"><h1>Text</h1>'
            '<div id="post-content-body">Text</div></article>'
        )
        html = app.state.files.put(i, "v1", "html", body.encode())
        md = app.state.files.put(i, "v1", "md", b"Text")
        catalog.import_snapshot([replace(catalog.get(i), status="saved", html=html, md=md)])
        allowed.add(i)
    with TestClient(app) as client:
        ids = collection_ids(client.get(f"/collection?first={c}"))
        assert ids[0] == c
        assert len(ids) == len(set(ids)) == min(5, count)
        assert set(ids) <= allowed
        shuffled = collection_ids(client.get("/collection"))
        assert len(shuffled) == len(set(shuffled)) == min(5, count)
        assert set(shuffled) <= allowed


@pytest.mark.parametrize("action", ["jobs", "html"])
def test_invalid_collection_post(tmp_path, library, action):
    a = library[0]
    app = create_app(tmp_path)
    with TestClient(app) as client:
        doc = BeautifulSoup(client.get(f"/articles/{a}").text, "html.parser")
        data = {"csrf": doc.select_one("input[name=csrf]")["value"], "mode": "refresh"}
        html = app.state.files.open(app.state.catalog.get(a).html.key)
        response = client.post(
            f"/articles/{a}/{action}?collection=1,1", data=data, files={"file": ("a.html", html)}
        )
        assert response.status_code == 422
        assert app.state.jobs.latest(a) is None
        assert len(list((tmp_path / "target" / str(a)).glob("*.html"))) == 1


def test_unreadable_after_draw(tmp_path, library, monkeypatch):
    a, _, c, *_ = library
    app = create_app(tmp_path)
    catalog = app.state.catalog

    def no_network(*args):
        pytest.fail("Читалка не должна обращаться к сайту")

    monkeypatch.setattr(socket.socket, "connect", no_network)
    with TestClient(app) as client:
        home = BeautifulSoup(client.get(f"/?suggestion={a}").text, "html.parser")
        read = home.select_one('#suggestion a[href*="/read"]')["href"]
        assert read == f"/articles/{a}/read"
        (tmp_path / "target" / catalog.get(a).html.key).write_bytes(b"broken")
        assert client.get(read).status_code == 409
        assert catalog.get(a).status == "check"
        assert app.state.jobs.latest(a) is None
        assert collection_ids(client.get(f"/collection?first={a}")) == [c]


def test_collection_upload_return(tmp_path, library):
    a, _, c, *_ = library
    app = create_app(tmp_path)
    with TestClient(app) as client:
        query = f"?collection={c},{a}"
        article = f"/articles/{a}"
        doc = BeautifulSoup(client.get(article + query).text, "html.parser")
        form = doc.select_one("form.upload")
        assert form["action"] == article + "/html" + query
        html = app.state.files.open(app.state.catalog.get(a).html.key)
        response = client.post(
            form["action"],
            data={"csrf": form.select_one("input[name=csrf]")["value"]},
            files={"file": ("a.html", html)},
            follow_redirects=False,
        )
        assert response.status_code == 303
        assert response.headers["location"] == article + query
