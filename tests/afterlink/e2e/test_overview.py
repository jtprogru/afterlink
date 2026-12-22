from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.ports import Record


def test_top_topics(server, tmp_path):
    with server() as client, sync_playwright() as pw:
        Catalog(tmp_path).merge_batch(
            [
                Record(i, f"https://habr.com/ru/articles/{i}/", hubs=(f"Тема {i:02}",))
                for i in range(10, 0, -1)
            ],
            "json",
        )
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/")
        expect(page.locator("#topics .bar a:first-child")).to_have_text(
            [f"Тема {i:02}" for i in range(1, 9)]
        )
        page.get_by_text("Все тематики", exact=False).click()
        page.wait_for_load_state()
        page.locator("#topic").select_option(label="Тема 10", timeout=1200)
        expect(page.locator("tbody tr")).to_have_count(1)
        expect(page.locator("#article-10")).to_be_visible()


def test_refresh_failure_recovery(server, tmp_path, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.clock.install()
        polls = []
        page.on(
            "request", lambda req: polls.append(req.url) if req.resource_type == "fetch" else None
        )
        page.goto("/")
        catalog = Catalog(tmp_path)
        catalog.merge_batch([Record(7, "https://habr.com/ru/articles/7/")], "manual")
        page.route("**/?*", lambda route: route.fulfill(status=503), times=1)
        page.clock.fast_forward(5100)
        expect(page.locator("#notice.stale")).to_contain_text("Не удалось обновить")
        expect(page.locator("#metrics .total dd")).to_have_text("6")
        page.clock.fast_forward(5100)
        expect(page.locator("#metrics .total dd")).to_have_text("7")
        expect(page.locator("#notice.stale")).to_have_count(0)
        page.evaluate(
            "Object.defineProperty(document, 'hidden', {value: true, configurable: true});"
            "document.dispatchEvent(new Event('visibilitychange'))"
        )
        page.clock.fast_forward(61000)
        assert len(polls) == 2
        page.locator("#interval").select_option("0")
        page.evaluate(
            "delete document.hidden; document.dispatchEvent(new Event('visibilitychange'))"
        )
        page.clock.fast_forward(61000)
        assert len(polls) == 2
        page.goto("/articles/1/read")
        expect(page.locator("script")).to_have_count(0)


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


def test_summary_links(server, library):
    a, b, c, d, e, f = library
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        for index, expected in enumerate([library, (a, c, d), (b, f), (c, e, f)]):
            page.goto("/")
            assert page.locator("#metrics dd").all_text_contents() == ["6", "3", "2", "3"]
            page.locator("#metrics a").nth(index).click()
            assert [
                link.get_attribute("id") for link in page.locator("tbody a[id^=article-]").all()
            ] == [f"article-{i}" for i in expected]


def test_metric_to_reader_and_back(server, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/")
        page.get_by_role("link", name="Можно читать локально").click(timeout=1500)
        expect(page.locator("tbody tr")).to_have_count(3)
        page.get_by_role("link", name="Читать: Delta").click()
        expect(page.locator(".prose")).to_contain_text("Local Delta")
        page.get_by_role("link", name="К карточке статьи").click()
        page.get_by_role("link", name="В каталог").click()
        assert "readable=1" in page.url
        expect(page.locator("tbody tr")).to_have_count(3)


def test_empty_library(server):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/")
        expect(page.locator("#dashboard")).to_contain_text("чтобы читать статью без интернета")
        expect(page.locator("#dashboard code")).to_have_text("make afterlink-worker")
        expect(page.locator("progress, a[href*='/read']")).to_have_count(0)
        expect(page.get_by_role("link", name="Импорт", exact=True)).to_be_visible()
        page.locator("summary", has_text="Добавить статью").click()
        page.get_by_label("Ссылка на статью").fill("https://habr.com/ru/articles/1/")
        page.get_by_role("button", name="Добавить", exact=True).click()
        page.locator(".brand").click()
        expect(page.locator(".total dd")).to_have_text("1")
        expect(page.get_by_text("Пока нет готовых статей.")).to_be_visible()
        page.goto("/catalog?status=saved")
        page.get_by_role("link", name="Показать все статьи").click()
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
