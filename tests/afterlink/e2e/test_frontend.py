from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.ports import Record


def test_edited_limit_needs_new_preview(server, tmp_path):
    with server() as client, sync_playwright() as pw:
        Catalog(tmp_path).merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in (1, 2)], "manual"
        )
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/processing?limit=1")
        start = page.get_by_role("button", name="Обработать ожидающие")
        expect(start).to_be_visible()
        page.locator("#limit").fill("2")
        expect(start).to_be_hidden(timeout=1000)
        page.locator("#sync").click()
        expect(page.locator("#notice")).to_have_text("Данные обновлены")
        expect(page.locator("#recalculate")).to_be_visible()
        page.get_by_role("button", name="Рассчитать").click()
        expect(start).to_contain_text("(2)")
