from playwright.sync_api import expect, sync_playwright

from habr_web.adapters.catalog import Catalog
from habr_web.ports import Record


def test_search_title_author(server, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/")
        field = page.locator("[name=q]")
        field.fill("анНА", timeout=1200)
        field.blur()
        assert page.url.endswith("/")
        page.get_by_role("button", name="Найти").click()
        assert "/catalog?" in page.url
        expect(page.locator("tbody tr")).to_have_count(3)
        field.fill("Beta")
        field.blur()
        expect(page.locator("tbody tr")).to_have_count(3)
        field.press("Enter")
        expect(page.locator("tbody tr")).to_have_count(1)


def test_legacy_anchor(server, tmp_path):
    with server() as client, sync_playwright() as pw:
        Catalog(tmp_path).merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(1, 27)], "json"
        )
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/#articles")
        expect(page.locator("#articles")).to_have_text("Открыть каталог")
        page.goto("/?page=2&size=10#articles")
        assert page.url.endswith("/catalog?page=2&size=10#articles")
        expect(page.locator("#articles tbody tr")).to_have_count(10)
        for link in page.locator(".pager a").all():
            assert link.get_attribute("href").startswith("/catalog?")
        for form in page.locator("#filters, .jump").all():
            assert form.get_attribute("action") == "/catalog#articles"
