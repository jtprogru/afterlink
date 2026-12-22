from dataclasses import replace

import pytest
from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.ports import Record


@pytest.mark.parametrize("javascript,width", [(False, 320), (True, 1280)])
def test_filter_jump_and_compact_view(server, tmp_path, javascript, width):
    with server() as client, sync_playwright() as playwright:
        catalog = Catalog(tmp_path)
        records = [
            Record(i, f"https://habr.com/ru/articles/{i}/", f"Запись {i}") for i in range(1, 104)
        ]
        catalog.merge_batch(records, "json")
        catalog.import_snapshot([replace(catalog.get(i), status="saved") for i in range(1, 4)])
        browser = playwright.chromium.launch()
        page = browser.new_page(
            java_script_enabled=javascript, viewport={"width": width, "height": 800}
        )
        page.set_default_timeout(5000)
        page.goto(str(client.base_url))
        page.get_by_role("link", name="Каталог", exact=True).click()
        page.wait_for_load_state()
        page.get_by_role("link", name="Ожидают", exact=True).click()
        expect(page.locator(".range")).to_have_text("Показано 1–25 из 100")
        page.get_by_label("На странице", exact=True).select_option("10")
        if not javascript:
            page.get_by_role("button", name="Применить").click()
        expect(page.locator(".range")).to_have_text("Показано 1–10 из 100")
        page.wait_for_load_state()
        expect(page.get_by_label("Список", exact=True)).to_be_checked()
        rows = page.locator("tbody tr")
        first = rows.first
        height = first.bounding_box()["height"]
        if javascript:
            assert rows.nth(1).bounding_box()["y"] > first.bounding_box()["y"]
            page.get_by_label("Карточки").check()
            assert rows.nth(1).bounding_box()["y"] == first.bounding_box()["y"]
        compact = page.get_by_label("Компактный список")
        compact.check()
        assert first.bounding_box()["height"] < height
        page.locator("#page-top").fill("8")
        if javascript:
            catalog.record_verification(103, "check")
            page.get_by_role("button", name="Обновить сейчас").click()
            expect(page.locator(".range")).to_have_text("Показано 1–10 из 99")
            expect(page.locator("#page-top")).to_have_value("8")
        page.locator(".jump button").first.click()
        expect(first).to_contain_text("Запись 74")
        page.wait_for_load_state()
        if javascript:
            expect(compact).to_be_checked()
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.get_by_role("link", name="Следующая страница").last.click()
        expect(first).to_contain_text("Запись 84")
        page.get_by_role("link", name="Запись 84", exact=True).click()
        page.get_by_role("link", name="В каталог").click()
        page.wait_for_load_state()
        expect(first).to_contain_text("Запись 84")
        page.get_by_label("Статус", exact=True).select_option("saved")
        if not javascript:
            page.get_by_role("button", name="Применить").click()
        expect(page.locator(".range")).to_have_text("Показано 1–3 из 3")
        browser.close()
