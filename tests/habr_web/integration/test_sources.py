from habr_web import processing, sources
from habr_web.catalog import parse_url
from habr_web.ports import Record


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
