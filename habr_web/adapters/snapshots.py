import os
import stat
from pathlib import Path
from secrets import token_urlsafe
from threading import Lock
from time import monotonic

from ..imports import MAX_BYTES
from ..ports import Report


def read_local(root: Path) -> bytes:
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    with os.fdopen(os.open(root / "source.json", flags), "rb") as file:
        if not stat.S_ISREG(os.fstat(file.fileno()).st_mode):
            raise OSError("source.json")
        return file.read(MAX_BYTES + 1)


class Snapshots:
    def __init__(self) -> None:
        self._entries: dict[tuple[str, str], tuple[float, bytes | Report]] = {}
        self._lock = Lock()

    def _expire(self) -> None:
        now = monotonic()
        for key, (expires, _) in list(self._entries.items()):
            if expires <= now:
                del self._entries[key]

    def save(self, session: str, value: bytes | Report) -> str:
        token = token_urlsafe()
        with self._lock:
            self._expire()
            if len(self._entries) >= 8:
                del self._entries[next(iter(self._entries))]
            self._entries[session, token] = monotonic() + 600, value
        return token

    def take(self, session: str, token: str) -> bytes | None:
        with self._lock:
            self._expire()
            entry = self._entries.get((session, token))
            if entry and isinstance(entry[1], bytes):
                del self._entries[session, token]
                return entry[1]
            return None

    def report(self, session: str, token: str) -> Report | None:
        with self._lock:
            self._expire()
            entry = self._entries.get((session, token))
            if entry and isinstance(entry[1], Report):
                return entry[1]
            return None
