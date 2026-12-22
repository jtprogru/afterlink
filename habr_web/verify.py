import os
from pathlib import Path

from .adapters import db
from .adapters.catalog import Catalog
from .adapters.files import Files
from .archive import damaged
from .ports import StorageError


def main() -> int:
    root = Path(os.environ.get("HABR_DATA_DIR", "data/habr_web"))
    db.initialize(root, create=False)
    catalog = Catalog(root)
    files = Files(root)
    checked = problems = 0
    page = 1
    while items := catalog.list_page(page, 100):
        for item in items:
            if item.status == "waiting" and not (item.html or item.md):
                continue
            checked += 1
            bad = damaged(catalog, files, item)
            if bad or item.status == "check":
                problems += 1
                reason = ", ".join(sorted(bad)) or "нужна ручная проверка"
                print(f"Статья №{item.record.id}: {reason}")
        page += 1
    print(f"Проверено: {checked}. Требуют проверки: {problems}.")
    return int(bool(problems))


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except StorageError as exc:
        raise SystemExit(str(exc)) from exc
