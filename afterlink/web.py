import hmac
import re
import secrets
import time
from datetime import UTC, datetime
from pathlib import Path
from typing import cast

from fastapi import HTTPException, Request
from fastapi.responses import HTMLResponse
from fastapi.templating import Jinja2Templates
from starlette.types import ASGIApp, Message, Receive, Scope, Send

from .catalog import complexity_label
from .ports import ArtifactStore, CatalogStore, JobStore
from .sources import domains

ROOT = Path(__file__).parent
HTML_UPLOAD_MIB = 20
MIB = 1024 * 1024
TEMPLATES = Jinja2Templates(directory=ROOT / "templates")
TEMPLATES.env.globals.update(
    html_upload_mib=HTML_UPLOAD_MIB,
    complexity_label=complexity_label,
    archive_states={
        "waiting": "Ожидает",
        "saved": "Сохранена",
        "html": "Сохранён HTML",
        "check": "Требует проверки",
    },
    html_origins={"auto": "С сайта", "manual": "Из браузера", "legacy": "Из архива"},
    job_states={
        "paused": "На паузе",
        "queued": "В очереди",
        "running": "В работе",
        "retry_wait": "Ожидает повтора",
        "failed": "Ошибка",
        "source-only": "Обновление не удалось",
        "cancelled": "Отменено",
        "succeeded": "Выполнено",
    },
    job_stages={
        "queued": "Подготовка",
        "download": "Загрузка HTML",
        "verify": "Проверка HTML",
        "convert": "Конвертация в Markdown",
        "images": "Загрузка изображений",
        "illustrations": "Загрузка изображений",
        "publish": "Сохранение файлов",
        "done": "Готово",
    },
    sources={"manual": "Вручную", "json": "JSON", "legacy": "Архив"},
)


def timestamp(value: float) -> str:
    return datetime.fromtimestamp(value, UTC).strftime("%d.%m.%Y %H:%M UTC")


TEMPLATES.env.filters["timestamp"] = timestamp


def get_catalog(request: Request) -> CatalogStore:
    return cast(CatalogStore, request.app.state.catalog)


def get_jobs(request: Request) -> JobStore:
    return cast(JobStore, request.app.state.jobs)


def get_files(request: Request) -> ArtifactStore:
    return cast(ArtifactStore, request.app.state.files)


def data_dir(request: Request) -> Path:
    return cast(Path, request.app.state.root)


def session_id(request: Request) -> str:
    if not hasattr(request.state, "session"):
        cookie = request.cookies.get("afterlink_session", "")
        request.state.session = (
            cookie if re.fullmatch(r"[a-f0-9]{64}", cookie) else secrets.token_hex(32)
        )
    return str(request.state.session)


def csrf_token(request: Request) -> str:
    return hmac.digest(request.app.state.secret, session_id(request).encode(), "sha256").hex()


async def require_csrf(request: Request) -> None:
    form = await request.form()
    supplied = form.get("csrf")
    if not isinstance(supplied, str) or not secrets.compare_digest(
        supplied.encode(), csrf_token(request).encode()
    ):
        raise HTTPException(403, "Форма устарела. Обновите страницу и повторите действие.")


def render(
    request: Request, template: str, *, status_code: int = 200, **context: object
) -> HTMLResponse:
    context.setdefault("now", time.time())
    context["article_domains"] = domains()
    response = TEMPLATES.TemplateResponse(
        request, template, {"csrf": csrf_token(request), **context}, status_code=status_code
    )
    if request.cookies.get("afterlink_session") != session_id(request):
        response.set_cookie(
            "afterlink_session", session_id(request), httponly=True, samesite="strict"
        )
    return response


class LocalOnly:
    """Cap streamed bodies before multipart parsing, including requests without Content-Length."""

    def __init__(self, app: ASGIApp):
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            await self.app(scope, receive, send)
            return
        html_upload = scope["method"] == "POST" and re.fullmatch(
            r"/articles/[0-9]+/html", scope["path"]
        )
        file_mib = HTML_UPLOAD_MIB if html_upload else 5
        max_body = (file_mib + 1) * MIB  # Allow for multipart headers and form fields.
        size = 0

        async def limited() -> Message:
            nonlocal size
            message = await receive()
            size += len(message.get("body", b""))
            if size > max_body:
                raise HTTPException(
                    413, f"Слишком большой запрос. Максимальный размер файла — {file_mib} МиБ."
                )
            return message

        async def secure(message: Message) -> None:
            if message["type"] == "http.response.start":
                message["headers"].extend(
                    [
                        (
                            b"content-security-policy",
                            b"default-src 'none'; style-src 'self'; img-src 'self'; "
                            b"script-src 'self'; connect-src 'self'; base-uri 'none'; "
                            b"form-action 'self'; frame-ancestors 'none'",
                        ),
                        (b"x-content-type-options", b"nosniff"),
                        (b"referrer-policy", b"no-referrer"),
                        (b"cache-control", b"no-store"),
                    ]
                )
            await send(message)

        await self.app(scope, limited, secure)
