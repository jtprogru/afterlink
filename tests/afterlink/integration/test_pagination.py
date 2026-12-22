from dataclasses import replace

from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink.app import create_app
from afterlink.ports import Record


def test_page_validation_preserves_json_for_non_browser_clients(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        response = client.get(
            "/?page=0", headers={"Accept": "application/json"}, follow_redirects=False
        )
        assert response.status_code == 422
        assert response.json()["detail"][0]["loc"] == ["query", "page"]


def test_legacy_catalog_urls(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(1, 27)], "json"
        )
        for query in ("page=2", "size=10", "status=waiting", "page=2&size=10&status=waiting"):
            response = client.get("/?" + query)
            assert len(response.history) == 1 and response.url.path == "/catalog"
            assert response.text == client.get("/catalog?" + query).text
        assert 'id="article-11"' in response.text


def test_catalog_filters_before_pagination(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        state = client.app.state
        catalog = state.catalog
        catalog.merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(1, 504)], "json"
        )
        catalog.import_snapshot([replace(catalog.get(i), status="saved") for i in range(1, 103)])
        for size in (10, 25, 50, 100, 500):
            page = BeautifulSoup(client.get(f"/?size={size}").text, "html.parser")
            assert len(page.select("tbody tr")) == size
        response = client.get("/?page=20&size=10&status=waiting")
        page = BeautifulSoup(response.text, "html.parser")
        assert "Показано 191–200 из 401" in page.text
        assert page.select_one("tbody a")["id"] == "article-293"
        assert len(page.select(".pager")) == 2
        pager = page.select_one(".pager")
        assert pager.select_one("[aria-current=page]").text == "20"
        assert [a.text for a in pager.select("a:not([rel])")] == ["1", "18", "19", "21", "22", "41"]
        for link in pager.select("a"):
            assert "size=10" in link["href"] and "status=waiting" in link["href"]
        last = client.get(pager.select_one('[aria-label="Страница 41"]')["href"])
        assert "Показано 401–401 из 401" in last.text
        catalog.record_verification(503, "check")
        assert "Показано 391–400 из 400" in client.get("/?page=41&size=10&status=waiting").text
        assert "Нет статей с таким статусом" in client.get("/?status=errors").text
        state.jobs.enqueue(1)
        job = state.jobs.claim("test", 10, 30)
        state.jobs.fail(job, "failed", 11)
        assert 'id="article-1"' in client.get("/?status=errors").text
        assert client.get("/?page=999").status_code == 404
        for query in ("page=0", "size=-1", "size=501", "status=unknown"):
            assert client.get("/?" + query).status_code == 422
