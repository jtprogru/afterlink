from dataclasses import replace
from urllib.parse import parse_qsl, urlencode, urlsplit

import pytest
from playwright.sync_api import expect, sync_playwright

from afterlink.adapters.catalog import Catalog
from afterlink.app import create_app
from afterlink.ports import Record


def test_quick_status_in_place(server, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(
            base_url=str(client.base_url), viewport={"width": 1280, "height": 600}
        )
        page.goto("/catalog?" + urlencode(dict(q="Анна", size=10, sort="title", page=1)))
        page.locator("#compact").check()
        page.locator("#search").fill("черновик")
        page.evaluate("window.initialDocument = document; scrollTo(0, 60)")
        before = page.evaluate("scrollY")
        saved = page.locator("#metric-saved")
        saved.focus()
        saved.press("Enter")
        expect(page.locator("#status")).to_have_value("saved")
        expect(saved).to_be_focused()
        expect(saved).to_have_attribute("aria-current", "true")
        expect(page.locator("#compact")).to_be_checked()
        expect(page.locator("#search")).to_have_value("черновик")
        expect(page.locator("#notice")).to_contain_text("из 2")
        expect(page.locator("#metrics .total dd")).to_have_text("3")
        expect(page.locator("tbody tr")).to_have_count(2)
        assert page.evaluate("window.initialDocument === document && scrollY") == before > 0
        assert not urlsplit(page.url).fragment
        assert dict(parse_qsl(urlsplit(page.url).query)) == dict(
            q="Анна", size="10", sort="title", status="saved"
        )
        page.locator("#sync").click()
        expect(page.locator("#notice")).to_have_text("Данные обновлены")
        expect(page.locator("tbody tr")).to_have_count(2)
        previous = page.url
        page.route("**/catalog?*", lambda route: route.fulfill(status=503), times=1)
        page.locator("#metric-html").click()
        expect(page.locator("#notice.stale")).to_be_visible()
        assert page.url == previous
        expect(page.locator("#status")).to_have_value("saved")
        page.locator("#metric-html").click()
        expect(page.locator("#collection .empty")).to_be_visible()
        page.locator("#metric-total").click()
        expect(page.locator("tbody tr")).to_have_count(3)
        expect(page.locator("#applied")).not_to_contain_text("Статус:")
        page.evaluate(
            "document.querySelector('#metric-html').click(); "
            "document.querySelector('#metric-saved').click()"
        )
        expect(page.locator("#status")).to_have_value("saved")
        expect(page.locator("tbody tr")).to_have_count(2)


@pytest.mark.parametrize("javascript", [False, True])
def test_attention_from_overview(server, library, javascript):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(
            base_url=str(client.base_url),
            java_script_enabled=javascript,
            viewport={"width": 320, "height": 800},
        )
        page.goto("/")
        page.get_by_role("link", name="Нужны действия").click()
        page.wait_for_load_state()
        expect(page.locator("#metric-errors")).to_have_attribute("aria-current", "true")
        expect(page.locator("#metric-total")).not_to_have_attribute("aria-current", "true")
        expect(page.locator("#applied")).to_contain_text("Найдено 3 из 6")
        expect(page.locator("#applied")).to_contain_text("Нужны действия")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.locator("#metric-saved").click()
        expect(page.locator("#metric-saved")).to_have_attribute("aria-current", "true")
        expect(page.locator("#metric-errors")).not_to_have_attribute("aria-current", "true")
        expect(page.locator("#applied")).to_contain_text("Найдено 1 из 6")
        expect(page.locator("#attention")).to_be_checked()
        page.get_by_role("link", name="Сбросить", exact=True).click()
        expect(page.locator("#metric-total")).to_have_attribute("aria-current", "true")
        expect(page.locator("tbody tr")).to_have_count(6)


def test_attention_includes_review_without_error(server, tmp_path, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/catalog?attention=1")
        Catalog(tmp_path).record_verification(library[1], "check")
        page.locator("#sync").click()
        expect(page.locator("#applied")).to_contain_text("Найдено 4 из 6")
        expect(page.locator("#metrics .included a")).to_have_text(["Проверить", "Ошибки"])
        expect(page.locator("#metrics [aria-current]")).to_have_count(0)
        page.locator("#metric-errors").click()
        expect(page.locator("#applied")).to_contain_text("Найдено 3 из 6")
        expect(page.locator("#metric-errors")).to_have_attribute("aria-current", "true")
        page.locator("#metric-total").click()
        expect(page.locator("#notice")).to_contain_text("из 4")
        expect(page.locator("#attention")).to_be_checked()


def test_combined_filters(server, tmp_path):
    with server() as client, sync_playwright() as pw:
        Catalog(tmp_path).merge_batch(
            [
                Record(
                    i,
                    f"https://habr.com/ru/articles/{i}/",
                    f"Запись {i}",
                    "Анна" if i != 1 else "Ира",
                    "2020-05-01",
                    ("Код & C++" if i != 2 else "Go",),
                )
                for i in range(1, 29)
            ],
            "json",
        )
        page = pw.chromium.launch().new_page(
            base_url=str(client.base_url),
            java_script_enabled=False,
            viewport={"width": 320, "height": 800},
        )
        page.set_default_timeout(2000)
        filters = dict(
            q="Запись",
            topic="Код & C++",
            author="Анна",
            year="2020",
            site="habr.com",
            status="waiting",
            size="10",
            sort="title",
        )
        last = "/catalog?page=3&" + urlencode(filters)
        page.goto(last)
        expect(page.locator("tbody tr")).to_have_count(6)
        expect(page.locator(".range")).to_have_text("Показано 21–26 из 26")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        for key, value in filters.items():
            expect(page.locator(f'#filters [name="{key}"]')).to_have_value(value, timeout=1000)
        page.locator("#size").select_option("25")
        page.get_by_role("button", name="Применить").click()
        expect(page.locator(".range")).to_have_text("Показано 1–25 из 26")
        page.goto(last)
        page.locator("#topic").select_option("Go")
        page.get_by_role("button", name="Применить").click()
        assert "page" not in dict(parse_qsl(urlsplit(page.url).query))
        expect(page.locator("#article-2")).to_be_visible()


def test_catalog_flags_and_groups(server, library):
    a, _, c, *_ = library
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.set_default_timeout(2000)
        page.goto("/catalog?readable=1&attention=1")
        expect(page.locator("#readable")).to_be_checked(timeout=1000)
        expect(page.locator("#attention")).to_be_checked()
        page.locator("#unavailable").check()
        expect(page.locator(f"#article-{c}")).to_be_visible()
        expect(page.locator("tbody tr")).to_have_count(1)
        assert (
            dict(parse_qsl(urlsplit(page.url).query)).items()
            >= {"readable": "1", "attention": "1", "unavailable": "1"}.items()
        )
        page.goto("/catalog?known=1")
        expect(page.locator("#metrics [aria-current]")).to_have_count(0)
        expect(page.locator("#applied")).to_contain_text("Найдено 2 из 6")
        expect(page.locator("#known")).to_be_checked()
        expect(page.locator("tbody tr")).to_have_count(2)
        page.locator("#label").select_option(label="Туториал")
        expect(page.locator("#applied")).to_contain_text("Тип публикации: Туториал")
        page.wait_for_load_state()
        page.locator("#complexity").select_option(label="Средний")
        expect(page.locator("#applied")).to_contain_text("Сложность: Средний")
        expect(page.locator(f"#article-{a}")).to_be_visible()
        expect(page.locator("tbody tr")).to_have_count(1)
        expect(page.locator("#known")).to_be_checked()


def test_remove_catalog_filters(server, library):
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.set_default_timeout(2000)
        params = dict(
            q="Анна", topic="DevOps", site="habr.com", readable="1", size="10", sort="title"
        )
        page.goto("/catalog?page=1&" + urlencode(params))
        expect(page.locator("tbody tr")).to_have_count(1)
        page.get_by_role("link", name="Снять: Сайт: habr.com").click()
        params.pop("site")
        assert dict(parse_qsl(urlsplit(page.url).query)) == params
        expect(page.locator("tbody tr")).to_have_count(2)
        page.get_by_role("link", name="Сбросить", exact=True).click()
        expect(page.locator("tbody tr")).to_have_count(6)
        assert not urlsplit(page.url).query


@pytest.mark.parametrize("javascript", [False, True])
@pytest.mark.parametrize("manual", [False, True])
def test_preserve_catalog_context(server, tmp_path, javascript, manual):
    state = create_app(tmp_path).state
    records = [
        Record(
            i,
            f"https://habr.com/ru/articles/{i}/",
            f"C++ & Go {i:02}",
            "Анна",
            "2020-05-01",
            ("C++ & Go",),
            labels=("Обзор",),
            complexity="Средний",
        )
        for i in range(21, 0, -1)
    ]
    state.catalog.merge_batch(records, "json")

    def body(i):
        return (
            f'<article data-article-id="{i}"><h1>Title</h1>'
            f'<div id="post-content-body"><p>Local {i}</p></div></article>'
        ).encode()

    for i in range(1, 22):
        ref = state.files.put(i, "v1", "html", body(i))
        item = replace(state.catalog.get(i), status="html", html=ref)
        if manual:
            md = state.files.put(i, "v1", "md", b"Local")
            item = replace(item, status="saved", md=md, html_origin="manual")
        state.catalog.import_snapshot([item])
    params = dict(
        q="C++ & Go",
        topic="C++ & Go",
        site="habr.com",
        year="2020",
        author="Анна",
        label="Обзор",
        complexity="Средний",
        known="1",
        readable="1",
        status="html",
        sort="title",
        size="10",
    )
    if manual:
        params.update(status="saved", manual_html="1")
    with server() as client, sync_playwright() as pw:
        page = pw.chromium.launch().new_page(
            base_url=str(client.base_url), java_script_enabled=javascript
        )
        page.set_default_timeout(2500)

        def check_page(number):
            assert urlsplit(page.url).path == "/catalog"
            assert dict(parse_qsl(urlsplit(page.url).query)) == dict(params, page=str(number))
            expect(page.locator("tbody tr").first).to_contain_text(
                f"C++ & Go {(number - 1) * 10 + 1:02}"
            )
            if manual:
                expect(page.get_by_label("Сохранены из браузера", exact=True)).to_be_checked()
                expect(page.locator("tbody tr").first).to_contain_text("Из браузера")
            if javascript:
                expect(page.locator("#compact")).to_be_checked()

        page.goto("/catalog?page=1&" + urlencode(params))
        if javascript:
            page.locator("#compact").check()
        page.get_by_role("link", name="Следующая страница").first.click()
        check_page(2)
        page.get_by_role("link", name="Следующая страница").last.click()
        check_page(3)
        page.locator("#page-bottom").fill("2")
        page.locator(".jump button").last.click()
        check_page(2)
        page.locator("#article-11").click()
        page.locator("#reload").click()
        expect(page.get_by_text("В очереди", exact=True)).to_be_visible()
        page.get_by_role("link", name="В каталог").click()
        check_page(2)
        page.locator("#article-12").click()
        page.locator("summary", has_text="Загрузить HTML").click()
        page.locator("#html-file").set_input_files(
            {"name": "12.html", "mimeType": "text/html", "buffer": body(12)}
        )
        page.get_by_role("button", name="Обновить из файла").click()
        expect(page.get_by_text("В очереди", exact=True)).to_be_visible()
        page.get_by_role("link", name="В каталог").click()
        check_page(2)
        page.locator("#read-13").click()
        expect(page.locator(".prose")).to_contain_text("Local 13")
        page.get_by_role("link", name="К карточке статьи").click()
        page.get_by_role("link", name="В каталог").click()
        check_page(2)
