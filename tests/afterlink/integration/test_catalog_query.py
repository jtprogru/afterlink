from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink.app import create_app
from afterlink.ports import Record


def ids(response):
    assert response.status_code == 200
    doc = BeautifulSoup(response.text, "html.parser")
    return [int(link["id"][8:]) for link in doc.select("tbody a[id^=article-]")]


def test_sort_and_page(tmp_path, library):
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(12, 6, -1)], "json"
        )
        first = client.get("/catalog?sort=added&size=10")
        second = client.get("/catalog?sort=added&size=10&page=2")
        assert ids(first) + ids(second) == [12, 11, 10, 9, 8, 7, *library]


def test_sort_published(tmp_path, library):
    a, b, c, d, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        dates = ["bad", "2025-03-01T10:00+03:00", "2025-03-01T09:00Z", "2025-03-01T07:00"]
        client.app.state.catalog.merge_batch(
            [
                Record(i, f"https://habr.com/ru/articles/{i}/", published_at=stamp)
                for i, stamp in enumerate(dates, 7)
            ],
            "json",
        )
        assert ids(client.get("/catalog?sort=published")) == [9, 8, 10, d, b, c, a, e, 7, f]


def test_sort_title(tmp_path, library):
    a, b, c, d, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch(
            [
                Record(i, f"https://habr.com/ru/articles/{i}/", title)
                for i, title in enumerate(["  ", "beta", "aardvark", "ёж", "ЁЖ", "Ёжик"], 7)
            ],
            "json",
        )
        first = client.get("/catalog?sort=title&size=10")
        second = client.get("/catalog?sort=title&size=10&page=2")
        assert ids(first) + ids(second) == [9, a, 8, b, d, e, c, 10, 11, 12, 7, f]


def test_combined_filters(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        state = client.app.state
        records = [
            Record(
                i,
                f"https://habr.com/ru/articles/{i}/",
                "Тест" if i != 1 else "Иное",
                hubs=("Go" if i != 2 else "Golang",),
            )
            for i in range(1, 29)
        ]
        state.catalog.merge_batch(records, "json")
        query = {"q": "тест", "topic": "Go", "page": "3", "size": "10"}
        last = client.get("/catalog", params=query)
        assert ids(last) == [23, 24, 25, 26, 27, 28]
        assert "Показано 21–26 из 26" in last.text
        for record in records[-6:]:
            i = record.id
            state.jobs.enqueue(i, "refresh")
            job = state.jobs.claim("test", 10, 30)
            html = state.files.put(i, "v1", "html", b"<p>New</p>")
            md = state.files.put(i, "v1", "md", b"New")
            state.jobs.complete(job, Record(i, record.url, "New"), html, md, 11)
        refreshed = client.get("/catalog", params=query)
        assert ids(refreshed) == list(range(13, 23))
        assert "Показано 11–20 из 20" in refreshed.text
        link = BeautifulSoup(refreshed.text, "html.parser").select_one("#article-13")
        assert "page=2" in link["href"]


def test_manual_html_combines_with_catalog_filters(tmp_path, library):
    a, _, _, d, *_ = library
    with TestClient(create_app(tmp_path)) as client:
        state = client.app.state
        for i in (a, d):
            item = state.catalog.get(i)
            html = state.files.put(i, "browser", "html", state.files.open(item.html.key))
            state.jobs.enqueue(i, "refresh", html=html)
            job = state.jobs.claim("test", 20, 30)
            md = state.files.put(i, "browser", "md", b"Local")
            state.jobs.complete(job, item.record, html, md, 21)
        state.jobs.enqueue(a, "refresh")
        job = state.jobs.claim("test", 30, 30)
        state.jobs.record_check(job, 31, "HTTP 403", unavailable=True)
        state.jobs.fail(job, "HTTP 403", 32, source_failure=True)
        path = "/catalog?manual_html=1&status=saved"
        assert ids(client.get(path)) == [a, d]
        assert ids(client.get(path + "&site=medium.com")) == [d]
        assert ids(client.get(path + "&q=delta&unavailable=1")) == []
        result = client.get(path + "&q=alpha&unavailable=1&site=habr.com")
        assert ids(result) == [a]
        doc = BeautifulSoup(result.text, "html.parser")
        assert [badge.text for badge in doc.select("tbody .badge")] == ["Сохранена", "Из браузера"]
        assert doc.select_one("#manual_html[checked]") and "Сохранены из браузера" in doc.text
        state.catalog.record_verification(a, "check")
        assert ids(client.get("/catalog?manual_html=1")) == [d]
        assert a in ids(client.get("/catalog?attention=1"))


def test_invalid_query(tmp_path, library):
    with TestClient(create_app(tmp_path)) as client:
        for year in ("202x", "202", "0000", "20201", "２０２０"):
            assert client.get("/catalog", params={"year": year}).status_code == 422
        assert ids(client.get("/catalog?year=")) == list(library)
        assert ids(client.get("/catalog?year=0001")) == []
        for flag in ("readable", "manual_html", "attention", "unavailable", "known"):
            for value in ("", "0", "yes", "2"):
                assert client.get("/catalog", params={flag: value}).status_code == 422
        for query in ("sort=unknown", "sort=", "size=3", "status=unknown"):
            assert client.get("/catalog?" + query).status_code == 422
        assert client.get("/catalog?site=other.test").status_code == 422
        assert ids(client.get("/catalog?site=")) == list(library)


def test_unknown_topic(tmp_path, library):
    with TestClient(create_app(tmp_path)) as client:
        response = client.get("/catalog?topic=Missing")
        assert ids(response) == []
        doc = BeautifulSoup(response.text, "html.parser")
        assert "Нет статей по заданным условиям" in doc.text
        assert doc.select_one("#topic option[selected]").text == "Missing"
        assert ids(client.get(doc.find("a", string="Сбросить")["href"])) == list(library)


def test_catalog_query_is_text(tmp_path, library):
    with TestClient(create_app(tmp_path)) as client:
        text = '"><img src="//other.test">\' OR 1=1 --'
        client.app.state.catalog.merge_batch(
            [Record(7, "https://habr.com/ru/articles/7/", text, text, hubs=(text,))], "json"
        )
        response = client.get("/catalog", params={"q": text, "topic": text, "next": "//other.test"})
        assert ids(response) == [7]
        doc = BeautifulSoup(response.text, "html.parser")
        assert not doc.select("img, script:not([src])")
        assert (
            doc.select_one("#article-7").text
            == doc.select_one("tbody td:nth-child(2)").text
            == text
        )
        assert (
            doc.select_one("#search")["value"]
            == doc.select_one("#topic option[selected]").text
            == text
        )
        assert all(
            link["href"].startswith(("/", "#")) and not link["href"].startswith("//")
            for link in doc.select("a[href]")
        )
        assert "next=" not in doc.select_one("#article-7")["href"]
        assert ids(client.get("/catalog", params={"q": "' OR 1=1 --"})) == [7]
        assert ids(client.get("/catalog")) == [7, *library]
