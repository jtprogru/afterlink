import hashlib
import os
import re
from pathlib import Path
from tempfile import NamedTemporaryFile

from ..ports import Artifact, Conflict, StorageError


class Files:
    def __init__(self, root: Path):
        self.target = root / "target"

    def _path(self, key: str) -> Path:
        if not re.fullmatch(r"[1-9][0-9]{0,18}/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.(html|md)", key):
            raise StorageError("Некорректный ключ архива")
        path = self.target / key
        if self.target.is_symlink() or path.parent.is_symlink() or path.is_symlink():
            raise StorageError("Символические ссылки в архиве запрещены")
        return path

    def put(self, article_id: int, version: str, fmt: str, data: bytes) -> Artifact:
        if fmt not in ("html", "md") or not 0 < article_id < 2**63:
            raise StorageError("Некорректный ID или формат файла")
        key = f"{article_id}/{version}.{fmt}"
        path = self._path(key)
        try:
            path.parent.mkdir(parents=True, exist_ok=True)
            with NamedTemporaryFile(dir=path.parent) as temp:
                temp.write(data)
                temp.flush()
                os.fsync(temp.fileno())
                # A hard link publishes a complete file without replacing a concurrent winner.
                os.link(temp.name, path)
            result = self.inspect(key)
            if result.sha256 != hashlib.sha256(data).hexdigest():
                raise StorageError("Не удалось подтвердить запись файла")
            return result
        except FileExistsError as exc:
            raise Conflict("Файл этой версии уже существует") from exc
        except OSError as exc:
            raise StorageError("Ошибка записи архива") from exc

    def inspect(self, key: str) -> Artifact:
        data = self.open(key)
        return Artifact(key, len(data), hashlib.sha256(data).hexdigest())

    def open(self, key: str) -> bytes:
        path = self._path(key)
        if not path.is_file(follow_symlinks=False):
            raise StorageError("Файл архива недоступен")
        try:
            return path.read_bytes()
        except OSError as exc:
            raise StorageError("Ошибка чтения архива") from exc
