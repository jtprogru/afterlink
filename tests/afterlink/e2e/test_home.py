import json
from pathlib import Path

from playwright.sync_api import expect, sync_playwright


def test_form_without_javascript(server):
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch()
        page = browser.new_page(java_script_enabled=False)
        external = []

        def local_only(route):
            if route.request.url.startswith(origin + "/"):
                route.continue_()
            else:
                external.append(route.request.url)
                route.abort()

        page.route("**/*", local_only)
        try:
            with server() as client:
                origin = str(client.base_url).rstrip("/")
                page.goto(origin)
                expect(
                    page.get_by_text("Добавьте ссылку, затем нажмите «Обработать»")
                ).to_be_visible()
                field = page.get_by_label("Ссылка на статью")
                expect(field).to_be_hidden()
                page.locator("summary", has_text="Добавить статью").click(timeout=1500)
                expect(page.get_by_text("Сохранится только ссылка")).to_be_visible()
                field.fill("https://other.invalid/example")
                page.get_by_role("button", name="Добавить", exact=True).click()
                expect(page.locator("h1")).to_contain_text("Обзор")
                expect(page.locator(".top [aria-current]")).to_have_text("Обзор", timeout=1000)
                expect(field).to_have_value("https://other.invalid/example")
                expect(page.get_by_role("alert")).to_be_visible()
                field.fill("https://habr.com/ru/articles/123/")
                page.get_by_role("button", name="Добавить", exact=True).click()
                expect(page.get_by_role("heading", name="Статья №123")).to_be_visible()
                page.get_by_role("link", name="Импорт").click()
                records = [
                    dict(
                        id=str(i),
                        url=f"https://habr.com/en/articles/{i}/",
                        title=f"Title {i}",
                        author="Alex",
                        publishedAt="2026-01-02",
                        hubs=[],
                        page=1,
                    )
                    for i in [123, 456]
                ]
                page.get_by_label("Файл JSON").set_input_files(
                    {
                        "name": "import.json",
                        "mimeType": "application/json",
                        "buffer": json.dumps(records).encode(),
                    }
                )
                page.get_by_role("button", name="Предпросмотр").click()
                expect(page.get_by_text("План изменений")).to_be_visible()
                page.get_by_role("button", name="Подтвердить импорт").click()
                expect(page.get_by_text("Добавлено: 1")).to_be_visible()
                expect(page.get_by_text("Дополнено: 1")).to_be_visible()
            with server():
                page.goto(origin)
                page.get_by_role("navigation", name="Разделы").get_by_text("Каталог").click()
                expect(page.get_by_role("link", name="Title 456")).to_be_visible()
                page.get_by_role("link", name="Title 123").click()
                page.get_by_role("button", name="Обработать").click()
                expect(page.get_by_text("В очереди", exact=False)).to_be_visible()
                page.get_by_role("link", name="Обработка", exact=True).click()
                page.get_by_role("button", name="Обработать ожидающие (1)").click()
                batch = page.locator(".batch").filter(has_text="Партия №")
                batch.get_by_role("button", name="Пауза", exact=True).click()
                batch.get_by_role("button", name="Продолжить").click()
                batch.get_by_role("button", name="Остановить").click()
                page.get_by_role("button", name="Проверить расписание").click()
                page.get_by_role("button", name="Включить расписание").click()
                page.get_by_role("button", name="Выключить расписание").click()
                expect(page.get_by_text("Расписание выключено", exact=False)).to_be_visible()
            assert not external
        except Exception:
            page.screenshot(path=Path("test-results/home.png"))
            raise
        finally:
            browser.close()
