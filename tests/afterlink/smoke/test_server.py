import os
import signal
import socket
import subprocess

import pytest


@pytest.mark.parametrize("stop", [signal.SIGINT, signal.SIGTERM])
def test_restart(server, stop):
    with server(stop) as client:
        assert client.get("/").status_code == 200
    with server() as client:
        assert client.get("/").status_code == 200


def test_occupied_port(tmp_path):
    with socket.create_server(("127.0.0.1", 0)) as busy:
        env = dict(
            os.environ, AFTERLINK_DATA_DIR=str(tmp_path), AFTERLINK_PORT=str(busy.getsockname()[1])
        )
        result = subprocess.run(
            ["make", "afterlink-run"], env=env, capture_output=True, text=True, timeout=15
        )
        assert result.returncode != 0
        assert "AFTERLINK_PORT" in result.stderr


def test_web_ready(server):
    with server() as client:
        for path in ("/", "/catalog"):
            page = client.get(path)
            assert page.status_code == 200
            assert "text/html" in page.headers["content-type"]
            assert "<form" in page.text
            assert 'href="/static/style.css"' in page.text
        css = client.get("/static/style.css")
        assert css.status_code == 200
        assert css.headers["content-type"].startswith("text/css")
        for path, mime, signature in (
            ("/favicon.ico", "image/x-icon", b"\x00\x00\x01\x00"),
            ("/apple-touch-icon.png", "image/png", b"\x89PNG"),
            ("/apple-touch-icon-precomposed.png", "image/png", b"\x89PNG"),
        ):
            icon = client.get(path)
            assert icon.status_code == 200
            assert icon.headers["content-type"] == mime
            assert icon.content.startswith(signature)
