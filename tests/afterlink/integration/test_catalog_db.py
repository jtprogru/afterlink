import os
import sqlite3
import subprocess
from contextlib import closing
from dataclasses import replace

import pytest

from afterlink.adapters import db
from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.ports import Busy, Record, StorageError


def test_failed_write_rolls_back(tmp_path):
    with closing(sqlite3.connect(tmp_path / "db.sqlite3")) as conn:
        conn.execute("CREATE TABLE example (id INTEGER)")
    with pytest.raises(RuntimeError), db.connect(tmp_path, write=True) as conn:
        conn.execute("INSERT INTO example VALUES (1)")
        raise RuntimeError("stop")
    with db.connect(tmp_path) as conn:
        assert conn.execute("SELECT * FROM example").fetchall() == []
        assert conn.execute("PRAGMA foreign_keys").fetchone()[0] == 1


def test_fresh_schema(tmp_path):
    root = tmp_path / "new"
    db.initialize(root)
    db.initialize(root, create=False)
    with db.connect(root) as conn:
        assert conn.execute("PRAGMA user_version").fetchone()[0] == 3
        for table in ("articles", "batches", "jobs"):
            assert conn.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0] == 0


@pytest.mark.parametrize("version", [0, 1, 2, 3, 99])
def test_unknown_schema_unchanged(tmp_path, version):
    path = tmp_path / "db.sqlite3"
    with closing(sqlite3.connect(path)) as conn:
        conn.execute("CREATE TABLE foreign_table(x)")
        conn.execute(f"PRAGMA user_version = {version}")
    original = path.read_bytes()
    for create in (False, True):
        with pytest.raises(StorageError, match="make afterlink-migrate"):
            db.initialize(tmp_path, create=create)
        assert path.read_bytes() == original


def cli(root, command):
    return subprocess.run(
        ["uv", "run", "--locked", "python", "-m", "afterlink.adapters.db", command],
        env=dict(os.environ, AFTERLINK_DATA_DIR=str(root)),
        text=True,
        capture_output=True,
        timeout=15,
    )


def test_status_empty_and_worker(tmp_path):
    root = tmp_path / "absent"
    result = cli(root, "status")
    assert result.returncode == 0 and "0 → 3" in result.stdout, result.stderr
    with pytest.raises(StorageError, match="make afterlink-migrate"):
        db.initialize(root, create=False)
    assert not root.exists()
    assert cli(root, "migrate").returncode == 0
    db.initialize(root, create=False)


def old_catalog(root, raw=b"html"):
    with closing(sqlite3.connect(root / "db.sqlite3")) as conn:
        conn.executescript(db.ARTICLES + "PRAGMA user_version=1;")
    catalog = Catalog(root)
    files = Files(root)
    catalog.merge_batch([Record(8, "https://habr.com/ru/articles/8/")], "url")
    html = files.put(8, "old", "html", raw)
    catalog.import_snapshot([replace(catalog.get(8), status="html", html=html)])
    (root / "source.json").write_bytes(b"[]")
    return catalog.get(8)


def test_v2_backfills_saved_html_without_claiming_a_network_check(tmp_path):
    raw = b"""<article data-article-id="8"><h1>Title</h1>
        <div class="tm-article-labels"><div class="publication-label">Case</div></div>
        <span class="tm-article-complexity__label">Easy</span>
        <div id="post-content-body">Body</div></article>"""
    original = old_catalog(tmp_path, raw)
    with db.connect(tmp_path, write=True) as conn:
        conn.executescript(db._queue_schema() + "PRAGMA user_version=2;")
        conn.execute("INSERT INTO jobs(article_id,mode) VALUES(8,'refresh')")
    with pytest.raises(StorageError, match="make afterlink-migrate"):
        db.initialize(tmp_path)
    result = cli(tmp_path, "migrate")
    assert result.returncode == 0, result.stderr
    (backup,) = (tmp_path / "backups").iterdir()
    assert "2 → 3" in cli(backup, "status").stdout
    assert Catalog(backup).get(8) == original
    article = Catalog(tmp_path).get(8)
    expected = replace(original.record, labels=("Case",), complexity="Easy")
    assert article == replace(original, record=expected)
    with db.connect(tmp_path) as conn:
        assert conn.execute("SELECT mode FROM jobs").fetchone()[0] == "refresh"


def test_backup_before_migration(tmp_path):
    original = old_catalog(tmp_path)
    with pytest.raises(StorageError, match="make afterlink-migrate"):
        db.initialize(tmp_path)
    assert "1 → 3" in cli(tmp_path, "status").stdout
    assert not (tmp_path / "backups").exists()
    result = cli(tmp_path, "migrate")
    assert result.returncode == 0, result.stderr
    db.initialize(tmp_path, create=False)
    assert cli(tmp_path, "migrate").returncode == 0
    (backup,) = (tmp_path / "backups").iterdir()
    assert "1 → 3" in cli(backup, "status").stdout
    for root in (tmp_path, backup):
        assert Catalog(root).get(8) == original
        assert Files(root).open(original.html.key) == b"html"
        assert (root / "source.json").read_bytes() == b"[]"


def test_backup_not_restorable(tmp_path):
    original = old_catalog(tmp_path)
    (tmp_path / "target" / original.html.key).write_bytes(b"bad!")
    result = cli(tmp_path, "migrate")
    assert result.returncode != 0
    assert "1 → 3" in cli(tmp_path, "status").stdout
    assert Catalog(tmp_path).get(8) == original
    assert not list((tmp_path / "backups").iterdir())


def test_failed_migration_rolls_back(tmp_path):
    original = old_catalog(tmp_path)
    with db.connect(tmp_path) as reader:
        reader.execute("SELECT * FROM articles").fetchone()
        failed = cli(tmp_path, "migrate")
        assert failed.returncode != 0 and "занята" in failed.stderr
    assert "1 → 3" in cli(tmp_path, "status").stdout
    assert Catalog(tmp_path).get(8) == original
    (backup,) = (tmp_path / "backups").iterdir()
    assert Files(backup).inspect(original.html.key) == original.html
    assert cli(tmp_path, "migrate").returncode == 0


def test_writer_busy(tmp_path):
    db.initialize(tmp_path)
    with db.connect(tmp_path, write=True), pytest.raises(Busy):
        Catalog(tmp_path).merge_batch([Record(8, "https://habr.com/en/articles/8/")], "url")
    assert Catalog(tmp_path).list_page(1) == []
