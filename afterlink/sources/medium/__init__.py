import re
from urllib.parse import quote, unquote

from bs4 import BeautifulSoup, Tag

from ...ports import Record
from ..base import Address, ProcessingError, UnavailableError, meta, published_at, text, timestamp


class Medium:
    domain = "medium.com"
    image_hosts = frozenset(
        {"miro.medium.com", "cdn-images-1.medium.com", "cdn-images-2.medium.com"}
    )

    def topics(self, record: Record) -> tuple[str, ...]:
        return ()

    def publication_types(self, record: Record) -> tuple[str, ...]:
        return ()

    def parse(self, host: str, path: str) -> tuple[str, str] | None:
        if not re.fullmatch(r"(?:[a-z0-9][a-z0-9-]{0,62}\.)?medium\.com", host):
            return None
        path = unquote(path).removesuffix("/")
        match = re.fullmatch(r"/(?:@?[\w-][\w.-]*/)?(?:[\w.-]+-)?([a-fA-F0-9]{12})", path)
        if not match:
            return None
        key = match[1].lower()
        return key, quote(path[:-12], safe="/@") + key

    def extract(self, address: Address, page: BeautifulSoup) -> tuple[Record, Tag]:
        address.verify(page)
        article = page.select_one("article")
        if not article:
            raise ProcessingError("Не найден текст статьи")
        if page.select_one('[data-testid*="paywall" i], .paywall, #paywall'):
            raise UnavailableError("Доступен только фрагмент статьи. Требуется подписка")
        title = text(article.select_one("h1")) or meta(page, "og:title")
        author = article.select_one('[data-testid="authorName"], [rel="author"]')
        details = Record(
            address.id,
            address.url,
            title,
            meta(page, "author") or text(author),
            published_at(page, article),
            modified_at=timestamp(meta(page, "article:modified_time")),
        )
        for tag in article.select(
            'header, footer, h1, nav, aside, button, [data-testid="authorName"], '
            '[data-testid="storyPublishDate"], [data-testid="storyReadTime"], '
            '[data-testid="storyActions"], [rel="author"], time'
        ):
            tag.decompose()
        body = article.select_one('[data-field="body"], [itemprop="articleBody"]') or article
        # Medium also puts bylines, reactions and recommendations inside <article>.
        if body is article and article.select_one("section"):
            body = page.new_tag("div")
            for section in article.select("section"):
                if section.find_parent("article") is article:
                    body.append(section.extract())
        for image in body.select("img[data-src]"):
            image["src"] = image["data-src"]
        return details, body
