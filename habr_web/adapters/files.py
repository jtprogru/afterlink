import hashlib
import os
import re
from pathlib import Path
from tempfile import NamedTemporaryFile

from ..ports import Artifact, Conflict, StorageError

IMAGE_NAME = re.compile(r"([a-f0-9]{64})\.([a-f0-9]{64})\.([a-f0-9]{64})\.img")


class Files:
    def __init__(self, root: Path):
        self.target = root / "target"

    def _directory(self, article: str) -> Path:
        if not re.fullmatch(r"[1-9][0-9]{0,18}", article):
            raise StorageError("Некорректный ID статьи")
        path = self.target / article
        if self.target.is_symlink() or path.is_symlink():
            raise StorageError("Символические ссылки в архиве запрещены")
        return path

    def _path(self, key: str) -> Path:
        article, _, name = key.partition("/")
        if name.startswith("assets/"):
            valid = IMAGE_NAME.fullmatch(name.removeprefix("assets/"))
        else:
            valid = re.fullmatch(r"[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.(html|md)", name)
        if not valid:
            raise StorageError("Некорректный ключ архива")
        path = self._directory(article) / name
        if path.parent.is_symlink() or path.is_symlink():
            raise StorageError("Символические ссылки в архиве запрещены")
        return path

    def images(self, article_id: int, version: str) -> dict[str, str]:
        directory = self._directory(str(article_id)) / "assets"
        if not directory.is_dir(follow_symlinks=False):
            return {}
        try:
            return {
                match[2]: match[3]
                for path in directory.iterdir()
                if (match := IMAGE_NAME.fullmatch(path.name))
                and match[1] == version
                and path.is_file(follow_symlinks=False)
            }
        except OSError:
            # Unavailable illustrations should not prevent reading the text.
            return {}

    def put(self, article_id: int, version: str, fmt: str, data: bytes) -> Artifact:
        if fmt not in ("html", "md", "img") or not 0 < article_id < 2**63:
            raise StorageError("Некорректный ID или формат файла")
        if fmt == "img":
            version = f"assets/{version}.{hashlib.sha256(data).hexdigest()}"
        key = f"{article_id}/{version}.{fmt}"
        path = self._path(key)
        try:
            path.parent.mkdir(parents=True, exist_ok=True)
            with NamedTemporaryFile(dir=path.parent, delete=False) as temp:
                try:
                    temp.write(data)
                    temp.flush()
                    os.fsync(temp.fileno())
                    if fmt == "img":
                        # Same digest: allow repairing a damaged cached copy.
                        os.replace(temp.name, path)
                    else:
                        os.link(temp.name, path)
                finally:
                    Path(temp.name).unlink(missing_ok=True)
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
