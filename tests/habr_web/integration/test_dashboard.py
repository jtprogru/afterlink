from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from habr_web.app import create_app
from habr_web.ports import Record


def ids(response):
    assert response.status_code == 200
    return [
        int(a["id"][8:])
        for a in BeautifulSoup(response.text, "html.parser").select("tbody a[id^=article-]")
    ]


def test_site_filter(tmp_path, library):
    from habr_web.catalog import parse_url

    a, b, c, d, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        extra = Record(*parse_url("https://user.medium.com/another-title-aabbcc001122"))
        client.app.state.catalog.merge_batch([extra], "manual")
        assert ids(client.get("/catalog?site=habr.com")) == [a, b, e, f]
        assert ids(client.get("/catalog?site=xakep.ru")) == [c]
        assert ids(client.get("/catalog?site=medium.com")) == [extra.id, d]


def test_search_title_author(tmp_path, library):
    a, _, c, _, e, _ = library
    with TestClient(create_app(tmp_path)) as client:

        def search(q):
            return ids(client.get("/catalog", params={"q": q}))

        assert search("  анНА ") == [a, c, e]
        assert search("lPh") == [a]
        assert search(" ") == list(library)
        client.app.state.catalog.merge_batch(
            [Record(7, "https://habr.com/ru/articles/7/", "100%_real")], "json"
        )
        assert search("%") == search("_") == [7]


def test_attention_union(tmp_path, library):
    _, _, c, _, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        assert ids(client.get("/catalog?attention=1")) == [c, e, f]
        assert ids(client.get("/catalog?unavailable=1")) == [c]


def test_attention_latest_job_without_article_error(tmp_path, library):
    a, _, c, _, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        state = client.app.state
        state.jobs.enqueue(a, "images")
        job = state.jobs.claim("test", 20, 30)
        state.jobs.fail(job, "failed images", 21)
        assert state.catalog.get(a).error is None
        assert ids(client.get("/catalog?attention=1")) == [a, c, e, f]
        state.jobs.enqueue(a, "images")
        assert ids(client.get("/catalog?attention=1")) == [c, e, f]


def test_readable_selection(tmp_path, library):
    a, _, c, d, _, _ = library
    with TestClient(create_app(tmp_path)) as client:
        response = client.get("/catalog?readable=1")
        assert ids(response) == [a, c, d]
        for i in [a, c, d]:
            assert f'id="read-{i}"' in response.text
        client.app.state.catalog.record_verification(d, "check")
        assert ids(client.get("/catalog?readable=1")) == [a, c]


def test_overview_and_catalog(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(1, 27)], "json"
        )
        home = client.get("/")
        assert home.status_code == 200 and "Обзор" in home.text
        assert not BeautifulSoup(home.text, "html.parser").select("table, .pager, #collection")
        for path, count in [("/catalog", 25), ("/catalog?page=2", 1)]:
            response = client.get(path)
            assert response.status_code == 200 and "Каталог" in response.text
            assert len(BeautifulSoup(response.text, "html.parser").select("tbody tr")) == count
