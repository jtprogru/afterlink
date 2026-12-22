import pytest
from playwright.sync_api import expect, sync_playwright

from habr_web.adapters.catalog import Catalog
from habr_web.ports import Record


@pytest.fixture
def full_page(server, tmp_path, library):
    with server() as client, sync_playwright() as pw:
        catalog = Catalog(tmp_path)
        catalog.merge_batch(
            [
                Record(
                    i,
                    f"https://habr.com/ru/articles/{i}/",
                    "Статья" * 50,
                    f"Автор {i}",
                    f"{1980 + i}-01-01",
                    (f"Тема {i}",),
                    labels=(f"Тип {i}",),
                )
                for i in range(10, 40)
            ],
            "json",
        )
        page = pw.chromium.launch().new_page(base_url=str(client.base_url))
        page.goto("/?suggestion=1")
        yield page


def test_local_only_and_bounded(server, large_library):
    with server() as client, sync_playwright() as pw:
        origin = str(client.base_url).rstrip("/")
        page = pw.chromium.launch().new_page(base_url=origin)
        failures = []

        def local(route):
            if route.request.url.startswith(origin + "/"):
                route.continue_()
            else:
                failures.append(route.request.url)
                route.abort()

        page.route("**/*", local)
        page.on("console", lambda msg: failures.append(msg.text) if msg.type == "error" else None)
        page.on("pageerror", lambda exc: failures.append(str(exc)))
        page.clock.install()
        page.goto("/")
        with page.expect_response(lambda r: r.request.resource_type == "fetch") as refreshed:
            page.clock.fast_forward(5100)
        assert refreshed.value.ok
        expect(page.locator("#sync")).not_to_have_attribute("aria-busy", "true")
        expect(page.locator("#metrics .total dd")).to_have_text("5000")
        expect(page.locator("#authors .rank")).to_have_count(5)
        assert not failures


def test_fluid_grid(full_page):
    page = full_page
    for width in (768, 320):
        page.set_viewport_size({"width": width, "height": 800})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        nav = page.get_by_role("navigation", name="Разделы").get_by_role("link")
        expect(nav).to_have_count(4)
        for link in nav.all():
            expect(link).to_be_in_viewport(ratio=1)
        for control in page.locator("#search, .add summary, #suggestion a").all():
            expect(control).to_be_visible()
        panels = page.locator(".dashboard-grid > section").all()
        boxes = [panel.bounding_box() for panel in panels]
        if width == 320:
            assert all(b["width"] > 270 for b in boxes)
            assert [b["y"] for b in boxes] == sorted(set(b["y"] for b in boxes))


def test_desktop_overview(full_page):
    page = full_page
    for width, height in [(1440, 900), (1280, 800)]:
        page.set_viewport_size({"width": width, "height": height})
        for scheme in ["light", "dark"]:
            page.emulate_media(color_scheme=scheme)
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            boxes = [
                node.bounding_box() for node in page.locator(".dashboard-grid > section").all()
            ]
            for i, a in enumerate(boxes):
                for b in boxes[:i]:
                    assert (
                        a["x"] + a["width"] <= b["x"]
                        or b["x"] + b["width"] <= a["x"]
                        or a["y"] + a["height"] <= b["y"]
                        or b["y"] + b["height"] <= a["y"]
                    )
            if width == 1440:
                for control in page.locator("#metrics, #suggestion .button").all():
                    expect(control).to_be_in_viewport(ratio=1, timeout=1000)
                assert page.evaluate("document.documentElement.scrollHeight") <= 1800
