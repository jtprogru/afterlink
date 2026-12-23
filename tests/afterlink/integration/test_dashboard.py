from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink.app import create_app
from afterlink.ports import Record


def ids(response):
    assert response.status_code == 200
    return [
        int(a["id"][8:])
        for a in BeautifulSoup(response.text, "html.parser").select("tbody a[id^=article-]")
    ]


def test_local_only_and_bounded(tmp_path, large_library):
    with TestClient(create_app(tmp_path)) as client:
        state = large_library
        original = state.jobs.summary()
        archive = tmp_path / "target"
        archive.rename(tmp_path / "offline")
        for path in ("/", "/?suggestion=1"):
            response = client.get(path)
            assert response.status_code == 200 and len(response.content) < 50000
            doc = BeautifulSoup(response.text, "html.parser")
            assert doc.select_one(".total dd").text == "5000"
            assert doc.select_one(".saved dd").text == "3"
            assert not doc.select("table, option[value^='Автор']")
            assert len(doc.select("#topics .bar")) == len(doc.select("#labels .rank")) == 8
            assert len(doc.select("#authors .rank")) == 5
            assert len(doc.select("#recent .rank")) == len(doc.select("#discovery .rank")) == 3
            assert len(doc.select("#suggestion h3")) == 1
        assert state.jobs.summary() == original
        assert state.catalog.get(1).status == "saved"
        assert not archive.exists()


def test_recent_additions(tmp_path, library):
    with TestClient(create_app(tmp_path)) as client:
        catalog = client.app.state.catalog
        catalog.merge_batch(
            [
                Record(8, "https://habr.com/ru/articles/8/"),
                Record(7, "https://habr.com/ru/articles/7/"),
            ],
            "json",
        )
        catalog.merge_batch([Record(6, "https://habr.com/ru/articles/6/", "Обновлено")], "json")
        doc = BeautifulSoup(client.get("/").text, "html.parser")
        links = doc.select("#recent a[href^='/articles/']")
        assert [x["href"] for x in links] == ["/articles/8", "/articles/7", "/articles/1"]
        assert links[0].get_text(strip=True) == "Статья №8"


def test_known_complexity(tmp_path, library, monkeypatch):
    monkeypatch.setenv("AFTERLINK_DEFAULT_COMPLEXITY", "Средний")
    a, b, *_ = library
    with TestClient(create_app(tmp_path)) as client:
        assert ids(client.get("/catalog", params={"complexity": "Средний"})) == [a]
        assert ids(client.get("/catalog?known=1")) == [a, b]
        tile = BeautifulSoup(client.get("/").text, "html.parser").select_one("#complexity")
        assert "Указана у 2 из 6" in tile.text
        assert [x.get_text(strip=True) for x in tile.select(".rank")] == ["Простой1", "Средний1"]


def test_publication_types(tmp_path, library):
    a, b, _, _, e, _ = library
    with TestClient(create_app(tmp_path)) as client:
        assert ids(client.get("/catalog", params={"label": "Обзор"})) == [b, e]
        assert ids(client.get("/catalog", params={"label": "Туториал"})) == [a]
        assert not ids(client.get("/catalog?label=Linux"))
        names = [f"Тип {i}" for i in range(10)]
        client.app.state.catalog.merge_batch(
            [Record(7, "https://habr.com/ru/articles/7/", labels=("Обзор", "Обзор", *names))],
            "manual",
        )
        doc = BeautifulSoup(client.get("/").text, "html.parser")
        links = doc.select("#labels a[href^='/catalog?']")
        assert len(links) == 8 and links[0].get_text(strip=True) == "Обзор3"
        assert ids(client.get("/catalog", params={"label": names[-1]})) == [7]


def test_top_authors(tmp_path, library):
    a, _, c, _, e, _ = library
    with TestClient(create_app(tmp_path)) as client:
        doc = BeautifulSoup(client.get("/").text, "html.parser")
        links = doc.select("#authors a[href^='/catalog?']")
        assert len(links) == 3 and links[0].get_text(strip=True) == "Анна3"
        assert ids(client.get(links[0]["href"])) == [a, c, e]


def test_site_filter(tmp_path, library):
    from afterlink.catalog import parse_url

    a, b, c, d, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        extra = Record(*parse_url("https://user.medium.com/another-title-aabbcc001122"))
        client.app.state.catalog.merge_batch([extra], "manual")
        assert ids(client.get("/catalog?site=habr.com")) == [a, b, e, f]
        assert ids(client.get("/catalog?site=xakep.ru")) == [c]
        assert ids(client.get("/catalog?site=medium.com")) == [extra.id, d]
        card = BeautifulSoup(client.get(f"/articles/{extra.id}").text, "html.parser")
        assert "user.medium.com" in card.find("a", href=extra.url).text
        assert "Хабы" not in card.text
        assert "Хабы" in client.get(f"/articles/{a}").text


def test_topic_drilldown(tmp_path, library):
    a, _, c, *_ = library
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch(
            [
                Record(
                    7,
                    "https://habr.com/ru/articles/7/",
                    published_at="2021-01-01",
                    hubs=(" КОД & C++ ", "Go", "DEVOPS"),
                ),
                Record(8, "https://habr.com/ru/articles/8/", hubs=("Golang",)),
            ],
            "json",
        )
        assert ids(client.get("/catalog?topic=DevOps&year=2020")) == [a, c]
        for name in ("код & c++", "  go "):
            assert ids(client.get("/catalog", params={"topic": name})) == [7]
        doc = BeautifulSoup(client.get("/").text, "html.parser")
        assert ids(client.get(doc.find("a", string="КОД & C++")["href"])) == [7]


def test_top_topics(tmp_path, library):
    with TestClient(create_app(tmp_path)) as client:
        doc = BeautifulSoup(client.get("/").text, "html.parser")
        rows = doc.select("#topics .bar")
        assert [[a.get_text(strip=True) for a in row.select("a")] for row in rows] == [
            ["DevOps", "2", "2"],
            ["Linux", "2", "1"],
            ["Python", "2", "1"],
        ]
        assert len(doc.select("#topics meter")) == 3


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


def test_archive_breakdown(tmp_path, library):
    a, _, c, d, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        archive = BeautifulSoup(client.get("/").text, "html.parser").select_one("#archive")
        assert archive and "3 из 6 (50%)" in archive.text
        links = archive.select('a[href^="/catalog"]')
        groups = [[a, c, d], [a, c], [], [d], [e], [c], [c, e, f]]
        for link, group in zip(links, groups, strict=True):
            assert str(len(group)) in link.text
            assert ids(client.get(link["href"])) == group


def test_manual_html_counts_as_saved_despite_unavailable_source(tmp_path, library):
    _, _, c, _, e, f = library
    with TestClient(create_app(tmp_path)) as client:
        state = client.app.state
        old = state.catalog.get(c)
        html = state.files.put(c, "browser", "html", state.files.open(old.html.key))
        state.jobs.enqueue(c, "refresh", html=html)
        state.jobs.complete(state.jobs.claim("test", 20, 30), old.record, html, old.md, 21)
        doc = BeautifulSoup(client.get("/").text, "html.parser")
        link = doc.select_one('#archive a[href="/catalog?manual_html=1"]')
        assert link.text == "Из браузера: 1" and ids(client.get(link["href"])) == [c]
        assert "Сохранены: 2" in doc.text and "Оригинал недоступен: 1" in doc.text
        assert doc.select_one(".errors dd").text == "2"
        assert ids(client.get("/catalog?status=errors")) == [e, f]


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
