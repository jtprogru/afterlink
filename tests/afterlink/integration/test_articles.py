from concurrent.futures import ThreadPoolExecutor

from bs4 import BeautifulSoup

URL = "https://habr.com/ru/articles/123/"


def add(client, url=URL):
    page = BeautifulSoup(client.get("/").text, "html.parser")
    field = page.find("input", {"name": "csrf"})
    return client.post("/articles", data={"url": url, "csrf": field["value"] if field else ""})


def test_persistent_article(server):
    with server() as client:
        response = add(client)
        assert response.status_code == 303
        assert response.headers["location"] == "/articles/123"
        article = client.get(response.headers["location"])
        assert article.status_code == 200
        assert "Ожидает" in article.text and URL in article.text
    with server() as client:
        listing = client.get("/catalog")
        assert listing.text.count('href="/articles/123"') == 1
        assert client.get("/articles/404").status_code == 404


def test_local_forms_only(server):
    with server() as client:
        assert client.get("/", headers={"host": "elsewhere.invalid"}).status_code == 400
        assert client.post("/articles", data={"url": URL}).status_code == 403
        page = BeautifulSoup(client.get("/").text, "html.parser")
        token = page.select_one("[name=csrf]")["value"]
        client.cookies.clear()
        assert client.post("/articles", data={"url": URL, "csrf": token}).status_code == 403
        assert client.get("/articles/123").status_code == 404


def test_theme_requires_csrf_and_local_return(server):
    with server() as client:
        page = BeautifulSoup(client.get("/").text, "html.parser")
        data = {"theme": "dark", "back": "/catalog"}
        assert client.post("/theme", data=data).status_code == 403
        data["csrf"] = page.select_one("#theme [name=csrf]")["value"]
        for target in ("//example.org", "https://example.org", r"/\example.org"):
            assert client.post("/theme", data={**data, "back": target}).status_code == 422
        assert client.post("/theme", data={**data, "theme": "bad"}).status_code == 422
        assert "theme" not in client.cookies


def test_rejected_link_preserves_input(server):
    with server() as client:
        for url in (
            'https://other.invalid/ru/articles/123/?q="<x>"',
            "https://name@habr.com/ru/articles/123/",
            "https://habr.com:443/ru/articles/123/",
            "https://habr.com/ru/articles/0/",
            "https://habr.com/ru/news/123/",
        ):
            response = add(client, url)
            assert response.status_code == 422
            page = BeautifulSoup(response.text, "html.parser")
            assert page.select_one("#url")["value"] == url
            assert page.select_one("#link-error").text
            assert page.find("x") is None
        assert "В каталоге пока нет статей" in client.get("/catalog").text


def test_two_urls_one_article(server):
    urls = (URL, "https://habr.com/en/companies/alpha/articles/00123?source=feed#comments")
    with server() as client:
        client.get("/")
        with ThreadPoolExecutor(max_workers=2) as pool:
            responses = list(pool.map(lambda value: add(client, value), urls))
        locations = [response.headers["location"] for response in responses]
        assert sorted(locations) == ["/articles/123", "/articles/123?duplicate=1"]
        first = [URL, "https://habr.com/en/companies/alpha/articles/123/"][
            locations.index("/articles/123")
        ]
        card = client.get("/articles/123?duplicate=1")
        assert first in card.text and "Уже в библиотеке" in card.text
        assert client.get("/catalog").text.count('href="/articles/123"') == 1
