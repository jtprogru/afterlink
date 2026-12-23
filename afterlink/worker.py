import argparse
import hashlib
import logging
import os
import random
import signal
import sys
import uuid
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from datetime import UTC, datetime
from email.utils import parsedate_to_datetime
from math import ceil
from threading import Event
from time import monotonic, sleep, time
from types import FrameType

import httpx

from .adapters import db
from .adapters.catalog import Catalog
from .adapters.files import Files
from .adapters.jobs import Jobs
from .config import data_dir
from .images import save_images
from .ports import ArtifactStore, CatalogStore, Conflict, Job, JobStore, StorageError
from .processing import (
    ConverterUnavailable,
    ProcessingError,
    TemporaryError,
    UnavailableError,
    check_pandoc,
    convert,
    extract_body,
    fetch,
    markdown_source,
)

log = logging.getLogger("afterlink.worker")
MAX_ATTEMPTS = 3
LEASE = 60.0
RENEW_INTERVAL = 10.0


def _next_at(now: float, attempts: int, header: str) -> float:
    backoff: float = now + 5 * 2 ** (attempts - 1) + random.uniform(0, 2)
    if not header:
        return backoff
    try:
        until = (
            now + int(header) if header.isdecimal() else parsedate_to_datetime(header).timestamp()
        )
        datetime.fromtimestamp(until, UTC)
    except ValueError, OverflowError, OSError:
        return backoff
    return max(backoff, until)


def _context(job: Job) -> str:
    batch = f" batch={job.batch_id}" if job.batch_id is not None else ""
    return f"job={job.id} article={job.article_id}{batch}"


class _Throttled(Exception):
    def __init__(self, until: float):
        self.until = until


@dataclass
class Worker:
    catalog: CatalogStore
    files: ArtifactStore
    jobs: JobStore
    client: httpx.Client
    clock: Callable[[], float] = time
    _next_idle_log: float = field(default=0, init=False)

    def run_once(self) -> bool:
        now = self.clock()
        self.jobs.heartbeat(now)
        job = self.jobs.claim(str(os.getpid()), now, LEASE)
        if job is None:
            if now >= self._next_idle_log:
                self._log_idle(now)
                self._next_idle_log = now + 60
            return False
        self._next_idle_log = 0
        done = Event()
        with ThreadPoolExecutor(max_workers=1) as pool:
            renewal = pool.submit(self._renew, job, done)
            try:
                self._process(job)
            finally:
                done.set()
            renewal.result()
        return True

    def _log_idle(self, now: float) -> None:
        counts = self.jobs.summary()
        queued, running, retry = counts["queued"], counts["running"], counts["retry_wait"]
        if not (queued or running or retry):
            log.info("Очередь пуста")
            return
        delay = ceil(self.jobs.request_after() - now) if queued or retry else 0
        log.info(
            "%s · в очереди: %d, в работе: %d, ждут повтора: %d",
            f"Пауза HTTP: ещё {delay} с" if delay > 0 else "Ожидание",
            queued,
            running,
            retry,
        )

    def _renew(self, job: Job, done: Event) -> None:
        while not done.wait(RENEW_INTERVAL):
            now = self.clock()
            try:
                self.jobs.renew(job, now, LEASE)
            except Conflict:
                # Completion may already have released the lease; all writes check the token.
                return
            self.jobs.heartbeat(now)
            log.info("%s Обработка продолжается, захват продлён", _context(job))

    def _process(self, job: Job) -> None:
        context = _context(job)
        started = monotonic()
        images_only = job.stage == "images"
        if images_only:
            log.info("%s Дозагрузка изображений из сохранённого HTML, режим=images", context)
        else:
            log.info("%s Начало обработки, режим=%s", context, job.mode)
        article = self.catalog.get(job.article_id)
        if article is None:
            raise StorageError("Статья не найдена")

        def throttle(first: bool) -> None:
            while True:
                now = self.clock()
                until = self.jobs.reserve_request(now, random.uniform(4.2, 6))
                if not until:
                    break
                if first or until - now > 6:
                    raise _Throttled(until)
                sleep(until - now)

        def reserve(first: bool) -> None:
            nonlocal job
            throttle(first)
            job = self.jobs.checkpoint(job, "download", self.clock(), attempt=first)
            log.info(
                "%s %s, попытка %d/%d",
                context,
                "Загрузка HTML" if first else "Перенаправление HTTP",
                job.attempts,
                MAX_ATTEMPTS,
            )

        def reserve_image() -> None:
            nonlocal job
            throttle(False)
            job = self.jobs.checkpoint(
                job, "images" if images_only else "illustrations", self.clock()
            )

        source_failure = False
        try:
            html, html_origin = job.html, job.html_origin
            if not html and job.mode != "refresh":
                html, html_origin = article.html, article.html_origin
            if html:
                if not images_only:
                    job = self.jobs.checkpoint(job, "verify", self.clock())
                log.info("%s Сохранённый HTML: проверка %d байт", context, html.size)
                try:
                    raw = self.files.open(html.key)
                    if len(raw) != html.size or hashlib.sha256(raw).hexdigest() != html.sha256:
                        raise StorageError("Повреждён HTML")
                except StorageError as exc:
                    if article.html == html:
                        self.catalog.record_verification(job.article_id, "check", expected=article)
                    raise ProcessingError("HTML недоступен. Обновите статью с сайта") from exc
            else:
                if images_only or job.mode == "rebuild":
                    raise ProcessingError("Сначала загрузите HTML статьи")
                if job.attempts >= MAX_ATTEMPTS:
                    raise ProcessingError("Исчерпаны попытки загрузки")
            try:
                if not html:
                    raw = fetch(article.record, self.client, reserve)
                details, body = extract_body(article.record, raw)
            except ProcessingError as exc:
                if not html:
                    source_failure = isinstance(exc, (TemporaryError, UnavailableError))
                    self.jobs.record_check(
                        job, self.clock(), str(exc), unavailable=isinstance(exc, UnavailableError)
                    )
                raise
            version = uuid.uuid4().hex
            if not html:
                self.jobs.record_check(job, self.clock())
                html = self.files.put(job.article_id, version, "html", raw)
                html_origin = "auto"
                if self.files.inspect(html.key) != html:
                    raise StorageError("Ошибка проверки HTML")
            if not images_only:
                job = self.jobs.checkpoint(
                    job,
                    "convert",
                    self.clock(),
                    html=html,
                    html_origin=html_origin,
                    details=details,
                )
                log.info("%s Конвертация HTML в Markdown через Pandoc", context)
                markdown = convert(markdown_source(details, body))
            warning = None
            if job.mode != "rebuild":
                try:
                    warning = save_images(
                        body,
                        article.record,
                        html.sha256,
                        self.files,
                        self.client,
                        reserve_image,
                        context,
                    )
                except (_Throttled, TemporaryError) as exc:
                    if isinstance(exc, TemporaryError):
                        self.jobs.defer_requests(_next_at(self.clock(), 1, exc.retry_after))
                    warning = "Загрузка изображений прервана из-за лимита HTTP. Повторите позже."
                if warning:
                    log.warning("%s %s", context, warning)
            if images_only:
                self.jobs.finish_images(job, self.clock(), warning)
                log.info("%s Загрузка изображений завершена", context)
                return
            job = self.jobs.checkpoint(job, "publish", self.clock())
            md = self.files.put(job.article_id, version, "md", markdown)
            if self.files.inspect(html.key) != html or self.files.inspect(md.key) != md:
                raise StorageError("Ошибка проверки комплекта файлов")
            self.jobs.complete(job, details, html, md, self.clock(), warning)
            log.info(
                "%s Готово за %.1f с: HTML %d байт, Markdown %d байт",
                context,
                monotonic() - started,
                html.size,
                md.size,
            )
        except _Throttled as wait:
            now = self.clock()
            self.jobs.fail(job, "Ожидание лимита запросов", now, next_at=wait.until)
            log.info("%s Лимит HTTP, ожидание %d с", context, ceil(wait.until - now))
        except ProcessingError as exc:
            now = self.clock()
            if isinstance(exc, TemporaryError):
                until = _next_at(now, job.attempts, exc.retry_after)
                if exc.pause_all:
                    self.jobs.defer_requests(until)
                if job.attempts < MAX_ATTEMPTS:
                    self.jobs.fail(job, str(exc), now, next_at=until)
                    log.warning("%s %s, повтор через %d с", context, exc, ceil(until - now))
                    return
            self.jobs.fail(job, str(exc), now, source_failure=source_failure)
            log.error("%s Ошибка на этапе %s: %s", context, job.stage, exc)


def main() -> int:
    parser = argparse.ArgumentParser(description="Обработчик очереди статей")
    parser.add_argument("--once", action="store_true", help="Взять не больше одного задания")
    args = parser.parse_args()
    logging.basicConfig(
        format="%(asctime)s %(levelname)s [worker %(process)d] %(message)s",
        datefmt="%Y-%m-%d %H:%M:%S",
    )
    log.setLevel(logging.INFO)
    stopping = False

    def stop(signum: int, frame: FrameType | None) -> None:
        nonlocal stopping
        if signum == signal.SIGALRM:
            raise SystemExit(0)
        if not stopping:
            stopping = True
            signal.alarm(5)

    signal.signal(signal.SIGALRM, stop)
    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    try:
        root = data_dir()
        db.initialize(root, create=False)
        check_pandoc()
        with httpx.Client(trust_env=False) as client:
            worker = Worker(Catalog(root), Files(root), Jobs(root), client)
            log.info("Обработчик запущен: %s", "один шаг" if args.once else "постоянный режим")
            while not stopping:
                claimed = worker.run_once()
                if args.once:
                    break
                if not claimed:
                    sleep(1)
    except (StorageError, ConverterUnavailable) as exc:
        log.error("Остановка из-за ошибки: %s", exc)
        return 1
    finally:
        log.info("Обработчик остановлен")
    return 0


if __name__ == "__main__":
    sys.exit(main())
