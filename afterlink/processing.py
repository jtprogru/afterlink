import subprocess
from collections.abc import Callable
from html import escape
from time import monotonic
from urllib.parse import urljoin, urlsplit

import httpx
from bs4 import BeautifulSoup, Tag
from bs4.exceptions import ParserRejectedMarkup

from .catalog import complexity_label
from .ports import Record
from .sources import for_record
from .sources.base import ProcessingError as ProcessingError
from .sources.base import UnavailableError as UnavailableError


class ConverterUnavailable(Exception):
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


def extract_body(record: Record, raw: bytes) -> tuple[Record, Tag]:
    try:
        page = BeautifulSoup(raw.decode(), "html.parser")
    except (UnicodeDecodeError, ParserRejectedMarkup) as exc:
        raise ProcessingError("Некорректный HTML, ожидается UTF-8") from exc
    address = for_record(record)
    details, body = address.source.extract(address, page)
    for tag in body.select("nav, aside, script, style, form, iframe, noscript, template"):
        tag.decompose()
    if not body.get_text(strip=True) or not details.title:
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
    article = for_record(record)
    address = article.url
    for hop in range(4):
        try:
            url = article.same_article(address)
        except ValueError as exc:
            raise ProcessingError("Запрещённый переход: неверный адрес или ID") from exc
        before(hop == 0)
        deadline = monotonic() + 30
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
                if monotonic() > deadline:
                    raise TemporaryError("Таймаут чтения HTML")
                if len(data) + len(chunk) > 8 * 1024 * 1024:
                    raise ProcessingError("Превышен размер HTML (8 МиБ)")
                data.extend(chunk)
            return bytes(data)
    raise ProcessingError("Слишком много переходов")
