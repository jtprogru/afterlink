import json
import os
import sqlite3
import subprocess
from contextlib import closing
from dataclasses import asdict, replace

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
        assert conn.execute("PRAGMA user_version").fetchone()[0] == 4
        for table in ("articles", "batches", "jobs", "archive_versions"):
            assert conn.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0] == 0


def test_schema_constraints(tmp_path):
    db.initialize(tmp_path)
    Catalog(tmp_path).merge_batch([Record(8, "https://habr.com/ru/articles/8/")], "manual")
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("INSERT INTO jobs(id,article_id,mode) VALUES(1,8,'process')")
        conn.execute("""INSERT INTO archive_versions(replaced_by,article_id,status,updated_at)
            VALUES(1,8,'html',1)""")
        assert conn.execute("SELECT source_failure FROM jobs").fetchone()[0] == 0
        for table in ("articles", "jobs", "archive_versions"):
            assert conn.execute(f"SELECT html_origin FROM {table}").fetchone()[0] is None
            for origin in ("legacy", "auto", "manual", None):
                conn.execute(f"UPDATE {table} SET html_origin=?", (origin,))
            with pytest.raises(sqlite3.IntegrityError):
                conn.execute(f"UPDATE {table} SET html_origin='unknown'")
        for invalid in (None, -1, 2):
            with pytest.raises(sqlite3.IntegrityError):
                conn.execute("UPDATE jobs SET source_failure=?", (invalid,))


@pytest.mark.parametrize("version", [0, 1, 2, 3, 4, 99])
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
    assert cli(tmp_path, "migrate").returncode != 0
    assert path.read_bytes() == original
    assert not (tmp_path / "backups").exists()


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
    assert result.returncode == 0 and "0 → 4" in result.stdout, result.stderr
    with pytest.raises(StorageError, match="make afterlink-migrate"):
        db.initialize(root, create=False)
    assert not root.exists()
    assert cli(root, "migrate").returncode == 0
    db.initialize(root, create=False)


def old_catalog(root, raw=b"html", *, key="old"):
    html = Files(root).put(8, key, "html", raw)
    with closing(sqlite3.connect(root / "db.sqlite3", autocommit=True)) as conn:
        conn.executescript(db.ARTICLES + "PRAGMA user_version=1;")
        conn.execute(
            """INSERT INTO articles(id,seq,url,source,created_at,updated_at,status,html)
            VALUES(8,1,'https://habr.com/ru/articles/8/','manual',1,2,'html',?)""",
            (json.dumps(asdict(html)),),
        )
    (root / "source.json").write_bytes(b"[]")
    return Catalog(root).get(8)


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
    assert "2 → 4" in cli(backup, "status").stdout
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
    assert "1 → 4" in cli(tmp_path, "status").stdout
    assert not (tmp_path / "backups").exists()
    result = cli(tmp_path, "migrate")
    assert result.returncode == 0, result.stderr
    db.initialize(tmp_path, create=False)
    assert cli(tmp_path, "migrate").returncode == 0
    (backup,) = (tmp_path / "backups").iterdir()
    assert "1 → 4" in cli(backup, "status").stdout
    for root in (tmp_path, backup):
        assert Catalog(root).get(8) == original
        assert Files(root).open(original.html.key) == b"html"
        assert (root / "source.json").read_bytes() == b"[]"


def test_backup_not_restorable(tmp_path):
    original = old_catalog(tmp_path)
    (tmp_path / "target" / original.html.key).write_bytes(b"bad!")
    result = cli(tmp_path, "migrate")
    assert result.returncode != 0
    assert "1 → 4" in cli(tmp_path, "status").stdout
    assert Catalog(tmp_path).get(8) == original
    assert not list((tmp_path / "backups").iterdir())


def test_failed_migration_rolls_back(tmp_path):
    original = old_catalog(tmp_path)
    with db.connect(tmp_path) as reader:
        reader.execute("SELECT * FROM articles").fetchone()
        failed = cli(tmp_path, "migrate")
        assert failed.returncode != 0 and "занята" in failed.stderr
    assert "1 → 4" in cli(tmp_path, "status").stdout
    assert Catalog(tmp_path).get(8) == original
    (backup,) = (tmp_path / "backups").iterdir()
    assert Files(backup).inspect(original.html.key) == original.html
    assert cli(tmp_path, "migrate").returncode == 0


def test_writer_busy(tmp_path):
    db.initialize(tmp_path)
    with db.connect(tmp_path, write=True), pytest.raises(Busy):
        Catalog(tmp_path).merge_batch([Record(8, "https://habr.com/en/articles/8/")], "url")
    assert Catalog(tmp_path).list_page(1) == []


def saved_v3(root, *, key="old", source="manual", error=None, check_error=None):
    article = old_catalog(root, key=key)
    md = Files(root).put(8, key, "md", b"md")
    with db.connect(root, write=True) as conn:
        conn.executescript(db._queue_schema() + db.PUBLICATIONS + "PRAGMA user_version=3;")
        conn.execute(
            """UPDATE articles SET source=?, status='saved', md=?, error=?,
            check_error=?, checked_at=60, unavailable_since=56, complexity='Easy'""",
            (source, json.dumps(asdict(md)), error, check_error),
        )
    return json.dumps(asdict(article.html))


def test_v3_manual_publication_between_source_failures(tmp_path):
    html = saved_v3(tmp_path, error="HTTP 403", check_error="HTTP 403")
    with db.connect(tmp_path, write=True) as conn:
        conn.execute(
            """INSERT INTO jobs(id,article_id,mode,state,stage,attempts,html,error) VALUES
            (56,8,'process','failed','download',1,NULL,'HTTP 403'),
            (57,8,'refresh','succeeded','done',0,?,'warning'),
            (59,8,'process','succeeded','done',0,NULL,NULL),
            (60,8,'refresh','failed','download',1,NULL,'HTTP 403')""",
            (html,),
        )
        conn.execute(
            """INSERT INTO archive_versions(replaced_by,article_id,status,html,error,updated_at)
            VALUES(57,8,'html',?,'HTTP 403',57)""",
            (html,),
        )
    before = Catalog(tmp_path).get(8)
    with pytest.raises(StorageError, match="make afterlink-migrate"):
        db.initialize(tmp_path)
    assert "3 → 4: происхождение HTML" in cli(tmp_path, "status").stdout
    result = cli(tmp_path, "migrate")
    assert result.returncode == 0, result.stderr
    assert "auto=0, manual=1, legacy=0, неизвестно=0" in result.stdout
    assert "неоднозначных ошибок: 0" in result.stdout
    assert "Версия схемы: 4; обновлений нет" in result.stdout
    db.initialize(tmp_path, create=False)
    assert Catalog(tmp_path).get(8) == replace(before, html_origin="manual", error=None)
    with db.connect(tmp_path) as conn:
        assert db._version(conn) == 4
        assert conn.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
        assert not conn.execute("PRAGMA foreign_key_check").fetchall()
        assert list(
            map(
                tuple,
                conn.execute("SELECT id,html_origin,source_failure,error FROM jobs ORDER BY id"),
            )
        ) == [
            (56, None, 0, "HTTP 403"),
            (57, "manual", 0, "warning"),
            (59, None, 0, None),
            (60, None, 1, "HTTP 403"),
        ]
        assert tuple(conn.execute("SELECT html_origin,error FROM archive_versions").fetchone()) == (
            "manual",
            "HTTP 403",
        )
    assert cli(tmp_path, "migrate").returncode == 0
    (backup,) = (tmp_path / "backups").iterdir()
    assert "3 → 4" in cli(backup, "status").stdout
    assert Catalog(backup).get(8) == before
    for artifact in (before.html, before.md):
        assert (
            Files(tmp_path).inspect(artifact.key) == Files(backup).inspect(artifact.key) == artifact
        )


@pytest.mark.parametrize(
    "stages,expected,ambiguous",
    [
        (["convert"], "Pandoc", 0),
        (["convert", "images"], "Pandoc", 0),
        (["images"], None, 0),
        (["convert", "convert"], "HTTP 403", 1),
        (["verify"], "HTTP 403", 1),
    ],
)
def test_v3_error_after_last_publication(tmp_path, stages, expected, ambiguous):
    html = saved_v3(tmp_path, error="HTTP 403", check_error="HTTP 403")
    with db.connect(tmp_path, write=True) as conn:
        conn.execute(
            """INSERT INTO jobs(article_id,mode,state,stage,html,error) VALUES
            (8,'refresh','succeeded','done',?,NULL),
            (8,'rebuild','failed','convert',?,'old'),
            (8,'rebuild','succeeded','done',?,NULL)""",
            (html, html, html),
        )
        for i, stage in enumerate(stages):
            if stage == "images":
                conn.execute("""INSERT INTO jobs(article_id,mode,state,stage,error)
                    VALUES(8,'process','failed','images','images failed')""")
            else:
                new = Files(tmp_path).put(8, f"new{i}", "html", b"new")
                conn.execute(
                    """INSERT INTO jobs(article_id,mode,state,stage,attempts,html,error)
                    VALUES(8,'refresh','failed',?,1,?,'Pandoc')""",
                    (stage, json.dumps(asdict(new))),
                )
        conn.execute("""INSERT INTO jobs(article_id,mode,state,stage,attempts,error) VALUES
            (8,'process','succeeded','done',0,NULL),
            (8,'refresh','failed','download',1,'HTTP 403')""")
    result = cli(tmp_path, "migrate")
    assert result.returncode == 0, result.stderr
    assert f"неоднозначных ошибок: {ambiguous}" in result.stdout
    assert Catalog(tmp_path).get(8).error == expected
    with db.connect(tmp_path) as conn:
        assert conn.execute("SELECT count(*) FROM jobs").fetchone()[0] == 5 + len(stages)
        if "images" in stages:
            assert conn.execute("SELECT error FROM jobs WHERE stage='images'").fetchone()[0] == (
                "images failed"
            )


@pytest.mark.parametrize(
    "error,check_error",
    [("legacy: HTTP 403", "HTTP 403"), ("other", "HTTP 403"), ("HTTP 403", "HTTP 404")],
)
def test_v3_preserves_distinct_article_error(tmp_path, error, check_error):
    html = saved_v3(tmp_path, error=error, check_error=check_error)
    with db.connect(tmp_path, write=True) as conn:
        conn.execute(
            """INSERT INTO jobs(article_id,mode,state,stage,attempts,html,error) VALUES
            (8,'refresh','succeeded','done',0,?,NULL),
            (8,'refresh','failed','download',1,NULL,'HTTP 403')""",
            (html,),
        )
    db._prepare(tmp_path, create=True, migrate=True)
    assert Catalog(tmp_path).get(8).error == error


def test_v3_origin_follows_key_across_retries_archives_and_queue(tmp_path):
    manual = saved_v3(tmp_path, source="legacy")
    legacy = Files(tmp_path).put(8, "legacy", "html", b"html")
    network = Files(tmp_path).put(8, "network", "html", b"html")
    assert network.sha256 == legacy.sha256 == json.loads(manual)["sha256"]
    with db.connect(tmp_path, write=True) as conn:
        conn.execute(
            """INSERT INTO jobs(id,article_id,mode,state,stage,attempts,html,error) VALUES
            (1,8,'rebuild','succeeded','done',0,?,'warning'),
            (2,8,'refresh','failed','convert',1,?,'Pandoc'),
            (3,8,'refresh','succeeded','done',0,?,NULL),
            (4,8,'refresh','succeeded','done',0,?,NULL),
            (5,8,'rebuild','queued','queued',0,?,NULL)""",
            (
                json.dumps(asdict(legacy)),
                json.dumps(asdict(network)),
                json.dumps(asdict(network), indent=2),
                manual,
                manual,
            ),
        )
        conn.execute(
            """INSERT INTO archive_versions(replaced_by,article_id,status,html,updated_at) VALUES
            (3,8,'saved',?,1), (4,8,'saved',?,2)""",
            (json.dumps(asdict(legacy)), json.dumps(asdict(network))),
        )
    result = cli(tmp_path, "migrate")
    assert result.returncode == 0, result.stderr
    assert "auto=1, manual=1, legacy=1, неизвестно=0" in result.stdout
    assert Catalog(tmp_path).get(8).html_origin == "manual"
    with db.connect(tmp_path) as conn:
        assert dict(conn.execute("SELECT id,html_origin FROM jobs")) == {
            1: "legacy",
            2: "auto",
            3: "auto",
            4: "manual",
            5: "manual",
        }
        assert dict(conn.execute("SELECT replaced_by,html_origin FROM archive_versions")) == {
            3: "legacy",
            4: "auto",
        }


@pytest.mark.parametrize(
    "key,source,mode,attempts,expected",
    [
        ("legacy", "legacy", None, 0, "legacy"),
        ("legacy", "manual", None, 0, None),
        ("legacy", "legacy", "refresh", 1, None),
        ("_A-b.1_", "legacy", "process", 1, "auto"),
        ("old", "manual", "process", 0, None),
        ("old", "manual", "rebuild", 0, None),
        ("old", "manual", None, 0, None),
    ],
)
def test_v3_requires_acquisition_evidence(tmp_path, key, source, mode, attempts, expected):
    html = saved_v3(tmp_path, key=key, source=source)
    if mode:
        with db.connect(tmp_path, write=True) as conn:
            conn.execute(
                """INSERT INTO jobs(article_id,mode,state,stage,attempts,html)
                VALUES(8,?,'succeeded','done',?,?)""",
                (mode, attempts, html),
            )
    db._prepare(tmp_path, create=True, migrate=True)
    assert Catalog(tmp_path).get(8).html_origin == expected


@pytest.mark.parametrize("conflict", ["size", "sha256", "prior_version", "batch", "network"])
def test_v3_ambiguous_html_is_not_manual(tmp_path, conflict):
    html = saved_v3(tmp_path, error="HTTP 403", check_error="HTTP 403")
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("INSERT INTO batches(id,kind,created_at) VALUES(1,'retry',1)")
        conn.execute(
            """INSERT INTO jobs(id,article_id,mode,state,stage,html,batch_id) VALUES
            (1,8,'process','succeeded','done',NULL,NULL),
            (2,8,'refresh','succeeded','done',?,?)""",
            (html, 1 if conflict == "batch" else None),
        )
        if conflict in ("size", "sha256", "prior_version"):
            archived = json.loads(html)
            if conflict == "size":
                archived["size"] += 1
            if conflict == "sha256":
                archived["sha256"] = "0" * 64
            conn.execute(
                """INSERT INTO archive_versions(replaced_by,article_id,status,html,updated_at)
                VALUES(?,8,'html',?,1)""",
                (1 if conflict == "prior_version" else 2, json.dumps(archived)),
            )
        if conflict == "network":
            conn.execute(
                """INSERT INTO jobs(article_id,mode,state,stage,attempts,html)
                VALUES(8,'refresh','succeeded','done',1,?)""",
                (html,),
            )
        conn.execute("""INSERT INTO jobs(article_id,mode,state,stage,attempts,error)
            VALUES(8,'refresh','failed','download',1,'HTTP 403')""")
    original = Catalog(tmp_path).get(8)
    db._prepare(tmp_path, create=True, migrate=True)
    assert Catalog(tmp_path).get(8) == original
    with db.connect(tmp_path) as conn:
        for table in ("jobs", "archive_versions"):
            assert not conn.execute(
                f"SELECT 1 FROM {table} WHERE html_origin IS NOT NULL"
            ).fetchall()


def test_v3_last_publication_does_not_match_current_file(tmp_path, capsys):
    current = saved_v3(tmp_path, error="HTTP 403", check_error="HTTP 403")
    other = Files(tmp_path).put(8, "other", "html", b"html")
    with db.connect(tmp_path, write=True) as conn:
        conn.execute(
            """INSERT INTO jobs(article_id,mode,state,stage,attempts,html,error) VALUES
            (8,'refresh','succeeded','done',0,?,NULL),
            (8,'refresh','succeeded','done',1,?,NULL),
            (8,'refresh','failed','download',1,NULL,'HTTP 403')""",
            (current, json.dumps(asdict(other))),
        )
    db._prepare(tmp_path, create=True, migrate=True)
    assert Catalog(tmp_path).get(8).error == "HTTP 403"
    assert "неоднозначных ошибок: 1" in capsys.readouterr().out


def test_v3_source_failures_require_exact_evidence(tmp_path, capsys):
    current = saved_v3(tmp_path)
    html = json.dumps(asdict(Files(tmp_path).put(8, "queued", "html", b"html")))
    with db.connect(tmp_path, write=True) as conn:
        conn.executemany(
            """INSERT INTO jobs(article_id,mode,state,stage,attempts,error)
            VALUES(8,'refresh','failed','download',1,?)""",
            [(f"HTTP {code}",) for code in (401, 403, 404, 410, 451, 405, 503, "403 denied")],
        )
        conn.execute(
            """INSERT INTO jobs(article_id,mode,state,stage,attempts,html,error) VALUES
            (8,'refresh','failed','download',0,NULL,'HTTP 403'),
            (8,'refresh','failed','verify',1,NULL,'HTTP 403'),
            (8,'refresh','cancelled','download',1,NULL,'HTTP 403'),
            (8,'refresh','failed','download',1,?,'HTTP 403'),
            (8,'refresh','queued','queued',0,?,NULL)""",
            (current, html),
        )
    db._prepare(tmp_path, create=True, migrate=True)
    with db.connect(tmp_path) as conn:
        assert [
            r[0] for r in conn.execute("SELECT id FROM jobs WHERE source_failure ORDER BY id")
        ] == [1, 2, 3, 4, 5]
        assert (
            conn.execute("SELECT html_origin FROM jobs WHERE state='queued'").fetchone()[0] is None
        )
    assert "неизвестно=1" in capsys.readouterr().out


@pytest.mark.parametrize("bad", ["{", "{}", '{"key":"8/x.html","size":0,"sha256":"bad"}'])
def test_v3_invalid_descriptor_rolls_back_backfill(tmp_path, bad):
    saved_v3(tmp_path)
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("""INSERT INTO jobs(article_id,mode,state,stage,attempts,error)
            VALUES(8,'refresh','failed','download',1,'HTTP 403')""")
        conn.execute("INSERT INTO jobs(article_id,mode,html) VALUES(8,'refresh',?)", (bad,))
        original = db._schema(conn)
    with pytest.raises(StorageError, match="данных HTML"):
        db._prepare(tmp_path, create=True, migrate=True)
    (backup,) = (tmp_path / "backups").iterdir()
    for root in (tmp_path, backup):
        with db.connect(root) as conn:
            assert db._version(conn) == 3
            assert db._schema(conn) == original
            assert conn.execute("SELECT html FROM jobs WHERE id=2").fetchone()[0] == bad
