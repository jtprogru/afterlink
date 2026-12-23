from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.ports import Record


def test_text_zoom_reflows_without_clipping(server, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(
            base_url=str(client.base_url), viewport={"width": 320, "height": 800}, has_touch=True
        )
        for path in (
            "/",
            "/catalog",
            "/processing",
            "/imports",
            "/articles/1",
            "/articles/1/read",
            "/collection",
            "/articles/999",
        ):
            page.goto(path)
            page.evaluate("document.documentElement.style.fontSize = '200%'")
            page.evaluate("document.querySelectorAll('details').forEach(el => el.open = true)")
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), path
            for link in page.locator(".top nav a").all():
                expect(link).to_be_in_viewport(ratio=1)


def test_grid_view_and_filter_options_survive_refresh(server, library, tmp_path):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/catalog")
        page.locator("#grid").check()
        page.set_viewport_size({"width": 320, "height": 800})
        page.reload()
        expect(page.locator(".views :checked")).to_be_visible(timeout=1000)
        expect(page.get_by_role("columnheader", name="Автор")).to_have_count(1)
        page.locator("#search").fill("черновик")
        Catalog(tmp_path).merge_batch(
            [Record(99, "https://habr.com/ru/articles/99/", "Пример", "Новый автор")], "json"
        )
        page.locator("#sync").click()
        expect(page.locator("#article-99")).to_be_visible()
        expect(page.locator("#author option", has_text="Новый автор")).to_have_count(1)
        expect(page.locator("#search")).to_have_value("черновик")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")


def test_live_dashboard_keeps_keyboard_focus_and_scroll(server, library, tmp_path):
    with server() as client, sync_playwright() as pw:
        catalog = Catalog(tmp_path)
        catalog.merge_batch(
            [
                Record(i, f"https://habr.com/ru/articles/{i}/", published_at=f"{1970 + i}-01-01")
                for i in range(10, 30)
            ],
            "json",
        )
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/")
        link = page.locator("#years .bar a:first-child").last
        link.focus()
        scroll = page.locator("#years .bars").evaluate("el => el.scrollTop")
        assert scroll > 0
        catalog.merge_batch([Record(30, "https://habr.com/ru/articles/30/")], "manual")
        page.locator("#sync").evaluate("button => button.click()")
        expect(page.locator("#count-total")).to_have_text("27")
        expect(link).to_be_focused(timeout=1000)
        assert page.locator("#years .bars").evaluate("el => el.scrollTop") == scroll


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
