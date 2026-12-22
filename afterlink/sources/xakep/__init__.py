import re
from datetime import date
from urllib.parse import quote, unquote

from bs4 import BeautifulSoup, Tag

from ...ports import Record
from ..base import Address, ProcessingError, UnavailableError, meta, published_at, text, timestamp


class Xakep:
    domain = "xakep.ru"
    image_hosts = frozenset({domain, "static.xakep.ru"})

    def topics(self, record: Record) -> tuple[str, ...]:
        return record.labels or ()

    def publication_types(self, record: Record) -> tuple[str, ...]:
        return ()

    def parse(self, host: str, path: str) -> tuple[str, str] | None:
        if host != self.domain:
            return None
        match = re.fullmatch(r"/([0-9]{4}/[0-9]{2}/[0-9]{2})/([\w-]+)/?", unquote(path))
        if not match:
            return None
        try:
            date.fromisoformat(match[1].replace("/", "-"))
        except ValueError:
            return None
        key = f"{match[1]}/{match[2].lower()}"
        return key, f"/{quote(key)}/"

    def extract(self, address: Address, page: BeautifulSoup) -> tuple[Record, Tag]:
        address.verify(page)
        if page.select_one("#xakepcut, .xakepcut, .paycut"):
            raise UnavailableError("Доступен только фрагмент статьи. Требуется подписка")
        article = page.select_one("article.entry") or page
        body = article.select_one(".entry__content, .entry-content, .post-content")
        if body is None:
            raise ProcessingError("Не найден текст статьи")
        for tag in body.select("#current_issue_box, .x-shelf, .sharedaddy, .related-posts"):
            tag.decompose()
        cover = article.select_one("figure.entry__cover")
        if cover and not body.find_parent("figure", class_="entry__cover"):
            body.insert(0, cover.extract())
        author = article.select_one('.meta__authors, [rel="author"], .entry-author')
        labels = tuple(tag.get_text(strip=True) for tag in article.select(".tags a"))
        return Record(
            address.id,
            address.url,
            text(article.select_one("h1")) or meta(page, "og:title"),
            text(author) or meta(page, "author"),
            published_at(page, article),
            labels=labels or None,
            modified_at=timestamp(meta(page, "article:modified_time")),
        ), body
