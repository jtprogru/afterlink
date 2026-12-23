import json
import os
import shutil
import socket
import sqlite3
import subprocess
import sys
from contextlib import closing
from pathlib import Path
from types import SimpleNamespace

import pytest

from afterlink import legacy
from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.ports import Artifact


def test_unknown_journal(tmp_path: Path) -> None:
    db = tmp_path / "db.sqlite3"
    with closing(sqlite3.connect(db)) as conn:
        conn.execute("CREATE TABLE articles(id, error, html_size, md_size)")
    with pytest.raises(ValueError, match="схем"):
        legacy.read_journal(db)


def journal(db: Path, *, wal: bool = False) -> sqlite3.Connection:
    conn = sqlite3.connect(db, autocommit=True)
    if wal:
        conn.execute("PRAGMA journal_mode=WAL")
    conn.execute("CREATE TABLE articles(id, error, html_size, md_size, request_time)")
    return conn


def test_wal_snapshot(tmp_path: Path) -> None:
    db = tmp_path / "db.sqlite3"
    with closing(journal(db, wal=True)) as conn:
        conn.execute("INSERT INTO articles VALUES (4, NULL, 3, 5, 12)")
        before = {p.name: p.read_bytes() for p in tmp_path.iterdir()}
        assert legacy.read_journal(db) == {4: legacy.Entry(None, 3, 5)}
        assert {p.name: p.read_bytes() for p in tmp_path.iterdir()} == before


def test_journal_id(tmp_path: Path) -> None:
    db = tmp_path / "db.sqlite3"
    with closing(journal(db)) as conn:
        conn.execute("ALTER TABLE articles ADD COLUMN url")
        conn.execute(
            "INSERT INTO articles VALUES (4, NULL, 3, 5, 12, 'https://habr.com/ru/articles/5/')"
        )
    with pytest.raises(ValueError, match="ID"):
        legacy.read_journal(db)


def snapshot(root: Path, count: int) -> None:
    (root / "target").mkdir(parents=True)
    records = [
        dict(
            id=str(n),
            url=f"https://habr.com/ru/articles/{n}/",
            author="Author",
            title=f"News {n}",
            publishedAt="2025-01-02",
            hubs=[],
            page=1,
        )
        for n in range(1, count + 1)
    ]
    (root / "source.json").write_text(json.dumps(records))


def cli(source: Path, target: Path, action: str) -> subprocess.CompletedProcess[str]:
    env = dict(os.environ, AFTERLINK_LEGACY_DIR=str(source), AFTERLINK_DATA_DIR=str(target))
    return subprocess.run(
        [sys.executable, "-m", "afterlink.legacy", action],
        env=env,
        text=True,
        capture_output=True,
        timeout=15,
    )


def mixed_archive(source: Path) -> None:
    snapshot(source, 5)
    with closing(journal(source / "db.sqlite3")) as conn:
        conn.executemany(
            "INSERT INTO articles VALUES (?,?,?,?,12)",
            [
                (1, None, 3, 2),
                (2, None, 3, None),
                (3, None, 3, 99),
                (4, "pandoc", 3, 0),
                (999, None, 3, 2),
            ],
        )
    files = source / "target"
    for number in (1, 2, 3, 4, 999):
        (files / f"{number}.html").write_bytes(b"abc")
    for number in (1, 3, 999):
        (files / f"{number}.md").write_bytes(b"md")
    (files / "other.txt").write_text("extra")


def tree(root: Path) -> dict[Path, bytes]:
    return {p.relative_to(root): p.read_bytes() for p in root.rglob("*") if p.is_file()}


def test_preview(tmp_path: Path) -> None:
    source, target = tmp_path / "old", tmp_path / "web"
    mixed_archive(source)
    before = tree(source)
    result = cli(source, target, "preview")
    assert result.returncode == 0, result.stderr
    assert "total=5 saved=1 html=2 check=1 waiting=1 errors=1" in result.stdout
    assert "ID вне JSON: 999" in result.stdout
    assert "other.txt" in result.stdout and "999.md" in result.stdout
    assert not target.exists()
    assert tree(source) == before


def test_nonempty_target(tmp_path: Path) -> None:
    source, target = tmp_path / "old", tmp_path / "web"
    mixed_archive(source)
    target.mkdir()
    (target / "keep").write_text("do not overwrite")
    before = tree(tmp_path)
    result = cli(source, target, "import")
    assert result.returncode == 1 and "не пуст" in result.stderr
    assert tree(tmp_path) == before


def test_space(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    source, target = tmp_path / "old", tmp_path / "sub" / "web"
    mixed_archive(source)
    monkeypatch.setenv("AFTERLINK_LEGACY_DIR", str(source))
    monkeypatch.setenv("AFTERLINK_DATA_DIR", str(target))
    monkeypatch.setattr(sys, "argv", ["legacy", "preview"])
    monkeypatch.setattr(shutil, "disk_usage", lambda _: SimpleNamespace(free=0))
    with pytest.raises(SystemExit, match="1"):
        legacy.main()
    assert "места" in capsys.readouterr().err
    assert not target.parent.exists()


def test_transfer(tmp_path: Path) -> None:
    source, target = tmp_path / "old", tmp_path / "web"
    mixed_archive(source)
    before = tree(source)
    target.mkdir()
    result = cli(source, target, "import")
    assert result.returncode == 0, result.stderr
    assert tree(source) == before
    assert (target / "source.json").read_bytes() == before[Path("source.json")]

    catalog = Catalog(target)
    saved, partial, mismatch, failed, waiting = catalog.list_page(1)
    assert saved.status == "saved" and saved.html and saved.md
    assert all(a.html_origin == "legacy" for a in (saved, partial, mismatch, failed))
    assert waiting.html_origin is None
    assert Files(target).open(saved.html.key) == b"abc"
    assert Files(target).open(saved.md.key) == b"md"
    assert partial.status == "html" and partial.html and not partial.md
    assert mismatch.status == "check" and mismatch.html and not mismatch.md
    assert failed.status == "html" and failed.html and failed.error == "legacy: pandoc"
    assert waiting.status == "waiting" and catalog.get(999) is None
    assert saved.record.published_at == "2025-01-02" and saved.created_at != 12


@pytest.mark.parametrize("part", ["artifact", "source.json"])
def test_corrupt_copy(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str], part: str
) -> None:
    source, target = tmp_path / "old", tmp_path / "web"
    mixed_archive(source)
    before = tree(source)
    monkeypatch.setenv("AFTERLINK_LEGACY_DIR", str(source))
    monkeypatch.setenv("AFTERLINK_DATA_DIR", str(target))
    monkeypatch.setattr(sys, "argv", ["legacy", "import"])
    put = Files.put

    def corrupt(store: Files, article_id: int, version: str, fmt: str, data: bytes) -> Artifact:
        result = put(store, article_id, version, fmt, data)
        path = store.target / result.key if part == "artifact" else store.target.parent / part
        path.write_bytes(b"!" * path.stat().st_size)
        return result

    monkeypatch.setattr(Files, "put", corrupt)
    with pytest.raises(SystemExit, match="1"):
        legacy.main()
    assert "Не совпал" in capsys.readouterr().err
    assert list(tmp_path.iterdir()) == [source]
    assert tree(source) == before


def test_autonomous_restart(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    from fastapi.testclient import TestClient

    from afterlink.app import create_app
    from afterlink.imports import parse_snapshot

    source, target = tmp_path / "old", tmp_path / "web"
    snapshot(source, 504)
    with closing(sqlite3.connect(source / "db.sqlite3", autocommit=True)) as conn:
        conn.execute(
            "CREATE TABLE downloads(article_id TEXT, error, html_size, md_size, request_time)"
        )
        for n in range(1, 5):
            conn.execute("INSERT INTO downloads VALUES (?, '', 3, 2, 0)", (str(n),))
            article = source / "target" / str(n)
            article.mkdir()
            (article / "source.html").write_bytes(b"abc")
            (article / "article.md").write_bytes(b"md")
    result = cli(source, target, "import")
    assert result.returncode == 0, result.stderr
    source.rename(tmp_path / "disconnected")

    def no_network(*args: object) -> None:
        pytest.fail("Unexpected network request")

    monkeypatch.setattr(socket.socket, "connect", no_network)
    expected = dict(total=504, saved=4, waiting=500, html=0, check=0, errors=0)
    for _ in range(2):
        with TestClient(create_app(target)) as http:
            assert http.get("/healthz").status_code == 200
            page = http.get("/articles/1")
            assert page.status_code == 200 and "Сохранена" in page.text
            catalog = Catalog(target)
            assert catalog.summary() == expected
            saved = catalog.get(1)
            assert saved and saved.html and saved.md and saved.source == "legacy"
            assert Files(target).open(saved.html.key) == b"abc"
            assert Files(target).open(saved.md.key) == b"md"
            report = catalog.merge_batch(
                parse_snapshot((target / "source.json").read_bytes()), "json"
            )
            assert report.added == 0 and report.unchanged == 504
            assert catalog.summary() == expected
