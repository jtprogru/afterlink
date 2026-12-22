from base64 import b64decode
from dataclasses import replace

import pytest
from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.adapters.jobs import Jobs
from afterlink.images import image_id
from afterlink.ports import Record


@pytest.mark.parametrize("javascript,width", [(False, 320), (True, 1280)])
def test_local_reader(server, tmp_path, javascript, width):
    with server() as client, sync_playwright() as playwright:
        origin = str(client.base_url).rstrip("/")
        catalog = Catalog(tmp_path)
        files = Files(tmp_path)
        catalog.merge_batch([Record(17, "https://habr.com/ru/articles/17/", "Пример")], "manual")
        image = "https://habrastorage.org/files/image.png"
        html = f'''<article data-article-id="17"><h1>Пример</h1><div id="post-content-body">
            <a href="#intro">К разделу</a><h2 id="intro">Раздел</h2>
            <p onclick="alert(1)">Содержимое</p>
            <pre><code>{"print(42)" * 40}</code></pre>
            <table><tr><th>Тема</th><td>Таблица</td></tr></table>
            <details><summary>Подробнее</summary>Подробности</details>
            <img src="{image}" alt="Схема" srcset="https://outside.test/pic 1x">
            <img src="https://outside.test/a" alt="Пропущено">
            <script>fetch('https://outside.test/')</script>
            <iframe src="https://outside.test/"></iframe></div></article>'''
        ref = files.put(17, "v1", "html", html.encode())
        catalog.import_snapshot([replace(catalog.get(17), html=ref, status="html")])
        png = b64decode(
            "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
        )
        files.put(17, f"{ref.sha256}.{image_id(image)}", "img", png)
        browser = playwright.chromium.launch()
        page = browser.new_page(
            java_script_enabled=javascript, viewport={"width": width, "height": 800}
        )
        external = []

        def local_only(route):
            if route.request.url.startswith(origin + "/"):
                route.continue_()
            else:
                external.append(route.request.url)
                route.abort()

        page.route("**/*", local_only)
        page.goto(origin)
        page.get_by_role("link", name="Каталог", exact=True).click()
        expect(page).to_have_url(origin + "/catalog")
        if javascript:
            page.get_by_label("Карточки").check()
        read_link = page.get_by_role("link", name="Читать: Пример")
        expect(read_link.locator(".icon")).to_be_visible()
        read_link.click()
        expect(page).to_have_url(origin + "/articles/17/read")
        page.get_by_role("link", name="К разделу").click()
        expect(page).to_have_url(origin + "/articles/17/read#section-intro")
        expect(page.get_by_role("heading", name="Раздел")).to_be_visible()
        expect(page.get_by_text("Содержимое")).to_be_visible()
        expect(page.locator("pre code")).to_contain_text("print(42)")
        expect(page.get_by_role("cell", name="Таблица")).to_be_visible()
        page.get_by_text("Подробнее").click()
        expect(page.locator("details")).to_have_attribute("open", "")
        expect(page.locator(".missing-image")).to_contain_text("Пропущено")
        expect(page.locator("[data-live],script,iframe,[onclick]")).to_have_count(0)
        expect(page.get_by_alt_text("Схема")).to_have_js_property("naturalWidth", 1)
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.get_by_text("К карточке статьи").click()
        expect(page.get_by_role("button", name="Скачать изображения")).to_be_visible()
        page.get_by_role("link", name="Читать", exact=True).click()
        expect(page.get_by_text("Локальная копия")).to_be_visible()
        page.get_by_text("К карточке статьи").click()
        page.get_by_role("button", name="Обновить с сайта").click()
        expect(page.get_by_text("В очереди", exact=True)).to_be_visible()
        assert Jobs(tmp_path).latest(17).mode == "refresh"
        expect(page.get_by_role("link", name="Читать", exact=True)).to_be_visible()
        assert not external
        browser.close()
