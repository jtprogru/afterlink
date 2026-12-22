import json
from datetime import datetime

from .catalog import parse_url
from .ports import Record

MAX_BYTES = 5 * 1024 * 1024
MAX_RECORDS = 10_000


def _reject_constant(value: str) -> None:
    raise ValueError(value)


def parse_snapshot(data: bytes) -> list[Record]:
    if len(data) > MAX_BYTES:
        raise ValueError("Размер файла превышает 5 МиБ")
    try:
        rows = json.loads(data.decode("utf-8-sig"), parse_constant=_reject_constant)
    except UnicodeDecodeError as exc:
        raise ValueError("Ожидается файл в кодировке UTF-8") from exc
    except json.JSONDecodeError as exc:
        raise ValueError(f"Ошибка JSON: строка {exc.lineno}, столбец {exc.colno}") from exc
    except (ValueError, RecursionError) as exc:
        raise ValueError("Недопустимое число или глубина вложенности в JSON") from exc
    if not isinstance(rows, list) or not rows:
        raise ValueError("Ожидается непустой массив JSON")
    if len(rows) > MAX_RECORDS:
        raise ValueError(f"Допустимо не более {MAX_RECORDS} записей")
    result = []
    for number, row in enumerate(rows, 1):
        try:
            result.append(_record(row))
        except ValueError as exc:
            raise ValueError(f"Строка {number}, {exc}") from exc
    return result


def _text(value: object, field: str) -> str:
    if not isinstance(value, str):
        raise ValueError(f"{field}: ожидается строка")
    try:
        value.encode("utf-8")
    except UnicodeEncodeError as exc:
        raise ValueError(f"{field}: некорректный символ Unicode") from exc
    return value


def _record(row: object) -> Record:
    if not isinstance(row, dict):
        raise ValueError("ожидается объект JSON")
    url = _text(row.get("url"), "url")
    try:
        article_id, url = parse_url(url)
    except ValueError as exc:
        raise ValueError(f"url: {exc}") from exc
    if row.keys() == {"url"}:
        return Record(article_id, url)
    raw_id = _text(row.get("id"), "id")
    if raw_id.lstrip("0") != str(article_id):
        raise ValueError("id: не совпадает с ID статьи по url")
    title = _text(row.get("title"), "title")
    if not title.strip():
        raise ValueError("title: заголовок не должен быть пустым")
    author = _text(row.get("author"), "author")
    published = _text(row.get("publishedAt"), "publishedAt")
    try:
        datetime.fromisoformat(published)
    except ValueError as exc:
        raise ValueError("publishedAt: ожидается дата в формате ISO 8601") from exc
    hubs = row.get("hubs")
    if not isinstance(hubs, list):
        raise ValueError("hubs: ожидается массив строк")
    page = row.get("page")
    if type(page) is not int or not -(2**63) <= page < 2**63:
        raise ValueError("page: ожидается 64-битное целое число")
    return Record(
        article_id, url, title, author, published, tuple(_text(h, "hubs") for h in hubs), page
    )


def duplicate_rows(records: list[Record]) -> list[int]:
    seen: set[int] = set()
    duplicates = []
    for number, record in enumerate(records, 1):
        if record.id in seen:
            duplicates.append(number)
        seen.add(record.id)
    return duplicates
