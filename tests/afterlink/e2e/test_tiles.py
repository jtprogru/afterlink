import pytest
from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.ports import Record


@pytest.fixture
def overview(server, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.set_default_timeout(2500)
        page.goto("/")
        yield page


def check_rows(page, *expected):
    assert [a.get_attribute("id") for a in page.locator("tbody a[id^=article-]").all()] == [
        f"article-{i}" for i in expected
    ]


def test_sparse_metadata(server, tmp_path):
    from afterlink.catalog import parse_url

    with server() as client, sync_playwright() as pw:
        catalog = Catalog(tmp_path)
        catalog.merge_batch([Record(*parse_url("https://medium.com/p/9f9e6005e9ed"))], "manual")
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/")
        expect(
            page.locator("#topics, #years, #authors, #labels, #complexity, #discovery")
        ).to_have_count(0)
        for selector in ("#search", ".add summary", "#metrics", "#articles", "#recent a.rank"):
            expect(page.locator(selector)).to_be_visible()
        page.locator("#recent a.rank").click()
        expect(page.locator("h1")).to_contain_text("Статья №")


def test_archive_breakdown(overview, library):
    a, _, c, d, e, f = library
    for index, expected in enumerate([(a, c, d), (a, c), (), (d,), (e,), (c,), (c, e, f)]):
        links = overview.locator("#archive a[href^='/catalog']")
        links.nth(index).click()
        check_rows(overview, *expected)
        overview.goto("/")
    overview.locator("#archive a[href='/processing']").click()
    assert overview.url.endswith("/processing")
    expect(overview.get_by_role("button", name="Пауза", exact=True)).to_have_count(0)


def test_topic_drilldown(overview, library):
    a, b, *_ = library
    overview.get_by_role("link", name="Python", exact=True).click()
    check_rows(overview, a, b)
    overview.goto("/")
    overview.get_by_role("link", name="Python: локально 1").click()
    check_rows(overview, a)


def test_publication_types(overview, library):
    _, b, _, _, e, _ = library
    overview.locator("#labels").get_by_text("Обзор", exact=True).click()
    check_rows(overview, b, e)


def test_known_complexity(overview, library):
    overview.locator("#complexity").get_by_text("Средний").click()
    check_rows(overview, library[0])


def test_recent_additions(overview):
    overview.locator("#recent").get_by_text("Alpha").click()
    assert overview.url.endswith("/articles/1")
    overview.goto("/")
    overview.locator("#recent").get_by_text("Все →").click()
    assert overview.url.endswith("/catalog")


def test_archive_discovery(overview, tmp_path, library):
    a, _, c, _, e, _ = library
    panel = overview.locator("#discovery")
    cards = panel.locator("a.rank")
    assert cards.all_text_contents() == ["Alpha", "Gamma", "Echo"]
    assert [a.get_attribute("href") for a in panel.locator(".read-link").all()] == [
        f"/articles/{i}/read" for i in (a, c)
    ]
    assert cards.last.get_attribute("href") == f"/articles/{e}"
    Catalog(tmp_path).merge_batch(
        [Record(7, "https://habr.com/ru/articles/7/", "Old", published_at="2000-01-01")], "json"
    )
    overview.reload()
    before = cards.all_text_contents()
    panel.get_by_text("Показать другие").click()
    expect(cards).not_to_have_text(before)
    assert len(set(cards.all_text_contents())) == 3


def test_top_authors(overview, tmp_path):
    Catalog(tmp_path).merge_batch(
        [Record(i, f"https://habr.com/ru/articles/{i}/", author=f"Я{i}") for i in range(7, 11)],
        "manual",
    )
    overview.reload()
    expect(overview.locator("#authors .rank")).to_have_count(5)
    overview.get_by_text("Все авторы", exact=False).click()
    overview.wait_for_load_state()
    overview.locator("#author").select_option(label="Я9")
    expect(overview.locator("tbody tr")).to_have_count(1)
    check_rows(overview, 9)


def test_publication_years(overview, library):
    a, _, c, *_ = library
    assert overview.locator("#years .bar a:first-child").all_text_contents() == [
        "2018",
        "2020",
        "2024",
        "2025",
    ]
    expect(overview.locator("#years .bar").nth(2).locator("a")).to_have_text(["2024", "1", "0"])
    overview.get_by_role("link", name="2020", exact=True).click()
    check_rows(overview, a, c)
