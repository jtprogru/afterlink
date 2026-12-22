import hashlib
import logging
import re
import time
from collections.abc import Callable

import httpx
from bs4 import Tag

from .ports import ArtifactStore, Record, StorageError
from .processing import TemporaryError
from .sources import for_record

log = logging.getLogger("afterlink.worker.images")
MAX_IMAGE = 8 * 1024 * 1024
MAX_TOTAL = 64 * 1024 * 1024
MAX_IMAGES = 100


def image_url(tag: Tag, hosts: frozenset[str]) -> str | None:
    url = str(tag.get("src", ""))
    if len(url) > 4096:
        return None
    match = re.fullmatch(r"https://([a-zA-Z0-9.-]+)/[^\s\\#\x00-\x1f\x7f]+", url)
    if match and match[1].lower() in hosts:
        return url
    return None


def image_id(url: str) -> str:
    return hashlib.sha256(url.encode()).hexdigest()


def media_type(data: bytes) -> str | None:
    if data.startswith(b"\x89PNG\r\n\x1a\n"):
        return "image/png"
    if data.startswith(b"\xff\xd8\xff"):
        return "image/jpeg"
    if data.startswith((b"GIF87a", b"GIF89a")):
        return "image/gif"
    if data.startswith(b"RIFF") and data[8:12] == b"WEBP":
        return "image/webp"
    return None


def cached_image(
    files: ArtifactStore, article_id: int, version: str, name: str
) -> tuple[bytes, str] | None:
    if not re.fullmatch(r"[a-f0-9]{64}\.[a-f0-9]{64}", name):
        return None
    try:
        data = files.open(f"{article_id}/assets/{version}.{name}.img")
    except StorageError:
        return None
    mime = media_type(data)
    if not mime or len(data) > MAX_IMAGE or hashlib.sha256(data).hexdigest() != name[65:]:
        return None
    return data, mime


def _download(client: httpx.Client, url: str, limit: int) -> bytes | None:
    deadline = time.monotonic() + 30
    try:
        with client.stream(
            "GET", url, timeout=15, follow_redirects=False, headers={"Accept-Encoding": "identity"}
        ) as response:
            if response.status_code == 429:
                raise TemporaryError("HTTP 429", response.headers.get("retry-after", ""), True)
            if (
                response.status_code != 200
                or response.headers.get("content-encoding", "identity").lower() != "identity"
            ):
                return None
            mime = response.headers.get("content-type", "").partition(";")[0].strip().lower()
            if mime not in {"image/png", "image/jpeg", "image/gif", "image/webp"}:
                return None
            data = bytearray()
            for chunk in response.iter_bytes():
                if len(data) + len(chunk) > limit or time.monotonic() > deadline:
                    return None
                data.extend(chunk)
            result = bytes(data)
            return result if media_type(result) == mime else None
    except httpx.HTTPError, httpx.InvalidURL, ValueError:
        return None


def save_images(
    body: Tag,
    record: Record,
    version: str,
    files: ArtifactStore,
    client: httpx.Client,
    reserve: Callable[[], None],
    context: str,
) -> str | None:
    tags = body.select("img")
    if not tags:
        log.info("%s Изображения: найдено 0, скачивать нечего", context)
        return None
    article_id = record.id
    hosts = for_record(record).source.image_hosts
    sources = [url for tag in tags if (url := image_url(tag, hosts))]
    urls = list(dict.fromkeys(sources))
    skipped = len(tags) - len(sources) + max(0, len(urls) - MAX_IMAGES)
    index = files.images(article_id, version)
    remaining = MAX_TOTAL
    existing = 0
    pending = {}
    for url in urls[:MAX_IMAGES]:
        key = image_id(url)
        if key in index and (
            cached := cached_image(files, article_id, version, f"{key}.{index[key]}")
        ):
            remaining -= len(cached[0])
            existing += 1
        else:
            pending[key] = url
    total = len(pending)
    log.info(
        "%s Изображения: найдено %d, повторов %d, пропущено %d, уже локально %d, к загрузке %d",
        context,
        len(tags),
        len(sources) - len(urls),
        skipped,
        existing,
        total,
    )
    downloaded = failed = 0
    try:
        for number, (key, url) in enumerate(pending.items(), 1):
            if remaining <= 0:
                log.warning("%s Исчерпан лимит размера изображений статьи", context)
                break
            reserve()
            log.info("%s Изображение %d/%d: загрузка", context, number, total)
            try:
                data = _download(client, url, min(remaining, MAX_IMAGE))
            except TemporaryError as exc:
                failed += 1
                log.warning("%s Изображение %d/%d: %s", context, number, total, exc)
                raise
            if data is None:
                failed += 1
                log.warning("%s Изображение %d/%d: не удалось скачать", context, number, total)
                continue
            files.put(article_id, f"{version}.{key}", "img", data)
            remaining -= len(data)
            downloaded += 1
            log.info(
                "%s Изображение %d/%d: сохранено %d байт, скачано %d/%d",
                context,
                number,
                total,
                len(data),
                downloaded,
                total,
            )
    finally:
        log.info(
            "%s Изображения: скачано %d/%d, ошибок %d, не завершено %d, всего локально %d",
            context,
            downloaded,
            total,
            failed,
            total - downloaded - failed,
            existing + downloaded,
        )
    saved = existing + downloaded
    if skipped or saved < len(urls):
        return f"Не все изображения доступны локально (сохранено: {saved})."
    return None
