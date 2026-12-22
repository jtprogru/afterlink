import os
from pathlib import Path

from .ports import StorageError


def data_dir() -> Path:
    for suffix in ("PORT", "DATA_DIR", "LEGACY_DIR", "DEFAULT_COMPLEXITY"):
        if f"HABR_{suffix}" in os.environ:
            raise StorageError(
                f"Удалите HABR_{suffix} из окружения и используйте AFTERLINK_{suffix}"
            )

    if (value := os.getenv("AFTERLINK_DATA_DIR")) is not None:
        if not value.strip():
            raise StorageError("AFTERLINK_DATA_DIR не может быть пустым")
        return Path(value)

    old, new = Path("data/habr_web"), Path("data/afterlink")
    try:
        old.lstat()
    except FileNotFoundError:
        return new
    except OSError as exc:
        raise StorageError(f"Не удалось проверить {old}. Укажите AFTERLINK_DATA_DIR") from exc
    try:
        if any(old.iterdir()):
            raise StorageError(
                f"Найдены данные в {old}. Укажите AFTERLINK_DATA_DIR: {old} или {new}"
            )
    except OSError as exc:
        raise StorageError(f"Не удалось проверить {old}. Укажите AFTERLINK_DATA_DIR") from exc
    return new
