import hashlib
import re
from dataclasses import dataclass
from datetime import datetime
from typing import Protocol
from urllib.parse import urljoin

from bs4 import BeautifulSoup, Tag

from ..ports import Record


class ProcessingError(Exception):
    pass


class UnavailableError(ProcessingError):
    pass


class ArticleSource(Protocol):
    domain: str
    image_hosts: frozenset[str]

    def parse(self, host: str, path: str) -> tuple[int | str, str] | None:
        """Return the stable source key and normalized path, or None for a non-article."""
        ...

    def extract(self, address: Address, page: BeautifulSoup) -> tuple[Record, Tag]: ...
    def topics(self, record: Record) -> tuple[str, ...]: ...
    def publication_types(self, record: Record) -> tuple[str, ...]: ...


def split_url(url: str) -> tuple[str, str]:
    if len(url) > 8192:
        raise ValueError("Слишком длинный адрес статьи")
    match = re.fullmatch(r"(?ai:https://([a-z0-9.-]+))(/[^?#]*)(?:[?#].*)?", url)
    if not match or re.search(r"[\s\x00-\x1f\x7f\\]", url):
        raise ValueError("Укажите HTTPS-ссылку на статью без порта и учётных данных")
    return match[1].lower(), match[2]


@dataclass(frozen=True)
class Address:
    source: ArticleSource
    key: int | str
    url: str

    @property
    def id(self) -> int:
        # Integer keys preserve existing archive paths. New sources use namespaced strings.
        if isinstance(self.key, int):
            return self.key
        digest = hashlib.sha256(f"{self.source.domain}:{self.key}".encode()).digest()
        return (1 << 62) | (int.from_bytes(digest[:8]) >> 2)

    def same_article(self, url: str) -> str:
        from . import resolve

        other = resolve(url)
        if other.source is not self.source or other.key != self.key:
            raise ValueError("Другой источник или ID статьи")
        return other.url

    def verify(self, page: BeautifulSoup, ids: tuple[str, ...] = ()) -> None:
        links = page.select('link[rel=canonical][href], meta[property="og:url"][content]')
        if not (links or ids) or any(value != str(self.key) for value in ids):
            raise ProcessingError("ID статьи не подтверждён в HTML")
        for tag in links:
            value = str(tag["href"] if tag.name == "link" else tag["content"])
            if not value.strip() or value.lstrip().startswith(("?", "#")):
                raise ProcessingError("Пустой адрес статьи в HTML")
            try:
                self.same_article(urljoin(self.url, value))
            except ValueError as exc:
                raise ProcessingError("Адрес или ID статьи не совпадает с HTML") from exc


def text(tag: Tag | None) -> str | None:
    return (tag.get_text(" ", strip=True) or None) if tag else None


def meta(page: BeautifulSoup, name: str) -> str | None:
    tag = page.select_one(f'meta[property="{name}"], meta[name="{name}"]')
    return (str(tag.get("content", "")).strip() or None) if tag else None


def published_at(page: BeautifulSoup, article: Tag) -> str | None:
    date = article.select_one("time[datetime]")
    return meta(page, "article:published_time") or (str(date["datetime"]) if date else None)


def timestamp(value: str | None) -> float | None:
    try:
        date = datetime.fromisoformat(value or "")
        return date.timestamp() if date.tzinfo else None
    except ValueError, OverflowError, OSError:
        return None
