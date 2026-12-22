from dataclasses import replace

from playwright.sync_api import expect, sync_playwright

from habr_web.adapters.catalog import Catalog
from habr_web.adapters.files import Files
from habr_web.ports import Record


def test_shared_page_layout(server, tmp_path):
    with server() as client, sync_playwright() as playwright:
        catalog = Catalog(tmp_path)
        catalog.merge_batch([Record(1, "https://habr.com/ru/articles/1/", "Пример")], "manual")
        html = (
            '<article data-article-id="1"><h1>Пример</h1>'
            '<div id="post-content-body"><p>Текст</p></div></article>'
        )
        ref = Files(tmp_path).put(1, "v1", "html", html.encode())
        catalog.import_snapshot([replace(catalog.get(1), html=ref, status="html")])
        browser = playwright.chromium.launch()
        page = browser.new_page(base_url=str(client.base_url))
        for width in (320, 768, 1440):
            baseline = None
            page.set_viewport_size({"width": width, "height": 800})
            for path, section in [
                ("/", "Обзор"),
                ("/catalog", "Каталог"),
                ("/imports", "Импорт"),
                ("/processing", "Обработка"),
                ("/articles/1", "Каталог"),
                ("/articles/1/read", "Каталог"),
                ("/articles/999", "Каталог"),
                ("/?page=0", "Каталог"),
            ]:
                response = page.goto(path)
                if path == "/?page=0":
                    assert response.status == 422
                nav = page.get_by_role("navigation", name="Разделы")
                expect(nav.get_by_role("link")).to_have_text(
                    ["Обзор", "Каталог", "Импорт", "Обработка"]
                )
                expect(nav.locator("[aria-current=page]")).to_have_text(section)
                expect(page.locator(".brand")).to_have_attribute("href", "/")
                if path in ("/articles/1", "/articles/999"):
                    expect(page.get_by_role("link", name="В каталог")).to_have_attribute(
                        "href", "/catalog"
                    )
                title = page.locator("h1")
                expect(title).to_be_visible()
                layout = [link.bounding_box() for link in nav.get_by_role("link").all()]
                heading = page.locator(".heading").bounding_box()
                assert title.bounding_box()["x"] == heading["x"]
                layout.append(heading)
                if baseline is None:
                    baseline = layout
                assert layout == baseline, (width, path)
                assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        browser.close()
