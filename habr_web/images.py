import hashlib
import re

from bs4 import Tag

from .ports import ArtifactStore, StorageError

MAX_IMAGE = 8 * 1024 * 1024


def image_url(tag: Tag) -> str | None:
    url = str(tag.get("src", ""))
    if len(url) <= 4096 and re.fullmatch(r"https://habrastorage\.org/[^\s\\#]+", url):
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
