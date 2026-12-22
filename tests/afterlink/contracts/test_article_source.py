import httpx
import pytest

from afterlink import processing, sources
from afterlink.ports import Record
from afterlink.sources.base import split_url

# URLs, keys and archive layout from the v3 library before the rename.
EXAMPLES = {
    "habr.com": (
        "https://habr.com/ru/articles/17/",
        17,
        "/ru/articles/18/",
        '<article><h1>Title</h1><div id="post-content-body">Text</div></article>',
        {"habrastorage.org"},
    ),
    "xakep.ru": (
        "https://xakep.ru/2026/12/14/ai-games/",
        6083748585171678804,
        "/2026/12/14/another/",
        '<article class="entry"><h1>Title</h1><div class="entry__content">Text</div></article>',
        {"xakep.ru", "static.xakep.ru"},
    ),
    "medium.com": (
        "https://medium.com/insiden26/what-does-a-technical-program-manager-do-"
        "with-meysam-sarabadani-9f9e6005e9ed",
        5731881863129697030,
        "/p/aaaa6005e9ed",
        "<article><h1>Title</h1><section>Text</section></article>",
        {"miro.medium.com", "cdn-images-1.medium.com", "cdn-images-2.medium.com"},
    ),
}


def test_unique_domains_and_fixtures():
    assert len(set(sources.domains())) == len(sources.SOURCES)
    assert set(sources.domains()) == EXAMPLES.keys()


@pytest.mark.parametrize("source", sources.SOURCES, ids=sources.domains())
def test_article_source(source):
    url, article_id, other, markup, hosts = EXAMPLES[source.domain]
    host, path = split_url(url)
    assert [s for s in sources.SOURCES if s.parse(host, path)] == [source]
    address = sources.resolve(url + "?from=feed")
    assert address.source is source and (address.id, address.url) == (article_id, url)
    assert source.image_hosts == hosts
    record = Record(article_id, url)
    raw = f'<link rel="canonical" href="{url}">{markup}'.encode()
    details, body = processing.extract_body(record, raw)
    assert (details.id, details.url, body.get_text()) == (article_id, url, "Text")
    with pytest.raises(processing.ProcessingError, match="ID"):
        processing.extract_body(record, raw.replace(url.encode(), other.encode()))

    def redirect(request):
        assert str(request.url) == url
        return httpx.Response(302, headers={"Location": other})

    with httpx.Client(transport=httpx.MockTransport(redirect)) as http:
        with pytest.raises(processing.ProcessingError, match="переход"):
            processing.fetch(record, http, lambda _: None)


def test_overlapping_sources_are_rejected(monkeypatch):
    class Example:
        def __init__(self, domain):
            self.domain = domain

        def parse(self, host, path):
            if host in (self.domain, "shared.example"):
                return "key", path

    monkeypatch.setattr(sources, "SOURCES", (Example("a.example"), Example("b.example")))
    url = "https://shared.example/story"
    with pytest.raises(ValueError, match="Неоднозначный"):
        sources.resolve(url)
    with pytest.raises(ValueError, match="Неоднозначный"):
        sources.resolve("https://a.example/story").same_article(url)
