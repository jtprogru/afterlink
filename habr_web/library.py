from collections.abc import Iterable
from dataclasses import dataclass
from datetime import UTC, date, datetime

from .ports import Article, Record
from .sources import resolve


def published(record: Record) -> date | None:
    try:
        return datetime.fromisoformat(record.published_at or "").date()
    except ValueError:
        return None


def site(record: Record) -> str:
    return resolve(record.url).source.domain


def topics(record: Record) -> tuple[str, ...]:
    match site(record):
        case "habr.com":
            values = [s.strip().removesuffix(" *") for s in record.hubs or ()]
        case "xakep.ru":
            values = list(record.labels or ())
        case _:
            return ()
    return unique_names(values)


def unique_names(values: Iterable[str]) -> tuple[str, ...]:
    names: dict[str, str] = {}
    for value in values:
        if name := value.strip():
            names.setdefault(name.casefold(), name)
    return tuple(names.values())


FACETS = {
    "topic": "Тематика",
    "year": "Год",
    "author": "Автор",
    "label": "Тип публикации",
    "complexity": "Сложность",
}


def values(record: Record, key: str) -> tuple[str, ...]:
    if key in ("author", "complexity"):
        text = record.author if key == "author" else record.complexity
        return unique_names((text or "",))
    if key == "label" and record.labels and site(record) == "habr.com":
        return unique_names(record.labels)
    if key == "topic":
        return topics(record)
    if key == "year" and (day := published(record)):
        return (f"{day.year:04d}",)
    return ()


@dataclass
class Group:
    name: str
    total: int = 0
    readable: int = 0


@dataclass
class Library:
    articles: list[Article]
    errors: set[int]

    def groups(self, key: str = "topic") -> list[Group]:
        groups: dict[str, Group] = {}
        for item in self.articles:
            for name in values(item.record, key):
                group = groups.setdefault(name.casefold(), Group(name))
                group.total += 1
                group.readable += item.readable
        if key == "year":
            return sorted(groups.values(), key=lambda g: g.name)
        return sorted(groups.values(), key=lambda g: (-g.total, g.name.casefold()))

    def older(self, today: date) -> list[Article]:
        cutoff = (today.year - 5, today.month, today.day)
        return [
            a
            for a in self.articles
            if (day := published(a.record)) and (day.year, day.month, day.day) < cutoff
        ]

    def summary(self) -> dict[str, int]:
        return {
            key: len(self.select({"status": key}))
            for key in ("total", "waiting", "saved", "html", "check", "errors")
        }

    def select(self, params: dict[str, str]) -> list[Article]:
        items = self.articles
        status = params.get("status", "total")
        if status == "errors":
            items = [a for a in items if a.record.id in self.errors]
        elif status != "total":
            items = [a for a in items if a.status == status]
        if params.get("readable") == "1":
            items = [a for a in items if a.readable]
        if params.get("attention") == "1":
            items = [a for a in items if a.status == "check" or a.record.id in self.errors]
        if params.get("unavailable") == "1":
            items = [a for a in items if a.unavailable_since is not None]
        if q := params.get("q", "").strip().casefold():
            items = [
                a
                for a in items
                if q in (a.record.title or "").casefold() or q in (a.record.author or "").casefold()
            ]
        if params.get("known") == "1":
            items = [a for a in items if values(a.record, "complexity")]
        if domain := params.get("site"):
            items = [a for a in items if site(a.record) == domain]
        for key in FACETS:
            if expected := params.get(key, "").strip().casefold():
                items = [a for a in items if expected in map(str.casefold, values(a.record, key))]
        if params.get("sort") == "title":

            def title(item: Article) -> tuple[bool, str]:
                name = (item.record.title or "").strip().casefold()
                return not name, name

            return sorted(items, key=title)
        if params.get("sort") == "published":

            def publication(item: Article) -> tuple[bool, datetime]:
                try:
                    stamp = datetime.fromisoformat(item.record.published_at or "")
                except ValueError:
                    return False, datetime.min
                return True, stamp if stamp.tzinfo else stamp.replace(tzinfo=UTC)

            return sorted(items, key=publication, reverse=True)
        return items
