from ..ports import Record
from .base import Address, ArticleSource, ProcessingError, split_url
from .habr import Habr
from .medium import Medium
from .xakep import Xakep

SOURCES: tuple[ArticleSource, ...] = (Habr(), Xakep(), Medium())


def resolve(url: str) -> Address:
    host, path = split_url(url)
    for source in SOURCES:
        if parsed := source.parse(host, path):
            key, normalized = parsed
            canonical = f"https://{host}{normalized}"
            if len(canonical) > 8192:
                raise ValueError("Слишком длинный адрес статьи")
            return Address(source, key, canonical)
    domains = ", ".join(source.domain for source in SOURCES)
    raise ValueError(f"Укажите HTTPS-ссылку на статью: {domains}")


def for_record(record: Record) -> Address:
    try:
        address = resolve(record.url)
    except ValueError as exc:
        raise ProcessingError("Запрещённый переход: неверный адрес статьи") from exc
    if address.id != record.id:
        raise ProcessingError("Запрещённый переход: неверный ID статьи")
    return address
