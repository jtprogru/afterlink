import os
from dataclasses import fields, replace

from .ports import Conflict, Record, Report
from .sources import resolve


def complexity_label(record: Record) -> str:
    if record.complexity:
        return record.complexity
    default = os.environ.get("AFTERLINK_DEFAULT_COMPLEXITY", "").strip()
    return f"{default} (по умолчанию)" if default else "Не указана"


def parse_url(url: str) -> tuple[int, str]:
    address = resolve(url)
    return address.id, address.url


def merge_record(current: Record, incoming: Record) -> tuple[Record, tuple[str, ...]]:
    if current.id != incoming.id:
        raise ValueError("Не совпадают ID статей")
    if current.url != incoming.url:
        try:
            resolve(current.url).same_article(incoming.url)
        except ValueError as exc:
            raise Conflict("Один локальный ID соответствует разным статьям") from exc
    conflicts = []
    updates = {}
    for field in fields(Record):
        old, new = getattr(current, field.name), getattr(incoming, field.name)
        if new not in (None, "") and old != new:
            if old in (None, ""):
                updates[field.name] = new
            else:
                conflicts.append(field.name)
    return replace(current, **updates), tuple(conflicts)


def plan_merge(records: list[Record], existing: dict[int, Record]) -> tuple[list[Record], Report]:
    merged: dict[int, Record] = {}
    warnings = []
    for number, item in enumerate(records, 1):
        if not 0 < item.id < 2**63:
            raise Conflict(f"Строка {number}: некорректный ID статьи")
        previous = merged.get(item.id, existing.get(item.id))
        if previous is None:
            merged[item.id] = item
            continue
        merged[item.id], conflicts = merge_record(previous, item)
        if conflicts:
            warnings.append(
                f"Строка {number}, ID {item.id}: конфликт полей {', '.join(conflicts)}. "
                "Сохранены первые известные значения."
            )
    changes = [r for key, r in merged.items() if existing.get(key) != r]
    added = len(merged.keys() - existing.keys())
    return changes, Report(
        added=added,
        enriched=len(changes) - added,
        unchanged=len(merged) - len(changes),
        duplicates=len(records) - len(merged),
        warnings=tuple(warnings),
    )
