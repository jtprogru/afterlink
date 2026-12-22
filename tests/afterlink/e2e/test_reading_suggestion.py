from dataclasses import replace
from urllib.parse import parse_qs, urlsplit

import pytest
from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files


@pytest.fixture
def browser(server):
    with server() as client, sync_playwright() as pw:
        chromium = pw.chromium.launch()
        yield chromium, str(client.base_url)
        chromium.close()


def test_one_random_article(library, browser):
    a, _, c, *_ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.goto("/")
    panel = page.locator("#suggestion")
    expect(panel.get_by_role("heading", name="Что почитать?")).to_have_count(1, timeout=1000)
    card = panel.locator("h3 a")
    expect(card).to_have_count(1)
    selected = int(card.get_attribute("href").split("/")[-1])
    title, topics = {a: ("Alpha", "DevOps · Python"), c: ("Gamma", "devops · Linux")}[selected]
    expect(card).to_have_text(title)
    for value in ("Анна", "2020", topics):
        expect(panel).to_contain_text(value)
    assert ("Средний" in panel.inner_text()) == (selected == a)
    panel.get_by_role("link", name="Читать", exact=True).click()
    expect(page).to_have_url(f"/articles/{selected}/read")
    expect(page.locator(".prose")).to_contain_text("Local " + title)


@pytest.mark.parametrize("javascript", [False, True])
def test_another_article(library, browser, javascript):
    a, _, c, *_ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin, java_script_enabled=javascript)
    page.goto("/")
    search = page.locator("[name=q]")
    search.fill("поиск")
    initial = page.url
    panel = page.locator("#suggestion")
    first = int(panel.get_attribute("data-suggestion"))
    other = {a: c, c: a}[first]
    for article_id in (other, first):
        panel.get_by_role("link", name="Другая").click(timeout=1200)
        expect(panel.locator("h3 a")).to_have_attribute("href", f"/articles/{article_id}")
        if javascript:
            assert page.url == initial
            expect(search).to_have_value("поиск")
            expect(panel.get_by_role("link", name="Другая")).to_be_focused()
        else:
            assert "?another=" in page.url


def test_few_candidates(tmp_path, library, browser):
    a, _, c, *_ = library
    catalog = Catalog(tmp_path)
    catalog.record_verification(a, "check")
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.goto("/")
    panel = page.locator("#suggestion")
    expect(panel.get_by_role("link", name="Другая")).to_have_count(0)
    expect(panel.get_by_role("link", name="Gamma")).to_be_visible()
    catalog.record_verification(c, "check")
    page.reload()
    expect(panel.get_by_role("link", name="Читать")).to_have_count(0)
    expect(panel.get_by_role("link", name="Другая")).to_have_count(0)
    expect(panel).to_contain_text("Пока нет готовых статей.")
    panel.get_by_role("link", name="К обработке").click()
    expect(page).to_have_url("/processing")


def test_refresh_preserves_selection(tmp_path, library, browser):
    a, b, c, *_ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.clock.install()
    page.goto(f"/?another={c}")
    panel = page.locator("#suggestion")
    expect(panel).to_have_attribute("data-suggestion", str(a))
    search = page.locator("[name=q]")
    search.fill("Анна")
    page.locator("summary", has_text="Добавить статью").click()
    draft = page.get_by_label("Ссылка на статью")
    draft.fill("https://habr.com/ru/articles/99/")
    sync = page.get_by_role("button", name="Обновить сейчас")
    catalog = Catalog(tmp_path)
    files = Files(tmp_path)
    for i in range(3):
        if i == 1:
            html = files.put(
                b,
                "v1",
                "html",
                b'<article data-article-id="2"><h1>Beta</h1>'
                b'<div id="post-content-body">Beta</div></article>',
            )
            md = files.put(b, "v1", "md", b"Beta")
            catalog.import_snapshot([replace(catalog.get(b), status="saved", html=html, md=md)])
        with page.expect_response(
            lambda r: r.request.resource_type == "fetch", timeout=2000
        ) as response:
            if i == 2:
                sync.click()
            else:
                page.clock.fast_forward(5100)
        params = parse_qs(urlsplit(response.value.url).query)
        assert "another" not in params and params.get("suggestion") == [str(a)]
        expect(sync).not_to_have_attribute("aria-busy", "true")
        expect(panel).to_have_attribute("data-suggestion", str(a))
        expect(search).to_have_value("Анна")
        expect(draft).to_be_visible()
        expect(draft).to_have_value("https://habr.com/ru/articles/99/")
        expect(sync if i == 2 else draft).to_be_focused()
        expect(page.locator("#metrics .saved dd")).to_have_text("4" if i else "3")
    catalog.record_verification(a, "check")
    catalog.record_verification(c, "check")
    sync.click()
    expect(panel.get_by_role("link", name="Beta")).to_be_visible()
    catalog.record_verification(b, "check")
    sync.click()
    expect(panel).to_contain_text("Пока нет готовых статей.")


def test_another_during_poll(library, browser):
    a, _, c, *_ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.clock.install()
    page.goto(f"/?suggestion={a}")
    stalled = []
    page.route("**/*suggestion=*", stalled.append, times=1)
    with page.expect_request("**/*suggestion=*"):
        page.clock.fast_forward(5100)
    page.get_by_role("link", name="Другая").click()
    expect(page.locator("#suggestion")).to_have_attribute("data-suggestion", str(c), timeout=1200)


def test_random_collection(library, browser):
    a, _, c, *_ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.goto("/")
    panel = page.locator("#suggestion")
    selected = int(panel.get_attribute("data-suggestion"))
    panel.get_by_role("link", name="Подборка").click(timeout=1200)
    expect(page.locator("nav [aria-current=page]")).to_have_text("Обзор")
    collection = page.locator("#collection")
    cards = collection.get_by_role("link", name="Читать:")
    titles = {a: "Alpha", c: "Gamma"}
    expect(cards).to_have_count(2)
    expect(cards.first).to_have_accessible_name("Читать: " + titles[selected])
    page.get_by_role("link", name="Перемешать").click(timeout=1200)
    expect(page).to_have_url("/collection")
    expect(cards).to_have_count(2)
    for title in titles.values():
        expect(collection.get_by_role("link", name=title, exact=True)).to_be_visible()
    collection.get_by_role("link", name="Читать: Gamma").click()
    expect(page.locator(".prose")).to_contain_text("Local Gamma")


def test_collection_round_trip(library, browser):
    c = library[2]
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.goto(f"/collection?first={c}")
    cards = page.locator("#collection p a:first-child")
    expect(cards).to_have_text(["Gamma", "Alpha"])
    page.get_by_role("link", name="Читать: Gamma").click()
    page.get_by_role("link", name="К карточке статьи").click()
    back = page.get_by_role("link", name="В подборку")
    back.click(timeout=1200)
    expect(cards).to_have_text(["Gamma", "Alpha"])
    cards.last.click()
    page.get_by_role("button", name="Пересобрать Markdown").click()
    expect(page.get_by_text("В очереди", exact=True)).to_be_visible()
    back.click()
    expect(cards).to_have_text(["Gamma", "Alpha"])


def test_invalid_collection(library, browser):
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    for query in (
        "",
        "1,1",
        "1,2,3,4,5,6",
        "1,,2",
        "1&collection=2",
        "0",
        "-1",
        "01",
        str(2**63),
        "https://outside.test/",
    ):
        assert page.goto("/collection?collection=" + query).status == 422, query
    assert page.goto("/articles/1?collection=1,1").status == 422
    assert page.goto("/articles/1/read?collection=1,1").status == 422


def test_stale_collection(tmp_path, library, browser):
    a, b, c, _, e, _ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    page.goto(f"/articles/{c}?collection={c},{a},{b},{e},99&return=https://outside.test/")
    catalog = Catalog(tmp_path)
    catalog.record_verification(a, "check")
    page.get_by_role("link", name="В подборку").click()
    assert page.url.startswith(origin + "/collection?") and "outside" not in page.url
    expect(page.locator("#collection p a:first-child")).to_have_text(["Gamma"])
    page.goto(f"/collection?first={a}")
    expect(page.locator("#collection p a:first-child")).to_have_text(["Gamma"])


def test_invalid_first(library, browser):
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    for value in ("0", "01", "1&first=2", "1,2", "1&collection=2", str(2**63)):
        assert page.goto("/collection?first=" + value).status == 422, value


def test_unreadable_after_draw(tmp_path, library, browser):
    a, _, c, *_ = library
    chromium, origin = browser
    page = chromium.new_page(base_url=origin)
    external = []

    def local_only(route):
        if route.request.url.startswith(origin + "/"):
            route.continue_()
        else:
            external.append(route.request.url)
            route.abort()

    page.route("**/*", local_only)
    page.goto(f"/?suggestion={a}")
    panel = page.locator("#suggestion")
    expect(panel.get_by_role("link", name="Alpha")).to_be_visible()
    (tmp_path / "target" / Catalog(tmp_path).get(a).html.key).write_bytes(b"broken")
    with page.expect_response(f"**/articles/{a}/read") as response:
        panel.get_by_role("link", name="Читать").click()
    assert response.value.status == 409
    expect(page.get_by_role("alert")).to_contain_text("Файл повреждён")
    page.goto(f"/?suggestion={a}")
    expect(panel).to_have_attribute("data-suggestion", str(c), timeout=1200)
    expect(panel.get_by_role("link", name="Другая")).to_have_count(0)
    panel.get_by_role("link", name="Читать").click()
    expect(page.locator(".prose")).to_contain_text("Local Gamma")
    assert not external
