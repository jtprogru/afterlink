import hashlib
import time
from typing import Annotated, Literal
from zoneinfo import available_timezones

from fastapi import APIRouter, Depends, Form, HTTPException, Request
from fastapi.responses import HTMLResponse, RedirectResponse

from .adapters.batches import Batches, Schedule
from .ports import JobStore
from .web import data_dir, get_jobs, render, require_csrf

router = APIRouter(prefix="/processing")
TIME_ZONES = sorted(available_timezones())


def get_batches(request: Request) -> Batches:
    return Batches(data_dir(request))


type BatchDep = Annotated[Batches, Depends(get_batches)]


def _limit(value: str) -> int | None:
    if not value:
        return None
    if not value.isascii() or not value.isdecimal() or len(value) > 19 or not int(value):
        raise HTTPException(422, "Укажите положительное число статей или оставьте поле пустым")
    return int(value)


@router.get("")
def processing(
    request: Request,
    batches: BatchDep,
    jobs: Annotated[JobStore, Depends(get_jobs)],
    limit: str = "",
    period: int | None = None,
    zone: str = "UTC",
    cap: int = 10,
) -> HTMLResponse:
    running, next_retry = batches.activity()
    schedule = batches.schedule()
    now = time.time()
    plan = Schedule.plan(period, zone, cap, now) if period is not None and not schedule else None
    runs = batches.runs()
    history = batches.history()
    response = render(
        request,
        "processing.html",
        limit=limit,
        preview=batches.preview(_limit(limit)),
        counts=jobs.summary(),
        archive_bytes=jobs.archive_bytes(),
        last_seen=jobs.last_seen(),
        running=running,
        next_retry=next_retry,
        request_after=jobs.request_after(),
        now=now,
        schedule=schedule,
        zones=TIME_ZONES,
        plan=plan,
        runs=runs,
        history=history,
        timer_batches={batch.id: batch for batch in history if batch.kind == "timer"},
    )
    # Large batch histories can be several MiB even when nothing has changed.
    etag = '"' + hashlib.sha256(response.body).hexdigest() + '"'
    if request.headers.get("if-none-match") == etag:
        return HTMLResponse(status_code=304, headers={"ETag": etag})
    response.headers["ETag"] = etag
    return response


@router.post("/batches", dependencies=[Depends(require_csrf)])
def start(
    batches: BatchDep,
    limit: Annotated[str, Form()] = "",
    mode: Annotated[Literal["waiting", "retry"], Form()] = "waiting",
    expected: Annotated[str | None, Form()] = None,
    retry: Annotated[list[int] | None, Form()] = None,
) -> RedirectResponse:
    if mode == "retry" and not retry:
        raise HTTPException(422, "Выберите статьи для повтора")
    batches.start(_limit(limit), retry=tuple(retry) if retry else None, expected=expected)
    return RedirectResponse("/processing", status_code=303)


@router.post("/batches/{batch_id}/{action}", dependencies=[Depends(require_csrf)])
def control(batches: BatchDep, batch_id: int, action: str) -> RedirectResponse:
    if not 0 < batch_id < 2**63:
        raise HTTPException(404, "Партия не найдена")
    batches.control(batch_id, action)
    return RedirectResponse("/processing", status_code=303)


@router.post("/schedule", dependencies=[Depends(require_csrf)])
def enable(
    batches: BatchDep,
    period: Annotated[int, Form()],
    zone: Annotated[str, Form()],
    cap: Annotated[int, Form()],
) -> RedirectResponse:
    batches.enable(period, zone, cap, time.time())
    return RedirectResponse("/processing", status_code=303)


@router.post("/schedule/disable", dependencies=[Depends(require_csrf)])
def disable(batches: BatchDep) -> RedirectResponse:
    batches.disable()
    return RedirectResponse("/processing", status_code=303)
