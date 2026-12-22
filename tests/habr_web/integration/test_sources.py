import pytest

from habr_web import processing, sources
from habr_web.catalog import parse_url
from habr_web.ports import Record

POST = "https://xakep.ru/2026/12/21/htb-enigma/"


def test_member_preview_is_not_a_saved_article():
    preview = f'''<meta property="og:url" content="{POST}"><article class="entry">
        <h1>Example</h1><div class="entry__content"><article class="xmd"><p>Intro</p></article>
        <div class="xakepcut paycut">Subscribe</div></div></article>'''
    with pytest.raises(processing.UnavailableError, match="подписка"):
        processing.extract_body(Record(*parse_url(POST)), preview.encode())
    full = preview.replace('class="xakepcut paycut"', 'class="rest"').replace("Subscribe", "End")
    assert "End" in processing.extract(Record(*parse_url(POST)), full.encode())[1]


def test_fourth_source_only_needs_registration(monkeypatch):
    class Example:
        domain = "example.org"
        image_hosts = frozenset()

        def parse(self, host, path):
            if host == self.domain and path == "/example":
                return "example", path

        def extract(self, address, page):
            address.verify(page)
            return Record(address.id, address.url, "Example"), page.main

    monkeypatch.setattr(sources, "SOURCES", (*sources.SOURCES, Example()))
    record = Record(*parse_url("https://example.org/example"))
    _, body = processing.extract_body(
        record, b'<link rel="canonical" href="/example"><main>Hi</main>'
    )
    assert body.get_text() == "Hi"
