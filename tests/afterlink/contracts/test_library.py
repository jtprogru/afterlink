from dataclasses import replace
from datetime import date

from afterlink.adapters.catalog import Catalog
from afterlink.library import topics, values
from afterlink.ports import Record


def test_archive_discovery(tmp_path, library):
    catalog = Catalog(tmp_path)
    today = date(2026, 6, 15)
    a, _, c, _, e, _ = library
    catalog.merge_batch(
        [
            Record(7, "https://habr.com/ru/articles/7/", published_at="2021-06-15"),
            Record(8, "https://habr.com/ru/articles/8/", published_at="2020-02-31"),
        ],
        "json",
    )
    assert [item.record.id for item in catalog.library().older(today)] == [a, c, e]
    catalog.merge_batch(
        [Record(9, "https://habr.com/ru/articles/9/", published_at="2021-06-14")], "json"
    )
    assert [item.record.id for item in catalog.library().older(today)] == [9, a, c, e]


def test_manual_filter_requires_complete_pair(tmp_path, library):
    items = Catalog(tmp_path).library()
    saved = replace(items.articles[0], html_origin="manual", unavailable_since=20)
    items.articles = [
        saved,
        replace(saved, html=None),
        replace(saved, md=None),
        replace(saved, html_origin=None),
        replace(saved, status="check"),
    ]
    assert items.select({"manual_html": "1", "unavailable": "1"}) == [saved]


def test_publication_years(tmp_path, library):
    catalog = Catalog(tmp_path)
    catalog.merge_batch(
        [Record(7, "https://habr.com/ru/articles/7/", published_at="2025-02-29")], "json"
    )
    groups = catalog.library().groups("year")
    assert [(g.name, g.total, g.readable) for g in groups] == [
        ("2018", 1, 0),
        ("2020", 2, 2),
        ("2024", 1, 0),
        ("2025", 1, 1),
    ]


def test_topics_by_site(tmp_path, library):
    a, _, c, d, _, f = [Catalog(tmp_path).get(i).record for i in library]
    assert topics(a) == ("DevOps", "Python")
    assert a.hubs == ("DevOps *", "DevOps", "Python")
    assert topics(c) == ("devops", "Linux")
    assert topics(d) == topics(f) == ()
    assert topics(Record(a.id, a.url, hubs=(" КОД * ", "код", "", "C*"))) == ("КОД", "C*")
    for record, expected in [(a, (("C*",), ("Go",))), (c, (("Go",), ())), (d, ((), ()))]:
        tagged = replace(record, hubs=("C* *",), labels=(" Go ", "go", ""))
        assert (values(tagged, "topic"), values(tagged, "label")) == expected
        assert tagged.hubs == ("C* *",) and tagged.labels == (" Go ", "go", "")
        bare = Record(record.id, record.url)
        assert values(bare, "topic") == values(bare, "label") == ()
