from dataclasses import dataclass
from typing import TYPE_CHECKING, Literal, Protocol
from urllib.parse import urlsplit

if TYPE_CHECKING:
    from .library import Library


class StorageError(Exception):
    pass


class Busy(StorageError):
    pass


class Conflict(StorageError):
    pass


@dataclass(frozen=True)
class Record:
    id: int
    url: str
    title: str | None = None
    author: str | None = None
    published_at: str | None = None
    hubs: tuple[str, ...] | None = None
    page: int | None = None
    labels: tuple[str, ...] | None = None
    complexity: str | None = None
    modified_at: float | None = None

    @property
    def domain(self) -> str:
        return urlsplit(self.url).netloc


@dataclass(frozen=True)
class Artifact:
    key: str
    size: int
    sha256: str


HTMLOrigin = Literal["auto", "manual", "legacy"]


@dataclass(frozen=True)
class Article:
    record: Record
    source: str
    seq: int
    created_at: float
    status: str = "waiting"
    html: Artifact | None = None
    md: Artifact | None = None
    error: str | None = None
    updated_at: float = 0.0
    checked_at: float | None = None
    unavailable_since: float | None = None
    check_error: str | None = None
    html_origin: HTMLOrigin | None = None

    @property
    def manual_saved(self) -> bool:
        return (
            self.status == "saved"
            and self.html_origin == "manual"
            and self.html is not None
            and self.md is not None
        )

    @property
    def readable(self) -> bool:
        return self.html is not None and self.status != "check"


@dataclass(frozen=True)
class Report:
    added: int = 0
    enriched: int = 0
    unchanged: int = 0
    duplicates: int = 0
    warnings: tuple[str, ...] = ()


class CatalogStore(Protocol):
    def library(self) -> Library: ...
    def get(self, article_id: int) -> Article | None: ...
    def list_page(self, page: int, limit: int = 30, *, status: str = "total") -> list[Article]: ...
    def summary(self) -> dict[str, int]: ...
    def merge_batch(
        self, records: list[Record], source: str, *, preview: bool = False
    ) -> Report: ...
    def import_snapshot(self, articles: list[Article]) -> None: ...
    def record_verification(
        self, article_id: int, status: str, *, expected: Article | None = None
    ) -> None: ...


class ArtifactStore(Protocol):
    def images(self, article_id: int, version: str) -> dict[str, str]: ...
    def put(self, article_id: int, version: str, fmt: str, data: bytes) -> Artifact: ...
    def inspect(self, key: str) -> Artifact: ...
    def open(self, key: str) -> bytes: ...


@dataclass(frozen=True)
class Job:
    id: int
    article_id: int
    mode: str
    state: str
    stage: str
    attempts: int = 0
    next_at: float = 0.0
    token: str | None = None
    lease_until: float = 0.0
    html: Artifact | None = None
    error: str | None = None
    batch_id: int | None = None
    updated_at: float = 0.0
    html_origin: HTMLOrigin | None = None
    source_failure: bool = False

    @property
    def source_only(self) -> bool:
        return (
            self.state == "failed"
            and self.mode == "refresh"
            and self.source_failure
            and self.html is None
        )


class JobStore(Protocol):
    def enqueue(
        self, article_id: int, mode: str = "process", *, html: Artifact | None = None
    ) -> Job: ...
    def latest(self, article_id: int) -> Job | None: ...
    def retry_candidate(self, article_id: int) -> Job | None: ...
    def active_states(self, article_ids: list[int]) -> dict[int, str]: ...
    def claim(self, owner: str, now: float, ttl: float) -> Job | None: ...
    def renew(self, job: Job, now: float, ttl: float) -> None: ...
    def record_check(
        self, job: Job, now: float, error: str | None = None, *, unavailable: bool = False
    ) -> None: ...
    def checkpoint(
        self,
        job: Job,
        stage: str,
        now: float,
        *,
        html: Artifact | None = None,
        html_origin: HTMLOrigin | None = None,
        details: Record | None = None,
        attempt: bool = False,
    ) -> Job: ...
    def complete(
        self,
        job: Job,
        record: Record,
        html: Artifact,
        md: Artifact,
        now: float,
        warning: str | None = None,
    ) -> None: ...
    def finish_images(self, job: Job, now: float, warning: str | None) -> None: ...
    def fail(
        self,
        job: Job,
        error: str,
        now: float,
        *,
        next_at: float | None = None,
        source_failure: bool = False,
    ) -> None: ...
    def request_after(self) -> float: ...
    def reserve_request(self, now: float, delay: float) -> float: ...
    def defer_requests(self, until: float) -> None: ...
    def heartbeat(self, now: float) -> None: ...
    def last_seen(self) -> float | None: ...
    def archive_bytes(self) -> int: ...
    def summary(self) -> dict[str, int]: ...
