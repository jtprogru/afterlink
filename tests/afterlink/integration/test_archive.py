import subprocess
from dataclasses import replace

from fastapi.testclient import TestClient

from afterlink.adapters.catalog import Catalog
from afterlink.adapters.files import Files
from afterlink.app import create_app
from afterlink.ports import Record


def saved_pair(root):
    catalog = Catalog(root)
    files = Files(root)
    catalog.merge_batch([Record(17, "https://habr.com/en/articles/17/")], "legacy")
    html = files.put(17, "fixture", "html", b"<script>alert(1)</script>")
    md = files.put(17, "fixture", "md", b"# Fixture")
    catalog.import_snapshot([replace(catalog.get(17), html=html, md=md, status="saved")])
    return html, md


def test_version_sizes_count_shared_html_once(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        html, old = saved_pair(tmp_path)
        jobs = client.app.state.jobs
        jobs.enqueue(17, "rebuild")
        job = jobs.claim("local", 20, 30)
        md = Files(tmp_path).put(17, "second", "md", b"# New")
        jobs.complete(job, Catalog(tmp_path).get(17).record, html, md, 21)
        assert f"Архив: {html.size + old.size + md.size} байт" in client.get("/processing").text


def test_verify_offline(tmp_path):
    create_app(tmp_path)
    html, _ = saved_pair(tmp_path)
    command = ["make", "afterlink-verify", f"AFTERLINK_DATA_DIR={tmp_path}"]
    clean = subprocess.run(command, capture_output=True, text=True, timeout=15)
    assert clean.returncode == 0 and "Проверено: 1" in clean.stdout
    (tmp_path / "target" / html.key).unlink()
    broken = subprocess.run(command, capture_output=True, text=True, timeout=15)
    assert broken.returncode != 0 and "№17" in broken.stdout
    assert Catalog(tmp_path).get(17).status == "check"


def test_changed_bytes_not_served(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        _, md = saved_pair(tmp_path)
        (tmp_path / "target" / md.key).write_bytes(b"!" * md.size)
        response = client.get("/articles/17/files/md")
        assert response.status_code == 409
        assert "Требует проверки" in client.get("/catalog").text
        card = client.get("/articles/17").text
        assert "Скачать Markdown" not in card and "Пересобрать Markdown" in card
        assert client.get("/articles/17/files/html").status_code == 200


def test_download_verified_attachment(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        html, _ = saved_pair(tmp_path)
        link = "/articles/17/files/html"
        assert link in client.get("/articles/17").text
        response = client.get(link)
        assert response.content == b"<script>alert(1)</script>"
        assert response.headers["content-disposition"].startswith("attachment;")
        assert response.headers["x-content-type-options"] == "nosniff"
        assert client.get("/target/" + html.key).status_code == 404
        assert client.get("/articles/17/files/db.sqlite3").status_code == 404
        assert client.get("/articles/18/files/html").status_code == 404
