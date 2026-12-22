from threading import Lock
from typing import Annotated, cast

from fastapi import APIRouter, Depends, File, Form, HTTPException, Request, UploadFile
from fastapi.responses import HTMLResponse, RedirectResponse, Response

from .adapters.snapshots import Snapshots, read_local
from .imports import MAX_BYTES, duplicate_rows, parse_snapshot
from .ports import CatalogStore
from .web import data_dir, get_catalog, render, require_csrf, session_id

router = APIRouter(prefix="/imports")
type CatalogDep = Annotated[CatalogStore, Depends(get_catalog)]
_init = Lock()


def _snapshots(request: Request) -> Snapshots:
    with _init:
        if not hasattr(request.app.state, "snapshots"):
            request.app.state.snapshots = Snapshots()
        return cast(Snapshots, request.app.state.snapshots)


@router.get("")
def imports(request: Request, report: str | None = None) -> HTMLResponse:
    if report is not None:
        result = _snapshots(request).report(session_id(request), report)
        if result is None:
            return _expired(request)
        count = result.added + result.enriched + result.unchanged + result.duplicates
        return render(request, "imports.html", report=result, count=count)
    return render(request, "imports.html")


@router.post("/preview", dependencies=[Depends(require_csrf)])
def preview(
    request: Request,
    catalog: CatalogDep,
    file: Annotated[UploadFile | None, File()] = None,
    source: Annotated[str | None, Form()] = None,
) -> HTMLResponse:
    try:
        if file is not None and source is None:
            data = file.file.read(MAX_BYTES + 1)
        elif file is None and source == "source.json":
            data = read_local(data_dir(request))
        else:
            raise ValueError("Выберите файл или локальный source.json")
        records = parse_snapshot(data)
    except OSError:
        return render(
            request,
            "imports.html",
            status_code=422,
            error="Не удалось прочитать файл. Проверьте доступ к файлу.",
        )
    except ValueError as exc:
        return render(request, "imports.html", status_code=422, error=str(exc))
    report = catalog.merge_batch(records, "json", preview=True)
    token = _snapshots(request).save(session_id(request), data)
    return render(
        request,
        "imports.html",
        records=records[:10],
        duplicates=duplicate_rows(records),
        count=len(records),
        report=report,
        token=token,
    )


def _expired(request: Request) -> HTMLResponse:
    return render(
        request, "imports.html", status_code=410, error="Снимок недоступен. Повторите предпросмотр."
    )


async def _check_preview_form(request: Request) -> None:
    # После перезапуска CSRF формы устаревает раньше проверки одноразового снимка.
    try:
        await require_csrf(request)
    except HTTPException as exc:
        if exc.status_code != 403:
            raise
        raise HTTPException(
            403, "Форма устарела. Повторите предпросмотр в разделе «Импорт»."
        ) from exc


@router.post("/confirm", dependencies=[Depends(_check_preview_form)])
def confirm(request: Request, catalog: CatalogDep, token: Annotated[str, Form()] = "") -> Response:
    snapshots = _snapshots(request)
    session = session_id(request)
    data = snapshots.take(session, token)
    if data is None:
        return _expired(request)
    report = catalog.merge_batch(parse_snapshot(data), "json")
    report_id = snapshots.save(session, report)
    return RedirectResponse(f"/imports?report={report_id}", status_code=303)


@router.post("/cancel", dependencies=[Depends(_check_preview_form)])
def cancel(request: Request, token: Annotated[str, Form()] = "") -> Response:
    if _snapshots(request).take(session_id(request), token) is None:
        return _expired(request)
    return RedirectResponse("/imports", status_code=303)
