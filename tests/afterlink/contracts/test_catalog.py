import time
from dataclasses import replace

import pytest

from afterlink.adapters.catalog import Catalog
from afterlink.adapters.db import initialize
from afterlink.catalog import merge_record, plan_merge
from afterlink.library import Library
from afterlink.ports import Article, Artifact, CatalogStore, Conflict, Record, Report


def record(article_id, **fields):
    return Record(article_id, f"https://habr.com/ru/articles/{article_id}/", **fields)


def test_merge_record():
    merged, conflicts = merge_record(
        record(1, title="Прежний", hubs=()),
        record(1, title="Новый", author="Автор", hubs=("Python",)),
    )
    assert merged == record(1, title="Прежний", author="Автор", hubs=())
    assert conflicts == ("title", "hubs")


def test_catalog_restart(tmp_path):
    initialize(tmp_path)
    store = Catalog(tmp_path)
    assert store.merge_batch([record(7)], "url") == Report(added=1)
    initialize(tmp_path)
    reopened = Catalog(tmp_path)
    article = reopened.get(7)
    assert article.record == record(7)
    assert article.status == "waiting" and article.seq == 1
    assert reopened.get(8) is None


def test_concurrent_add(tmp_path):
    from concurrent.futures import ThreadPoolExecutor
    from threading import Barrier

    initialize(tmp_path)
    barrier = Barrier(2)
    records = [record(1), Record(1, "https://habr.com/en/companies/company/articles/1/")]

    def add(item):
        barrier.wait(timeout=5)
        return Catalog(tmp_path).merge_batch([item], "url")

    with ThreadPoolExecutor(max_workers=2) as pool:
        reports = list(pool.map(add, records))
    assert sum(r.added for r in reports) == sum(r.unchanged for r in reports) == 1
    assert Catalog(tmp_path).get(1).record == records[reports.index(Report(added=1))]


def test_merge_and_preview(store):
    store.merge_batch([record(7)], "url")
    initial = store.get(7)
    rows = [record(7, title="A"), record(6, title="B"), record(6, author="Я", title="C")]
    planned = store.merge_batch(rows, "json", preview=True)
    assert (planned.added, planned.enriched, planned.duplicates) == (1, 1, 1)
    assert len(planned.warnings) == 1
    assert "3" in planned.warnings[0] and "title" in planned.warnings[0]
    assert store.get(7) == initial and store.get(6) is None
    assert store.merge_batch(rows, "json") == planned
    assert store.get(7).source == "url" and store.get(7).record == rows[0]
    assert store.get(6).record == record(6, title="B", author="Я")
    before = store.get(7)
    assert store.merge_batch(rows, "json").unchanged == 2
    assert store.merge_batch([record(7, title="E")], "json").warnings
    assert store.get(7) == before
    assert store.get(6).seq == 2


def test_catalog_pages(store):
    store.merge_batch([record(7), record(9)], "json")
    store.merge_batch([record(4), record(3), record(6)], "json")
    store.merge_batch([record(9, title="New")], "json")
    shown = [a for page in range(1, 5) for a in store.list_page(page, 2)]
    assert [a.record.id for a in shown] == [4, 3, 6, 7, 9]
    assert [a.seq for a in shown] == [3, 4, 5, 1, 2]
    assert store.summary() == dict(total=5, waiting=5, saved=0, html=0, check=0, errors=0)


def test_filtered_pages(store):
    store.merge_batch([record(i) for i in range(1, 7)], "json")
    store.import_snapshot(
        [
            replace(store.get(1), status="saved", error="legacy: failed"),
            replace(store.get(3), status="html"),
            replace(store.get(4), status="check"),
            replace(store.get(6), error="failed"),
        ]
    )
    for key, count in store.summary().items():
        assert len(store.list_page(1, status=key)) == count
    assert [a.record.id for a in store.list_page(2, 2, status="waiting")] == [6]
    assert [a.record.id for a in store.list_page(1, status="errors")] == [1, 6]


def test_attention_union(store):
    store.merge_batch([record(i) for i in range(1, 5)], "json")
    store.import_snapshot(
        [
            replace(store.get(1), status="check", error="both"),
            replace(store.get(2), status="check"),
            replace(store.get(3), error="failed"),
        ]
    )
    assert [a.record.id for a in store.library().select({"attention": "1"})] == [1, 2, 3]


def test_readable_selection(store):
    store.merge_batch([record(i) for i in range(1, 5)], "json")
    ref = Artifact("1/v1.html", 5, "x")
    store.import_snapshot(
        [
            replace(store.get(1), status="saved", html=ref),
            replace(store.get(2), status="saved"),
            replace(store.get(3), status="html", html=ref),
            replace(store.get(4), status="check", html=ref),
        ]
    )
    assert [a.record.id for a in store.library().select({"readable": "1"})] == [1, 3]
    store.record_verification(3, "check")
    assert [a.record.id for a in store.library().select({"readable": "1"})] == [1]


def test_versions_survive_merge(store):
    store.merge_batch([record(7)], "legacy")
    article = replace(
        store.get(7),
        status="saved",
        html=Artifact("7/v1.html", 5, "x"),
        md=Artifact("7/v1.md", 3, "y"),
        error="legacy: ошибка",
    )
    store.import_snapshot([article])
    store.merge_batch([record(7, title="Почему")], "json")
    assert store.summary() == dict(total=1, saved=1, html=0, waiting=0, errors=1, check=0)
    store.record_verification(7, "check")
    actual = store.get(7)
    assert actual.status == "check" and actual.error == article.error
    assert actual.html == article.html and actual.md == article.md


def test_manual_copy_survives_merge_and_verification(store):
    store.merge_batch([record(7)], "json")
    store.import_snapshot(
        [
            replace(
                store.get(7),
                status="saved",
                html=Artifact("7/v.html", 5, "x"),
                md=Artifact("7/v.md", 3, "y"),
                html_origin="manual",
            )
        ]
    )
    store.merge_batch([record(7, title="Updated")], "manual")
    item = store.get(7)
    assert item.manual_saved and item.source == "json"
    assert store.library().select({"manual_html": "1"}) == [item]
    store.record_verification(7, "check")
    assert store.get(7).html_origin == "manual"
    assert not store.library().select({"manual_html": "1"})
    assert store.library().select({"attention": "1"}) == [store.get(7)]
    assert store.summary() == store.library().summary()


def test_snapshot_rollback(store):
    store.merge_batch([record(7)], "legacy")
    original = store.get(7)
    with pytest.raises(Conflict):
        store.import_snapshot(
            [replace(original, error="leg"), replace(original, record=record(99))]
        )
    assert store.list_page(1) == [original]


def test_verification_does_not_replace_new_version(store):
    store.merge_batch([record(7)], "legacy")
    previous = store.get(7)
    store.import_snapshot([replace(previous, status="html", html=Artifact("7/other.html", 5, "x"))])
    with pytest.raises(Conflict):
        store.record_verification(7, "check", expected=previous)
    assert store.get(7).status == "html"
    store.record_verification(7, "check", expected=store.get(7))
    assert store.get(7).status == "check"


class MemoryCatalog:
    def __init__(self):
        self.articles: dict[int, Article] = {}
        self.order: list[int] = []

    def get(self, article_id: int) -> Article | None:
        return self.articles.get(article_id)

    def list_page(self, page: int, limit: int = 30, *, status: str = "total") -> list[Article]:
        items = [self.articles[i] for i in self.order]
        if status == "errors":
            items = [item for item in items if item.error is not None]
        elif status != "total":
            items = [item for item in items if item.status == status]
        return items[(page - 1) * limit : page * limit]

    def library(self) -> Library:
        return Library(
            [self.articles[i] for i in self.order],
            {i for i, a in self.articles.items() if a.error is not None},
        )

    def summary(self) -> dict[str, int]:
        summary = dict(total=len(self.order), waiting=0, saved=0, html=0, check=0, errors=0)
        for item in self.articles.values():
            summary[item.status] += 1
            summary["errors"] += item.error is not None
        return summary

    def merge_batch(self, records: list[Record], source: str, *, preview: bool = False) -> Report:
        existing = {key: a.record for key, a in self.articles.items()}
        changes, report = plan_merge(records, existing)
        if preview:
            return report
        now = time.time()
        inserted = []
        for row in changes:
            if row.id in existing:
                self.articles[row.id] = replace(self.articles[row.id], record=row, updated_at=now)
            else:
                self.articles[row.id] = Article(
                    row, source, len(self.articles) + 1, now, updated_at=now
                )
                inserted.append(row.id)
        self.order[:0] = inserted
        return report

    def import_snapshot(self, articles: list[Article]) -> None:
        updated = self.articles.copy()
        for item in articles:
            previous = updated.get(item.record.id)
            if not previous or previous.status != "waiting" or previous.error:
                raise Conflict
            updated[item.record.id] = replace(
                previous,
                status=item.status,
                html=item.html,
                html_origin=item.html_origin,
                md=item.md,
                error=item.error,
                updated_at=time.time(),
            )
        self.articles = updated

    def record_verification(
        self, article_id: int, status: str, *, expected: Article | None = None
    ) -> None:
        item = self.get(article_id)
        if not item or (expected and (item.html, item.md) != (expected.html, expected.md)):
            raise Conflict
        if status != item.status:
            self.articles[article_id] = replace(item, status=status, updated_at=time.time())


@pytest.fixture(params=["memory", "sqlite"])
def store(tmp_path, request) -> CatalogStore:
    if request.param == "memory":
        return MemoryCatalog()
    initialize(tmp_path)
    return Catalog(tmp_path)


def test_merge_rollback(store):
    store.merge_batch([record(7)], "url")
    original = store.list_page(1)
    with pytest.raises(Conflict):
        store.merge_batch([record(7, title="X"), record(1), record(0)], "json")
    assert store.list_page(1) == original


@pytest.mark.parametrize("bad_id", [0, 2**63])
def test_invalid_merge_id(store, bad_id):
    with pytest.raises(Conflict):
        store.merge_batch([record(bad_id)], "json", preview=True)
    assert store.list_page(1) == []
