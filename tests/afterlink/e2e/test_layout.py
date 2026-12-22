from dataclasses import replace

from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.ports import Record


def test_theme_and_visible_links(server, library):
    with server() as client, sync_playwright() as playwright:
        page = playwright.chromium.launch().new_page(
            base_url=str(client.base_url), color_scheme="light"
        )
        page.goto("/?suggestion=1")
        for selector in ("#authors .rank", "#topics a", "#suggestion h3 a", "#metrics a"):
            expect(page.locator(selector).first).to_have_css("text-decoration-line", "underline")
        toggle = page.locator("#theme button")
        expect(toggle).to_have_count(1)
        expect(toggle.locator("svg:visible")).to_have_count(1)
        expect(toggle).to_have_accessible_name("Тема: системная. Переключить на светлую")
        expect(toggle).to_have_css("width", "40px")
        expect(toggle.locator("svg:visible")).to_have_css("width", "20px")
        page.locator("#search").fill("Запрос")
        toggle.press("Enter")
        expect(toggle).to_be_focused()
        expect(toggle).to_have_attribute("title", "Тема: светлая. Переключить на тёмную")
        expect(toggle.locator('[data-mode="light"] svg')).to_be_visible()
        expect(page.locator("html")).to_have_css("color-scheme", "light")
        expect(page.locator("#search")).to_have_value("Запрос")
        page.goto("/articles/1/read?size=10")
        expect(page.locator("script")).to_have_count(0)
        expect(page.locator("html")).to_have_css("color-scheme", "light")
        toggle.click()
        expect(toggle.locator('[data-mode="dark"] svg')).to_be_visible()
        expect(page.locator("html")).to_have_css("color-scheme", "dark")
        assert page.url.endswith("/articles/1/read?size=10")
        page.goto("/collection")
        articles = page.locator("#collection p")
        titles = articles.all_text_contents()
        toggle.click()
        expect(articles).to_have_text(titles)
        page.goto("/processing")
        expect(page.locator("html")).to_have_css("color-scheme", "light dark")
        for mode in ("light", "dark", "auto"):
            toggle.click()
            expect(toggle.locator("svg:visible")).to_have_count(1)
            expect(toggle.locator(f'[data-mode="{mode}"] svg')).to_be_visible()
            expect(page.locator("html")).to_have_attribute("data-theme", mode)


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
                brand = page.get_by_role("link", name="Afterlink", exact=True)
                expect(brand).to_be_visible()
                expect(brand).to_have_attribute("href", "/")
                name, separator, product = page.title().rpartition(" · ")
                assert name and separator and product == "Afterlink"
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
