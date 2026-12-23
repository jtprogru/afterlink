import re
import secrets
import uuid
from datetime import UTC, datetime
from pathlib import Path
from typing import Annotated, Literal
from urllib.parse import urlencode

from fastapi import APIRouter, Depends, FastAPI, Form, HTTPException, Query, Request, UploadFile
from fastapi.exception_handlers import request_validation_exception_handler
from fastapi.exceptions import RequestValidationError
from fastapi.responses import FileResponse, HTMLResponse, RedirectResponse, Response
from fastapi.staticfiles import StaticFiles
from starlette.exceptions import HTTPException as HTTPError
from starlette.middleware.trustedhost import TrustedHostMiddleware

from . import batch_routes, import_routes
from .adapters import db
from .adapters.catalog import Catalog
from .adapters.files import Files
from .adapters.jobs import Jobs
from .archive import damaged, verified
from .catalog import parse_url
from .collection import COLLECTION_LIMIT, processed_candidates, random_collection, suggest
from .images import cached_image
from .library import FACETS, Library, published, topics
from .ports import Article, ArtifactStore, CatalogStore, Conflict, JobStore, Record, StorageError
from .processing import ProcessingError, extract_body
from .reader import reader_html
from .sources import domains
from .web import (
    HTML_UPLOAD_MIB,
    MIB,
    ROOT,
    LocalOnly,
    get_catalog,
    get_files,
    get_jobs,
    render,
    require_csrf,
)

router = APIRouter()
CatalogDep = Annotated[CatalogStore, Depends(get_catalog)]
JobsDep = Annotated[JobStore, Depends(get_jobs)]
FilesDep = Annotated[ArtifactStore, Depends(get_files)]
PAGE_SIZES = (10, 25, 50, 100, 500)
SORTS = {"added": "По добавлению", "published": "По публикации", "title": "По названию"}
FLAGS = {
    "readable": "Можно читать локально",
    "manual_html": "Сохранены из браузера",
    "attention": "Нужны действия",
    "unavailable": "Недоступен оригинал",
    "known": "Указана сложность",
}


def catalog_params(request: Request) -> dict[str, str]:
    params = request.query_params
    keys = ("page", "size", "sort", "status", "q", "site", *FACETS, *FLAGS)
    return {key: params[key] for key in keys if key in params}


def query_string(params: dict[str, str]) -> str:
    return "?" + urlencode(params) if params else ""


def catalog_query(request: Request) -> str:
    if request.url.path.startswith("/articles/") and "collection" in request.query_params:
        return "?collection=" + ",".join(map(str, collection_ids(request)))
    return query_string(catalog_params(request))


@router.post("/theme", dependencies=[Depends(require_csrf)])
def set_theme(
    theme: Annotated[Literal["auto", "light", "dark"], Form()],
    back: Annotated[str, Form()],
) -> RedirectResponse:
    if not re.fullmatch(
        r"/(?:catalog|imports|processing|collection|articles/[0-9]+(?:/read)?)?(?:\?.*)?", back
    ):
        raise HTTPException(422, "Некорректный адрес возврата")
    response = RedirectResponse(back, status_code=303)
    response.set_cookie("theme", theme, max_age=31536000, samesite="strict")
    return response


@router.get("/favicon.ico")
def favicon() -> FileResponse:
    return FileResponse(ROOT / "static" / "favicon.ico", media_type="image/x-icon")


@router.get("/apple-touch-icon.png")
@router.get("/apple-touch-icon-precomposed.png")
def apple_touch_icon() -> FileResponse:
    return FileResponse(ROOT / "static" / "apple-touch-icon.png", media_type="image/png")


@router.get("/healthz")
def health(catalog: CatalogDep) -> dict[str, str]:
    catalog.list_page(1, 1)
    return {"status": "ok"}


@router.get("/")
def index(
    request: Request,
    catalog: CatalogDep,
    jobs: JobsDep,
    page: Annotated[int, Query(ge=1)] = 1,
) -> Response:
    if query := catalog_query(request):
        return RedirectResponse("/catalog" + query)
    return dashboard(request, catalog, jobs)


def dashboard(
    request: Request, catalog: CatalogStore, jobs: JobStore, *, url: str = "", error: str = ""
) -> HTMLResponse:
    library = catalog.library()
    older = library.older(datetime.now(UTC).date())
    start = request.query_params.get("older")
    if start:
        position = next((i for i, item in enumerate(older) if str(item.record.id) == start), 0)
        older = older[position:] + older[:position]
    candidates = processed_candidates(library.articles)
    suggestion = suggest(
        candidates,
        current=request.query_params.get("suggestion"),
        another=request.query_params.get("another"),
    )
    return render(
        request,
        "dashboard.html",
        suggestion=suggestion,
        can_change=len(candidates) > 1,
        suggestion_date=published(suggestion) if suggestion else None,
        suggestion_topics=topics(suggestion) if suggestion else (),
        topics=library.groups("topic")[:8],
        years=library.groups("year"),
        authors=library.groups("author")[:5],
        labels=library.groups("label")[:8],
        complexities=library.groups("complexity"),
        recent_articles=library.articles[:3],
        older=older[:3],
        next_old=older[3].record.id if len(older) > 3 else None,
        summary=library.summary(),
        manual_html=len(library.select({"manual_html": "1"})),
        unavailable=len(library.select({"unavailable": "1"})),
        attention=len(library.select({"attention": "1"})),
        readable=len(library.select({"readable": "1"})),
        last_seen=jobs.last_seen(),
        url=url,
        error=error,
        status_code=422 if error else 200,
    )


def collection_ids(request: Request) -> list[int]:
    params = request.query_params
    values = params.getlist("collection") + params.getlist("first")
    if not values:
        return []
    limit = 1 if "first" in params else COLLECTION_LIMIT
    ids = values[0].split(",", limit)
    if (
        len(values) != 1
        or len(ids) > limit
        or len(set(ids)) != len(ids)
        or any(not re.fullmatch(r"[1-9][0-9]{0,18}", i) or int(i) >= 2**63 for i in ids)
    ):
        raise HTTPException(422, "Некорректные ID статей в подборке")
    return [int(i) for i in ids]


@router.get("/collection")
def collection(request: Request, catalog: CatalogDep) -> HTMLResponse:
    ids = collection_ids(request)
    candidates = processed_candidates(catalog.library().articles)
    if "collection" in request.query_params:
        records = [candidates[i] for i in ids if i in candidates]
    else:
        records = random_collection(candidates, ids[0] if ids else None)
    return render(request, "collection.html", records=records)


@router.get("/catalog")
def catalog_page(
    request: Request,
    catalog: CatalogDep,
    jobs: JobsDep,
    page: Annotated[int, Query(ge=1)] = 1,
    size: int = 25,
    status: str = "total",
) -> HTMLResponse:
    library = catalog.library()
    params = catalog_params(request)
    if params.get("sort", "added") not in SORTS:
        raise HTTPException(422, "Неизвестный порядок сортировки")
    year = params.get("year")
    if year and not (len(year) == 4 and year.isascii() and year.isdigit() and year != "0000"):
        raise HTTPException(422, "Укажите год публикации четырьмя цифрами")
    if any(params[key] != "1" for key in FLAGS if key in params):
        raise HTTPException(422, "Некорректный флаг каталога")
    if params.get("site") and params["site"] not in domains():
        raise HTTPException(422, "Неизвестный сайт публикации")
    selection = Library(library.select({**params, "status": "total"}), library.errors)
    counts = selection.summary()
    if size not in PAGE_SIZES or status not in counts:
        raise HTTPException(422, "Неизвестный размер страницы или статус статьи")
    matches = selection.select({"status": status})
    total = len(matches)
    pages = max(1, (total + size - 1) // size)
    context = {k: v for k, v in params.items() if k != "page" and v.strip()}
    filters = {
        key: query_string({k: v for k, v in context.items() if k != key})
        for key in context
        if key not in ("size", "sort") and not (key == "status" and status == "total")
    }
    current_metric = status if status != "total" or not filters else None
    included = set()
    if status == "total" and "attention" in filters and total:
        # Attention is a union: a record awaiting review need not have an error.
        if counts["errors"] == total:
            current_metric = "errors"
        elif not counts["errors"]:
            current_metric = "check"
        else:
            included = {"errors", "check"}
    if page > pages:
        if not filters:
            raise HTTPException(404, "Нет такой страницы каталога")
        # The worker can empty the last page of a filtered list during live refresh.
        page = pages
        params["page"] = str(page)
    articles = matches[(page - 1) * size : page * size]
    first = 1 if page <= 5 else page - 2
    last = pages if page >= pages - 4 else page + 2
    numbers = sorted({1, pages, *range(first, last + 1)})
    groups = {key: [g.name for g in library.groups(key)] for key in FACETS}
    for key, names in groups.items():
        # A bookmarked group may no longer exist; keep it when another filter changes.
        current = params.get(key, "").strip()
        if current and current.casefold() not in map(str.casefold, names):
            names.append(current)
    return render(
        request,
        "index.html",
        page_context=context,
        filters=filters,
        flags=FLAGS,
        facets=FACETS,
        groups=groups,
        sorts=SORTS,
        params=params,
        summary=counts,
        current_metric=current_metric,
        included=included,
        catalog_total=len(library.articles),
        total=total,
        articles=articles,
        errors=library.errors,
        active=jobs.active_states([item.record.id for item in articles]),
        last_seen=jobs.last_seen(),
        page=page,
        pages=pages,
        numbers=numbers,
        sizes=PAGE_SIZES,
        size=size,
        status=status,
        catalog_query=query_string(params),
    )


@router.post("/articles", dependencies=[Depends(require_csrf)])
def add_article(
    request: Request, catalog: CatalogDep, jobs: JobsDep, url: Annotated[str, Form()] = ""
) -> Response:
    try:
        article_id, normalized = parse_url(url)
    except ValueError as exc:
        return dashboard(request, catalog, jobs, url=url, error=str(exc))
    report = catalog.merge_batch([Record(article_id, normalized)], "manual")
    suffix = "" if report.added else "?duplicate=1"
    return RedirectResponse(f"/articles/{article_id}{suffix}", status_code=303)


def find(catalog: CatalogStore, article_id: int) -> Article:
    item = catalog.get(article_id) if 0 < article_id <= 2**63 - 1 else None
    if item is None:
        raise HTTPException(404, "Статьи с таким ID нет в каталоге.")
    return item


@router.get("/articles/{article_id}")
def article(
    request: Request,
    article_id: int,
    catalog: CatalogDep,
    jobs: JobsDep,
    files: FilesDep,
    duplicate: bool = False,
) -> HTMLResponse:
    query = catalog_query(request)
    item = find(catalog, article_id)
    bad = damaged(catalog, files, item)
    if bad:
        item = find(catalog, article_id)
    job = jobs.latest(article_id)
    active = job is not None and job.state in ("running", "queued", "retry_wait")
    paused = (
        job is not None
        and job.batch_id is not None
        and job.state in ("queued", "retry_wait")
        and jobs.active_states([article_id]).get(article_id) == "paused"
    )
    return render(
        request,
        "article.html",
        catalog_query=query,
        article=item,
        duplicate=duplicate,
        bad=bad,
        job=job,
        active=active,
        paused=paused,
        source_only=item.manual_saved and job is not None and job.source_only,
        retry=jobs.retry_candidate(article_id) if job and not active else None,
        last_seen=jobs.last_seen(),
    )


@router.get("/articles/{article_id}/read")
def reader(request: Request, article_id: int, catalog: CatalogDep, files: FilesDep) -> HTMLResponse:
    query = catalog_query(request)
    item = find(catalog, article_id)
    if not item.html:
        raise HTTPException(404, "Локальная копия статьи ещё не сохранена.")
    raw = verified(catalog, files, item, "html")
    try:
        details, body = extract_body(item.record, raw)
        content = reader_html(body, item.record, files.images(article_id, item.html.sha256))
    except (ProcessingError, RecursionError) as exc:
        raise HTTPException(409, "Не удалось извлечь статью из сохранённого HTML.") from exc
    response = render(
        request,
        "reader.html",
        article=item,
        details=details,
        content=content,
        catalog_query=query,
    )
    response.headers["X-DNS-Prefetch-Control"] = "off"
    response.headers["Content-Security-Policy"] = "script-src 'none'; connect-src 'none'"
    return response


@router.get("/articles/{article_id}/assets/{name}")
def image(article_id: int, name: str, catalog: CatalogDep, files: FilesDep) -> Response:
    item = find(catalog, article_id)
    cached = item.html and cached_image(files, article_id, item.html.sha256, name)
    if not cached:
        raise HTTPException(404, "Локальное изображение недоступно.")
    data, mime = cached
    return Response(data, media_type=mime)


@router.get("/articles/{article_id}/files/{fmt}")
def download(article_id: int, fmt: str, catalog: CatalogDep, files: FilesDep) -> Response:
    item = find(catalog, article_id)
    if not {"html": item.html, "md": item.md}.get(fmt):
        raise HTTPException(404, "Файл не найден")
    data = verified(catalog, files, item, fmt)
    return Response(
        data,
        media_type="application/octet-stream",
        headers={"Content-Disposition": f'attachment; filename="{article_id}.{fmt}"'},
    )


@router.post("/articles/{article_id}/html", dependencies=[Depends(require_csrf)])
def upload_html(
    request: Request,
    article_id: int,
    catalog: CatalogDep,
    files: FilesDep,
    jobs: JobsDep,
    file: UploadFile,
) -> RedirectResponse:
    query = catalog_query(request)
    item = find(catalog, article_id)
    if jobs.active_states([article_id]):
        raise Conflict("Дождитесь завершения текущего задания статьи")
    limit = HTML_UPLOAD_MIB * MIB
    raw = file.file.read(limit + 1)
    if len(raw) > limit:
        raise HTTPException(413, f"Размер HTML превышает {HTML_UPLOAD_MIB} МиБ")
    try:
        extract_body(item.record, raw)
    except ProcessingError as exc:
        raise HTTPException(422, str(exc)) from exc
    except RecursionError as exc:
        raise HTTPException(422, "Слишком глубокая вложенность HTML") from exc
    html = files.put(article_id, uuid.uuid4().hex, "html", raw)
    jobs.enqueue(article_id, "refresh", html=html)
    return RedirectResponse(f"/articles/{article_id}{query}", status_code=303)


@router.post("/articles/{article_id}/jobs", dependencies=[Depends(require_csrf)])
def enqueue(
    request: Request,
    article_id: int,
    catalog: CatalogDep,
    jobs: JobsDep,
    mode: Annotated[str, Form()] = "process",
) -> RedirectResponse:
    query = catalog_query(request)
    find(catalog, article_id)
    if mode not in {"process", "refresh", "rebuild", "retry", "images"}:
        raise HTTPException(422, "Неизвестный режим обработки")
    jobs.enqueue(article_id, mode)
    return RedirectResponse(f"/articles/{article_id}{query}", status_code=303)


def http_error(request: Request, exc: Exception) -> HTMLResponse:
    assert isinstance(exc, HTTPError)
    return render(
        request,
        "error.html",
        status_code=exc.status_code,
        heading=f"Ошибка {exc.status_code}",
        detail=exc.detail,
    )


async def validation_error(request: Request, exc: Exception) -> Response:
    assert isinstance(exc, RequestValidationError)
    if "text/html" not in request.headers.get("accept", ""):
        return await request_validation_exception_handler(request, exc)
    return http_error(request, HTTPException(422, "Проверьте адрес страницы или значения в форме."))


def storage_error(request: Request, exc: Exception) -> HTMLResponse:
    return render(
        request,
        "error.html",
        status_code=409 if isinstance(exc, Conflict) else 503,
        heading="Операция не выполнена",
        detail=str(exc),
    )


def create_app(root: Path) -> FastAPI:
    db.initialize(root)
    app = FastAPI(title="Afterlink", docs_url=None, redoc_url=None, openapi_url=None)
    app.state.root = root
    app.state.secret = secrets.token_bytes(32)
    catalog: CatalogStore = Catalog(root)
    jobs: JobStore = Jobs(root)
    app.state.catalog = catalog
    app.state.jobs = jobs
    files: ArtifactStore = Files(root)
    app.state.files = files
    app.add_middleware(LocalOnly)
    app.add_middleware(
        TrustedHostMiddleware, allowed_hosts=["127.0.0.1", "localhost", "testserver"]
    )
    app.add_exception_handler(HTTPError, http_error)
    app.add_exception_handler(RequestValidationError, validation_error)
    app.add_exception_handler(StorageError, storage_error)
    app.mount("/static", StaticFiles(directory=ROOT / "static"), name="static")
    app.include_router(router)
    app.include_router(import_routes.router)
    app.include_router(batch_routes.router)
    return app
