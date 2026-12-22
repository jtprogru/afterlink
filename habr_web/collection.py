import random
from collections.abc import Callable

from .ports import Article, Record

COLLECTION_LIMIT = 5


def processed_candidates(articles: list[Article]) -> dict[int, Record]:
    return {a.record.id: a.record for a in articles if a.status == "saved" and a.html and a.md}


def suggest(
    candidates: dict[int, Record],
    *,
    current: str | None = None,
    another: str | None = None,
    choose: Callable[[list[Record]], Record] = random.choice,
) -> Record | None:
    if not candidates:
        return None
    if current:
        for record in candidates.values():
            if str(record.id) == current:
                return record
    if another and len(candidates) > 1:
        return choose([r for r in candidates.values() if str(r.id) != another])
    return choose(list(candidates.values()))


def random_collection(candidates: dict[int, Record], first: int | None) -> list[Record]:
    records = [candidates[first]] if first in candidates else []
    rest = [r for r in candidates.values() if r.id != first]
    return records + random.sample(rest, min(COLLECTION_LIMIT - len(records), len(rest)))
