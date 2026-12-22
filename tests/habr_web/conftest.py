import os
import signal
import socket
import subprocess
import time
from contextlib import contextmanager, suppress

import httpx
import pytest


@pytest.fixture(autouse=True)
def isolate_make(monkeypatch):
    # Command-line overrides inherited via MAKEFLAGS beat the temporary data directory.
    monkeypatch.delenv("MAKEFLAGS", raising=False)


@pytest.fixture
def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


@pytest.fixture
def server(tmp_path, port):
    @contextmanager
    def run(stop=signal.SIGTERM):
        url = f"http://127.0.0.1:{port}"
        env = dict(os.environ, HABR_DATA_DIR=str(tmp_path), HABR_PORT=str(port))
        process = subprocess.Popen(["make", "habr-run"], env=env, start_new_session=True)
        try:
            deadline = time.monotonic() + 30
            with httpx.Client(base_url=url, trust_env=False, timeout=1) as client:
                while time.monotonic() < deadline:
                    assert process.poll() is None, "habr-run exited before readiness"
                    try:
                        if client.get("/healthz").status_code == 200:
                            break
                    except httpx.TransportError:
                        pass
                    time.sleep(0.05)
                else:
                    pytest.fail("/healthz not ready")
                yield client
        finally:
            with suppress(ProcessLookupError):
                os.killpg(process.pid, stop)
            try:
                process.wait(timeout=10)
                with pytest.raises(ProcessLookupError):
                    os.killpg(process.pid, 0)
            finally:
                with suppress(ProcessLookupError):
                    os.killpg(process.pid, signal.SIGKILL)
                process.wait()

    return run
