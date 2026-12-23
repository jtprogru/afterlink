from dataclasses import replace

import pytest

from afterlink.adapters.catalog import Catalog
from afterlink.collection import processed_candidates, suggest


def test_processed_candidates(tmp_path, library):
    a, _, c, *_ = library
    articles = Catalog(tmp_path).library().articles
    assert list(processed_candidates(articles)) == [a, c]
    manual = replace(articles[0], html_origin="manual", unavailable_since=20)
    assert processed_candidates([manual]) == {a: manual.record}


@pytest.mark.parametrize("missing", ["html", "md"])
def test_incomplete_saved(tmp_path, library, missing):
    item = Catalog(tmp_path).get(library[0])
    assert not processed_candidates([replace(item, **{missing: None})])


@pytest.mark.parametrize("position,expected", [(0, 0), (-1, 2)])
def test_one_random_article(tmp_path, library, position, expected):
    candidates = processed_candidates(Catalog(tmp_path).library().articles)
    selected = suggest(candidates, choose=lambda pool: pool[position])
    assert selected.id == library[expected]


def test_refresh_does_not_draw(tmp_path, library):
    candidates = processed_candidates(Catalog(tmp_path).library().articles)
    c = library[2]
    selected = suggest(candidates, current=str(c), choose=lambda _: pytest.fail("Повторный выбор"))
    assert selected.id == c


@pytest.mark.parametrize("status", ["waiting", "html", "check"])
def test_only_saved(tmp_path, library, status):
    item = Catalog(tmp_path).get(library[0])
    assert not processed_candidates([replace(item, status=status)])
