import time

from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.batches import Batches
from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.adapters.jobs import Jobs
from afterlink.ports import Record


def test_catalog_polling_and_article_completion(server, tmp_path):
    with server() as client, sync_playwright() as playwright:
        origin = str(client.base_url).rstrip("/")
        page = playwright.chromium.launch().new_page(viewport={"width": 320, "height": 700})
        page.clock.install()
        page.goto(origin + "/catalog")
        field = page.get_by_label("Ссылка на статью")
        expect(field).to_be_hidden()
        page.locator("summary", has_text="Добавить статью").click()
        draft = "https://habr.com/ru/articles/99/"
        field.fill(draft)
        catalog = Catalog(tmp_path)
        record = Record(7, "https://habr.com/ru/articles/7/")
        catalog.merge_batch([record], "manual")
        jobs = Jobs(tmp_path)
        jobs.enqueue(7)
        page.clock.fast_forward(5100)
        expect(page.get_by_text("В очереди", exact=True)).to_be_visible()
        expect(field).to_be_focused()
        expect(field).to_have_value(draft)
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")

        page.get_by_label("Автообновление").select_option("0")
        now = time.time()
        jobs.heartbeat(now)
        job = jobs.claim("local", now, 60)
        page.clock.fast_forward(61000)
        expect(page.get_by_text("В очереди", exact=True)).to_be_visible()
        page.route(origin + "/catalog", lambda route: route.fulfill(status=503), times=1)
        refresh = page.get_by_role("button", name="Обновить сейчас")
        refresh.click()
        expect(page.get_by_role("status")).to_contain_text("Не удалось обновить")
        expect(field).to_have_value(draft)
        refresh.click()
        expect(page.get_by_text("В работе", exact=True)).to_be_visible()
        expect(page.get_by_role("link", name="Обработчик активен")).to_be_visible()
        page.get_by_role("link", name="Статья №7").click()
        expect(page.get_by_label("Автообновление")).to_have_value("0")
        page.get_by_label("Автообновление").select_option("15")
        files = Files(tmp_path)
        html = files.put(7, "test", "html", b"article")
        md = files.put(7, "test", "md", b"markdown")
        jobs.complete(job, Record(7, record.url, "Заголовок"), html, md, now + 1)
        page.clock.fast_forward(15100)
        expect(page.get_by_role("heading", name="Заголовок")).to_be_visible()
        expect(page.get_by_role("link", name="Скачать Markdown")).to_be_visible()
        expect(page.get_by_role("button", name="Пересобрать Markdown")).to_be_visible()
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")


def test_manual_publication_empties_last_error_page(server, tmp_path):
    with server() as client, sync_playwright() as pw:
        records = [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(1, 12)]
        Catalog(tmp_path).merge_batch(records, "json")
        jobs, files = Jobs(tmp_path), Files(tmp_path)
        for record in records:
            jobs.enqueue(record.id)
            job = jobs.claim("test", 10, 30)
            jobs.record_check(job, 11, "HTTP 403", unavailable=True)
            jobs.fail(job, "HTTP 403", 12, source_failure=True)
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.clock.install()
        page.goto("/catalog?size=10&page=2&status=errors&unavailable=1")
        expect(page.locator("#article-11")).to_be_visible()
        html = files.put(11, "browser", "html", b"HTML")
        jobs.enqueue(11, "refresh", html=html)
        page.clock.fast_forward(5100)
        expect(page.locator("tbody .queued")).to_be_visible()
        expect(page.locator("tbody .failed")).to_be_visible()
        md = files.put(11, "browser", "md", b"Markdown")
        jobs.complete(jobs.claim("test", 20, 30), records[-1], html, md, 21)
        page.clock.fast_forward(5100)
        expect(page.locator("#article-11")).to_have_count(0)
        expect(page.locator(".range")).to_have_text("Показано 1–10 из 10")
        expect(page.locator(".pager, #notice.stale")).to_have_count(0)
        assert "page=1" in page.locator("#article-1").get_attribute("href")
        page.locator("#metric-saved").click()
        expect(page.locator("#article-11")).to_be_visible()
        page.get_by_label("Сохранены из браузера", exact=True).check()
        expect(page.locator("#applied")).to_contain_text("Сохранены из браузера")
        expect(page.locator("#unavailable")).to_be_checked()
        expect(page.locator("#status")).to_have_value("saved")
        expect(page.locator("tbody .badge")).to_have_text(["Сохранена", "Из браузера"])
        expect(page.locator("#read-11")).to_be_visible()


def test_batch_progress_preserves_preview_and_edits(server, tmp_path):
    with server() as client, sync_playwright() as playwright:
        catalog = Catalog(tmp_path)
        catalog.merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in (1, 2)], "json"
        )
        batches = Batches(tmp_path)
        batches.start(1)
        page = playwright.chromium.launch().new_page()
        page.goto(str(client.base_url).rstrip("/") + "/processing?period=10")
        page.locator("summary").click()
        page.locator("#limit").fill("4")
        zone = page.get_by_label("Часовой пояс")
        expect(zone).to_have_value("UTC")
        zone.select_option("Europe/Moscow")
        expect(page.locator("#recheck")).to_be_visible()
        expect(page.get_by_role("button", name="Включить расписание")).to_be_hidden()
        catalog.merge_batch([Record(3, "https://habr.com/ru/articles/3/")], "manual")
        jobs = Jobs(tmp_path)
        now = time.time()
        jobs.fail(jobs.claim("test", now, 60), "HTTP 404", now + 1)
        page.get_by_role("button", name="Обновить сейчас").click()
        expect(page.get_by_role("progressbar")).to_have_attribute("value", "1")
        expect(page.get_by_text("HTTP 404", exact=False)).to_be_visible()
        expect(page.get_by_role("button", name="Пауза", exact=True)).to_have_count(0)
        expect(page.get_by_label("Статья №1")).to_be_visible()
        expect(page.locator("#limit")).to_have_value("4")
        expect(zone).to_have_value("Europe/Moscow")
        expect(page.locator("#recalculate")).to_be_visible()
        expect(page.locator("[name=expected]")).to_have_value("2")
        page.get_by_role("button", name="Проверить расписание").click()
        expect(zone).to_have_value("Europe/Moscow")
        expect(page.get_by_role("button", name="Включить расписание")).to_be_visible()
        page.set_viewport_size({"width": 320, "height": 700})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
