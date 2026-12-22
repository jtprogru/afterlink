import json
import subprocess
import time
from collections.abc import Callable
from datetime import UTC, datetime
from html import escape
from urllib.parse import urljoin, urlsplit

import httpx
from bs4 import BeautifulSoup, Tag
from bs4.exceptions import ParserRejectedMarkup

from .catalog import complexity_label, parse_url
from .ports import Record


class ConverterUnavailable(Exception):
    pass


class ProcessingError(Exception):
    pass


class UnavailableError(ProcessingError):
    pass


class TemporaryError(ProcessingError):
    def __init__(self, message: str, retry_after: str = "", pause_all: bool = False):
        super().__init__(message)
        self.retry_after = retry_after
        self.pause_all = pause_all


def check_pandoc() -> None:
    try:
        subprocess.run(
            ["pandoc", "--sandbox", "--version"], check=True, capture_output=True, timeout=5
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise ConverterUnavailable("Нужен Pandoc с поддержкой --sandbox") from exc


def _modified_at(page: BeautifulSoup, article_id: int) -> float | None:
    for script in page.select('script[type="application/ld+json"]'):
        try:
            item = json.loads(script.string or "")
            if not isinstance(item, dict) or item.get("@type") != "Article":
                continue
            if "url" in item and parse_url(str(item["url"]))[0] != article_id:
                continue
            date = datetime.fromisoformat(str(item.get("dateModified")))
            if date.tzinfo is not None:
                return date.astimezone(UTC).timestamp()
        except ValueError, OverflowError, RecursionError:
            continue
    return None


def extract_body(record: Record, raw: bytes) -> tuple[Record, Tag]:
    try:
        page = BeautifulSoup(raw.decode(), "html.parser")
    except (UnicodeDecodeError, ParserRejectedMarkup) as exc:
        raise ProcessingError("Некорректный HTML, ожидается UTF-8") from exc
    identities = [str(tag["data-article-id"]) for tag in page.select("article[data-article-id]")]
    for tag in page.select('link[rel=canonical][href], meta[property="og:url"][content]'):
        try:
            address = urljoin(record.url, str(tag.get("href") or tag.get("content")))
            identities.append(str(parse_url(address)[0]))
        except ValueError as exc:
            raise ProcessingError("Неверный адрес статьи в HTML") from exc
    if set(identities) != {str(record.id)}:
        raise ProcessingError("ID статьи не подтверждён в HTML")
    title = page.select_one("h1")
    author = page.select_one(".tm-user-info__username")
    date = page.select_one("time[datetime]")
    hubs = tuple(
        link.get_text(strip=True)
        for link in page.select(".tm-hubs-list__link, .tm-publication-hub__link > span:first-child")
    )
    labels = dict.fromkeys(
        text
        for label in page.select(".tm-article-labels .publication-label")
        if (text := label.get_text(" ", strip=True))
    )
    complexity = page.select_one(".tm-article-complexity__label")
    body = page.select_one("#post-content-body") or page.select_one(".tm-article-body")
    if body is None or title is None:
        raise ProcessingError("Не найдены заголовок или текст статьи")
    for tag in body.select("nav, aside, script, style, form, .tm-comments, .tm-ad-banner"):
        tag.decompose()
    if not body.get_text(strip=True) or not title.get_text(strip=True):
        raise ProcessingError("Пустой заголовок или текст статьи")
    for key in ("href", "src"):
        for tag in body.select(f"[{key}]"):
            try:
                url = urljoin(record.url, str(tag[key]))
                if urlsplit(url).scheme not in ("http", "https", "mailto"):
                    raise ValueError
                tag[key] = url
            except ValueError:
                del tag[key]
    headline = title.get_text(" ", strip=True)
    details = Record(
        record.id,
        record.url,
        headline,
        author.get_text(strip=True) if author else None,
        str(date["datetime"]) if date else None,
        hubs or None,
        labels=tuple(labels) or None,
        complexity=(complexity.get_text(strip=True) or None) if complexity else None,
        modified_at=_modified_at(page, record.id),
    )
    return details, body


def extract(record: Record, raw: bytes) -> tuple[Record, str]:
    details, body = extract_body(record, raw)
    return details, markdown_source(details, body)


def markdown_source(record: Record, body: Tag) -> str:
    header = f'<h1>{escape(record.title or "")}</h1><a href="{escape(record.url)}">Оригинал</a>'
    header += f"<p>Сложность: {escape(complexity_label(record))}</p>"
    if record.labels:
        header += f"<p>Метки: {escape(', '.join(record.labels))}</p>"
    return header + str(body)


def convert(fragment: str) -> bytes:
    try:
        result = subprocess.run(
            ["pandoc", "--sandbox", "-f", "html", "-t", "gfm-raw_html", "--wrap=none"],
            check=True,
            input=fragment.encode(),
            capture_output=True,
            timeout=30,
            start_new_session=True,
        )
    except OSError as exc:
        raise ConverterUnavailable("Не удалось запустить Pandoc") from exc
    except subprocess.TimeoutExpired as exc:
        raise ProcessingError("Таймаут Pandoc") from exc
    except subprocess.CalledProcessError as exc:
        raise ProcessingError(f"Ошибка Pandoc: код {exc.returncode}") from exc
    if not result.stdout.strip():
        raise ProcessingError("Пустой ответ Pandoc")
    return result.stdout


def fetch(record: Record, client: httpx.Client, before: Callable[[bool], None]) -> bytes:
    try:
        return _download(record, client, before)
    except httpx.TimeoutException as exc:
        raise TemporaryError("Таймаут сети") from exc
    except httpx.TransportError as exc:
        raise TemporaryError("Ошибка соединения") from exc
    except (httpx.HTTPError, httpx.InvalidURL, ValueError) as exc:
        raise ProcessingError("Неверный ответ или переход") from exc


def _download(record: Record, client: httpx.Client, before: Callable[[bool], None]) -> bytes:
    address = record.url
    for hop in range(4):
        try:
            article_id, url = parse_url(address)
            if article_id != record.id:
                raise ValueError
        except ValueError as exc:
            raise ProcessingError("Запрещённый переход: неверный адрес или ID") from exc
        before(hop == 0)
        deadline = time.monotonic() + 30
        with client.stream(
            "GET", url, timeout=30, follow_redirects=False, headers={"Accept-Encoding": "identity"}
        ) as response:
            if response.has_redirect_location:
                address = urljoin(url, response.headers["location"])
                continue
            status = response.status_code
            if status in (408, 429) or 500 <= status < 600:
                raise TemporaryError(
                    f"HTTP {status}", response.headers.get("retry-after", ""), status == 429
                )
            if status in (401, 403, 404, 410, 451):
                raise UnavailableError(f"HTTP {status}")
            if status != 200:
                raise ProcessingError(f"HTTP {status}")
            if (
                response.headers.get("content-type", "").partition(";")[0].strip().lower()
                != "text/html"
            ):
                raise ProcessingError("Ожидался HTML")
            if response.headers.get("content-encoding", "identity").lower() != "identity":
                raise ProcessingError("Неожиданное сжатие HTML")
            data = bytearray()
            for chunk in response.iter_bytes():
                if time.monotonic() > deadline:
                    raise TemporaryError("Таймаут чтения HTML")
                if len(data) + len(chunk) > 8 * 1024 * 1024:
                    raise ProcessingError("Превышен размер HTML (8 МиБ)")
                data.extend(chunk)
            return bytes(data)
    raise ProcessingError("Слишком много переходов")
