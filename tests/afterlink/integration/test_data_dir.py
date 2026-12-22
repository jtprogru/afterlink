import os
import subprocess
import sys
from pathlib import Path

import pytest

from afterlink.app import create_app
from afterlink.config import data_dir
from afterlink.ports import StorageError

PROJECT = Path(__file__).resolve().parents[3]


def run(cwd, *args, **env):
    if args[0].startswith("afterlink-"):
        command = ["make", "-f", str(PROJECT / "make/afterlink.mk"), *args]
    else:
        command = [sys.executable, "-m", *args]
    return subprocess.run(
        command,
        cwd=cwd,
        env=dict(os.environ, PYTHONPATH=str(PROJECT), UV_PROJECT=str(PROJECT), **env),
        capture_output=True,
        text=True,
        timeout=15,
    )


def tree(root):
    return {p.relative_to(root): p.read_bytes() if p.is_file() else None for p in root.rglob("*")}


@pytest.mark.parametrize("suffix", ["PORT", "DATA_DIR", "LEGACY_DIR", "DEFAULT_COMPLEXITY"])
@pytest.mark.parametrize("both", [False, True])
def test_old_variables_stop_startup(tmp_path, suffix, both):
    old, new = f"HABR_{suffix}", f"AFTERLINK_{suffix}"
    env = {old: "private-value"}
    if both:
        env[new] = "new-value"
    result = run(tmp_path, "afterlink-migrate", **env)
    assert result.returncode and old in result.stderr and new in result.stderr
    assert "private-value" not in result.stderr and "new-value" not in result.stderr
    assert not tree(tmp_path)


@pytest.mark.parametrize("value", ["", "  \t"])
def test_empty_setting_is_not_current_directory(tmp_path, value):
    result = run(tmp_path, "afterlink-migrate", AFTERLINK_DATA_DIR=value)
    assert result.returncode and "AFTERLINK_DATA_DIR" in result.stderr
    assert not tree(tmp_path)


@pytest.mark.parametrize("both", [False, True])
def test_old_library_requires_explicit_choice(tmp_path, both):
    old, new = tmp_path / "data/habr_web", tmp_path / "data/afterlink"
    create_app(old)
    if both:
        create_app(new)
    before = tree(tmp_path)
    for command in [("afterlink-migrate",), ("afterlink.adapters.db", "migrate")]:
        result = run(tmp_path, *command)
        assert result.returncode and "AFTERLINK_DATA_DIR" in result.stderr
        assert "data/habr_web" in result.stderr and "data/afterlink" in result.stderr
        assert tree(tmp_path) == before
    result = run(tmp_path, "afterlink-db-status", f"AFTERLINK_DATA_DIR={old}")
    assert result.returncode == 0 and "Версия схемы: 3" in result.stdout
    assert tree(tmp_path) == before


def test_uncheckable_old_library(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    Path("data").mkdir()
    Path("data/habr_web").symlink_to("missing")
    with pytest.raises(StorageError, match="AFTERLINK_DATA_DIR"):
        data_dir()
    assert not Path("data/afterlink").exists()


@pytest.mark.parametrize("explicit", [False, True])
@pytest.mark.parametrize("empty", [False, True])
def test_new_library(tmp_path, explicit, empty):
    root = tmp_path / ("my library" if explicit else "data/afterlink")
    env = {"AFTERLINK_DATA_DIR": str(root)} if explicit else {}
    if empty:
        root.mkdir(parents=True)
    before = tree(tmp_path)
    result = run(tmp_path, "afterlink-db-status", **env)
    assert result.returncode == 0 and "Версия схемы: 0" in result.stdout
    assert tree(tmp_path) == before
    result = run(tmp_path, "afterlink-migrate", **env)
    assert result.returncode == 0 and "Версия схемы: 3" in result.stdout, result.stderr
    assert (root / "db.sqlite3").stat().st_size


@pytest.mark.parametrize("explicit", [False, True])
@pytest.mark.parametrize("zero", [False, True])
def test_incomplete_library_is_untouched(tmp_path, port, explicit, zero):
    root = tmp_path / ("my library" if explicit else "data/afterlink")
    env = {"AFTERLINK_DATA_DIR": str(root)} if explicit else {}
    root.mkdir(parents=True)
    if zero:
        (root / "db.sqlite3").touch()
        message = "Файл db.sqlite3 пуст"
    else:
        (root / "target").mkdir()
        message = "Каталог данных не пуст, но db.sqlite3 не найден"
    before = tree(tmp_path)
    with pytest.raises(StorageError, match=message):
        create_app(root)
    assert tree(tmp_path) == before
    for target in ("run", "migrate", "db-status", "worker-once", "schedule", "verify"):
        result = run(tmp_path, f"afterlink-{target}", AFTERLINK_PORT=str(port), **env)
        assert result.returncode and message in result.stderr, (target, result.stderr)
        assert tree(tmp_path) == before
