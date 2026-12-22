import os
import socket
from contextlib import suppress

import uvicorn

from .app import create_app
from .config import data_dir
from .ports import StorageError


def main() -> None:
    host = "127.0.0.1"
    try:
        root = data_dir()
        port = int(os.getenv("AFTERLINK_PORT", "8000"))
        if not 1 <= port <= 65535:
            raise ValueError("ожидается номер от 1 до 65535")
        listener = socket.create_server((host, port))
    except StorageError as exc:
        raise SystemExit(str(exc)) from exc
    except (ValueError, OSError) as exc:
        raise SystemExit(f"Не удалось открыть порт: {exc}. Укажите другой AFTERLINK_PORT.") from exc

    with listener, suppress(KeyboardInterrupt):
        try:
            app = create_app(root)
        except (StorageError, OSError) as exc:
            raise SystemExit(f"Не удалось открыть каталог: {exc}") from exc
        print(f"http://{host}:{port}/", flush=True)
        uvicorn.Server(uvicorn.Config(app, host=host, port=port)).run(sockets=[listener])


if __name__ == "__main__":
    main()
