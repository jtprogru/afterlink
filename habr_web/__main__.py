import os
import socket
from contextlib import suppress
from pathlib import Path

import uvicorn

from .app import create_app
from .ports import StorageError


def main() -> None:
    host = "127.0.0.1"
    try:
        port = int(os.getenv("HABR_PORT", "8000"))
        if not 1 <= port <= 65535:
            raise ValueError("ожидается номер от 1 до 65535")
        listener = socket.create_server((host, port))
    except (ValueError, OSError) as exc:
        raise SystemExit(f"Не удалось открыть порт: {exc}. Укажите другой HABR_PORT.") from exc

    with listener, suppress(KeyboardInterrupt):
        try:
            app = create_app(Path(os.environ.get("HABR_DATA_DIR", "data/habr_web")))
        except (StorageError, OSError) as exc:
            raise SystemExit(f"Не удалось открыть каталог: {exc}") from exc
        print(f"http://{host}:{port}/", flush=True)
        uvicorn.Server(uvicorn.Config(app, host=host, port=port)).run(sockets=[listener])


if __name__ == "__main__":
    main()
