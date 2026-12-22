import hashlib

from .ports import Article, ArtifactStore, CatalogStore, Conflict, StorageError


def contents(files: ArtifactStore, item: Article, fmt: str) -> bytes:
    ref = {"html": item.html, "md": item.md}.get(fmt)
    if not ref or not ref.key.startswith(f"{item.record.id}/") or not ref.key.endswith(f".{fmt}"):
        raise StorageError("Некорректная ссылка на файл")
    data = files.open(ref.key)
    if not data or len(data) != ref.size or hashlib.sha256(data).hexdigest() != ref.sha256:
        raise StorageError("Файл повреждён. Требуется проверка архива.")
    return data


def verified(catalog: CatalogStore, files: ArtifactStore, item: Article, fmt: str) -> bytes:
    try:
        return contents(files, item, fmt)
    except StorageError as exc:
        if item.status != "check":
            catalog.record_verification(item.record.id, "check", expected=item)
        raise Conflict(str(exc)) from exc


def damaged(catalog: CatalogStore, files: ArtifactStore, item: Article) -> set[str]:
    bad = set()
    for fmt, ref in (("html", item.html), ("md", item.md)):
        if ref:
            try:
                verified(catalog, files, item, fmt)
            except Conflict:
                bad.add(fmt)
        elif item.status == "saved" or (fmt == "html" and item.status == "html"):
            catalog.record_verification(item.record.id, "check", expected=item)
            bad.add(fmt)
    return bad
