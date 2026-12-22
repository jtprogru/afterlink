import json
import re

from bs4 import BeautifulSoup, Tag

from ...ports import Record
from ..base import Address, ProcessingError, text, timestamp


def _modified_at(page: BeautifulSoup, address: Address) -> float | None:
    for script in page.select('script[type="application/ld+json"]'):
        try:
            item = json.loads(script.string or "")
            if not isinstance(item, dict) or item.get("@type") != "Article":
                continue
            if "url" in item:
                address.same_article(str(item["url"]))
            if (value := timestamp(str(item.get("dateModified")))) is not None:
                return value
        except ValueError, RecursionError:
            continue
    return None


class Habr:
    domain = "habr.com"
    image_hosts = frozenset({"habrastorage.org"})

    def topics(self, record: Record) -> tuple[str, ...]:
        return tuple(hub.strip().removesuffix(" *") for hub in record.hubs or ())

    def publication_types(self, record: Record) -> tuple[str, ...]:
        return record.labels or ()

    def parse(self, host: str, path: str) -> tuple[int, str] | None:
        if host != self.domain:
            return None
        match = re.fullmatch(
            r"(/(?:ru|en)/(?:companies/[a-zA-Z0-9_-]+/)?articles/)([0-9]+)/?", path
        )
        if not match:
            return None
        digits = match[2].lstrip("0")
        if not digits or len(digits) > 19 or int(digits) > 2**63 - 1:
            raise ValueError("Некорректный ID статьи")
        return int(digits), f"{match[1]}{digits}/"

    def extract(self, address: Address, page: BeautifulSoup) -> tuple[Record, Tag]:
        ids = tuple(str(t["data-article-id"]) for t in page.select("article[data-article-id]"))
        address.verify(page, ids)
        body = page.select_one("#post-content-body") or page.select_one(".tm-article-body")
        if body is None:
            raise ProcessingError("Не найден текст статьи")
        for tag in body.select(".tm-comments, .tm-ad-banner"):
            tag.decompose()
        date = page.select_one("time[datetime]")
        hubs = tuple(
            link.get_text(strip=True)
            for link in page.select(
                ".tm-hubs-list__link, .tm-publication-hub__link > span:first-child"
            )
        )
        labels = dict.fromkeys(
            value
            for label in page.select(".tm-article-labels .publication-label")
            if (value := text(label))
        )
        return Record(
            address.id,
            address.url,
            text(page.select_one("h1")),
            text(page.select_one(".tm-user-info__username")),
            str(date["datetime"]) if date else None,
            hubs or None,
            labels=tuple(labels) or None,
            complexity=text(page.select_one(".tm-article-complexity__label")),
            modified_at=_modified_at(page, address),
        ), body
