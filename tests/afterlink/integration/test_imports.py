import json
from concurrent.futures import ThreadPoolExecutor

import pytest
from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from afterlink.adapters import db, snapshots
from afterlink.app import create_app
from afterlink.imports import parse_snapshot
from afterlink.ports import Record


def row(i=1, **fields):
    return {
        "id": str(i),
        "url": f"https://habr.com/ru/articles/{i}/",
        "title": f"Название №{i}",
        "author": "Автор",
        "publishedAt": "2026-02-13T21:01:47Z",
        "hubs": [],
        "page": 1,
        **fields,
    }


def dump(*rows):
    return json.dumps(rows, ensure_ascii=False).encode()


def test_c05_bom_empty_hubs_and_duplicates():
    entry = row(id="001", url="https://habr.com/ru/articles/1?x=y")
    expected = Record(
        1, "https://habr.com/ru/articles/1/", "Название №1", "Автор", "2026-02-13T21:01:47Z", (), 1
    )
    assert parse_snapshot(b"\xef\xbb\xbf" + dump(entry, entry)) == [expected, expected]


@pytest.mark.parametrize(
    ("data", "message"),
    [
        (b"[\n !]", "строка 2, столбец 2"),
        (b"\xff", "UTF-8"),
        (b"[]", "непустой массив"),
        (b"{}", "непустой массив"),
        (b" " * (5 * 1024 * 1024) + b"[]", "5 МиБ"),
        (dump(*[{}] * 10001), "10000"),
        (b"[" * 2000, "JSON"),
        (b"[NaN]", "JSON"),
        (b"[" + b"3" * 5000 + b"]", "JSON"),
    ],
    ids=["syntax", "encoding", "empty", "object", "size", "count", "deep", "nan", "integer"],
)
def test_c05_file_errors(data, message):
    with pytest.raises(ValueError, match=message):
        parse_snapshot(data)


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("id", 1),
        ("id", "2"),
        ("id", "+1"),
        ("id", "١"),
        ("url", False),
        ("url", "https://example.org/ru/articles/1/"),
        ("title", None),
        ("title", "\t "),
        ("title", "\ud800"),
        ("author", 0),
        ("publishedAt", []),
        ("publishedAt", "2026-02-29"),
        ("hubs", "abc"),
        ("hubs", ["ok", 1]),
        ("hubs", ["\ud800"]),
        ("page", True),
        ("page", 2**63),
        ("page", 1.0),
    ],
)
def test_c05_last_field(field, value):
    data = json.dumps([row(2), row(**{field: value})]).encode()
    with pytest.raises(ValueError, match=f"Строка 2.*{field}"):
        parse_snapshot(data)


@pytest.mark.parametrize("bad", [{}, None])
def test_c05_missing_or_not_object(bad):
    with pytest.raises(ValueError, match="Строка 2"):
        parse_snapshot(dump(row(), bad))


def test_c04_session_and_single_use():
    cache = snapshots.Snapshots()
    token = cache.save("owner", b"snapshot")
    assert cache.take("other", token) is None
    assert cache.take("owner", token) == b"snapshot"
    assert cache.take("owner", token) is None


def test_c04_time_bound(monkeypatch):
    cache = snapshots.Snapshots()
    now = 0
    monkeypatch.setattr(snapshots, "monotonic", lambda: now)
    token = cache.save("owner", b"snapshot")
    now = 600
    assert cache.take("owner", token) is None


def test_c04_capacity():
    cache = snapshots.Snapshots()
    tokens = [cache.save("owner", b"snapshot") for _ in range(9)]
    assert cache.take("owner", tokens[0]) is None
    assert cache.take("owner", tokens[1]) == b"snapshot"


@pytest.fixture
def client(tmp_path):
    app = create_app(tmp_path)
    with TestClient(app, follow_redirects=False) as client:
        yield client


def html(response):
    return BeautifulSoup(response.text, "html.parser")


def test_c04_import_forms(client):
    response = client.get("/imports")
    assert response.status_code == 200
    forms = html(response).select('form[action="/imports/preview"][method=post]')
    assert len(forms) == 2
    assert all(f.select_one("input[name=csrf]")["value"] for f in forms)
    assert forms[0].select_one("input[type=file][name=file]")
    assert forms[1].select_one('[name=source][value="source.json"]')


def csrf(client):
    return html(client.get("/imports")).select_one("[name=csrf]")["value"]


def upload(client, data):
    return client.post(
        "/imports/preview", data={"csrf": csrf(client)}, files={"file": ("snapshot.json", data)}
    )


@pytest.mark.parametrize("local", [False, True])
def test_c04_preview(client, tmp_path, local):
    data = dump(*(row(i) for i in range(1, 12)))
    if local:
        (tmp_path / "source.json").write_bytes(data)
        response = client.post(
            "/imports/preview", data={"csrf": csrf(client), "source": "source.json"}
        )
    else:
        response = upload(client, data)
    assert response.status_code == 200
    page = html(response)
    rows = page.select("tbody tr")
    assert len(rows) == 10
    assert [r.select("td")[0].text for r in rows] == list(map(str, range(1, 11)))
    assert "Всего строк: 11" in page.text
    assert "Добавлено: 11" in page.text
    assert page.select_one('form[action="/imports/confirm"] [name=token]')["value"]
    assert "пока нет статей" in client.get("/catalog").text


@pytest.mark.parametrize(
    "bad_source", ["../source.json", "db.sqlite3", None, "symlink", "missing", "both"]
)
def test_c09_local_only(client, tmp_path, bad_source):
    path = tmp_path / "source.json"
    if bad_source == "symlink":
        target = tmp_path / "elsewhere.json"
        target.write_bytes(dump(row()))
        path.symlink_to(target)
    elif bad_source != "missing":
        path.write_bytes(dump(row()))
    source = "source.json" if bad_source in ("symlink", "missing", "both") else bad_source
    response = client.post(
        "/imports/preview",
        data={"csrf": csrf(client), "source": source},
        files={"file": ("a.json", dump(row()))} if bad_source == "both" else None,
    )
    assert response.status_code == 422
    assert html(response).select_one("[role=alert]")
    assert "пока нет статей" in client.get("/catalog").text


@pytest.mark.parametrize(
    "bad,reason",
    [
        (dump(row(), row(2, title=" ")), "Строка 2, title"),
        (b"[\n!]", "строка 2, столбец 1"),
        (b" " * (5 * 1024 * 1024 + 1), "5 МиБ"),
    ],
    ids=["last", "syntax", "size"],
)
def test_c05_bad_upload(client, bad, reason):
    response = upload(client, bad)
    assert response.status_code == 422
    assert reason in html(response).select_one("[role=alert]").text
    assert not html(response).select_one("[name=token]")
    assert "пока нет статей" in client.get("/catalog").text


def confirmation(preview):
    return {
        f["name"]: f["value"] for f in html(preview).select('form[action="/imports/confirm"] input')
    }


def test_c07_confirm_snapshot_and_recheck(client, tmp_path):
    source = tmp_path / "source.json"
    source.write_bytes(dump(row(), row(2)))
    preview = client.post("/imports/preview", data={"csrf": csrf(client), "source": "source.json"})
    assert "Добавлено: 2" in preview.text
    fields = confirmation(preview)
    source.write_bytes(dump(row(3)))
    other = client.post("/articles", data={"csrf": csrf(client), "url": row(2)["url"]})
    assert other.status_code == 303
    response = client.post("/imports/confirm", data=fields)
    assert response.status_code == 303
    location = response.headers["location"]
    for _ in range(2):
        report = client.get(location)
        assert "Итоги импорта" in report.text
        assert "Добавлено: 1" in report.text
        assert "Дополнено: 1" in report.text
    replay = client.post("/imports/confirm", data=fields)
    assert replay.status_code == 410
    assert "предпросмотр" in replay.text
    assert "Название №1" in client.get("/articles/1").text
    assert "Вручную" in client.get("/articles/2").text
    assert client.get("/articles/3").status_code == 404


def test_c06_conflicts_and_duplicates(client):
    client.post("/articles", data={"csrf": csrf(client), "url": row()["url"]})
    data = dump(row(), row(2), row(2, author="Другой"))
    initial = upload(client, data)
    assert "Повторные строки: 3" in initial.text
    first = client.post("/imports/confirm", data=confirmation(initial), follow_redirects=True)
    for page in [initial, first]:
        for count in ["Добавлено: 1", "Дополнено: 1", "Без изменений: 0", "Повторов: 1"]:
            assert count in page.text
        assert "Строка 3" in page.text and "author" in page.text
    repeat = upload(client, data)
    second = client.post("/imports/confirm", data=confirmation(repeat), follow_redirects=True)
    assert "Добавлено: 0" in second.text and "Без изменений: 2" in second.text
    changed = upload(client, dump(row(title="Другое")))
    result = client.post("/imports/confirm", data=confirmation(changed), follow_redirects=True)
    assert "Строка 1" in result.text and "title" in result.text
    assert "Название №1" in client.get("/articles/1").text
    assert "Автор" in client.get("/articles/2").text
    assert len(html(client.get("/catalog")).select("tbody tr")) == 2


def test_c04_cancel(client):
    preview = upload(client, dump(row()))
    fields = confirmation(preview)
    assert client.post("/imports/cancel", data=fields).status_code == 303
    assert client.post("/imports/confirm", data=fields).status_code == 410
    assert "пока нет статей" in client.get("/catalog").text


def test_c09_post_protection_and_escaping(client):
    payload = "<script>alert(1)</script>"
    data = dump(row(title=payload))
    assert client.post("/imports/preview", files={"file": ("a.json", data)}).status_code == 403
    assert (
        client.post(
            "/imports/preview",
            headers={"Host": "elsewhere.test"},
            data={"csrf": csrf(client)},
            files={"file": ("a.json", data)},
        ).status_code
        == 400
    )
    preview = upload(client, data)
    assert payload in html(preview).text
    assert not html(preview).find("script")
    fields = confirmation(preview)
    for path in ["/imports/cancel", "/imports/confirm"]:
        assert client.post(path, data={"token": fields["token"]}).status_code == 403
    assert "пока нет статей" in client.get("/catalog").text
    assert client.post("/imports/confirm", data=fields).status_code == 303
    for path in ["/catalog", "/articles/1"]:
        page = html(client.get(path))
        assert payload in page.text
        scripts = page.find_all("script")
        assert len(scripts) == 1 and scripts[0]["src"] == "/static/live.js"
        assert not scripts[0].text


def test_c04_restart(client, tmp_path):
    fields = confirmation(upload(client, dump(row())))
    old = client.cookies["afterlink_session"]
    with TestClient(create_app(tmp_path), cookies={"habr_session": old}) as restarted:
        refused = restarted.post("/imports/confirm", data=fields)
        assert refused.status_code == 403
        assert "предпросмотр" in refused.text
        assert restarted.cookies["afterlink_session"] != old
        cookie = refused.headers["set-cookie"].lower()
        assert "httponly" in cookie and "samesite=strict" in cookie
        fields["csrf"] = csrf(restarted)
        assert restarted.post("/imports/confirm", data=fields).status_code == 410
        assert "пока нет статей" in restarted.get("/catalog").text
        fresh = confirmation(upload(restarted, dump(row())))
        assert restarted.post("/imports/confirm", data=fresh).status_code == 200
        assert restarted.app.state.catalog.get(1).record.url == row()["url"]


def test_c07_concurrent_confirm(client):
    fields = confirmation(upload(client, dump(row())))
    with ThreadPoolExecutor(max_workers=2) as pool:
        requests = [pool.submit(client.post, "/imports/confirm", data=fields) for _ in range(2)]
    assert sorted(result.result().status_code for result in requests) == [303, 410]
    assert len(html(client.get("/catalog")).select("tbody tr")) == 1


def test_c07_failed_transaction(client, tmp_path):
    client.post("/articles", data={"csrf": csrf(client), "url": row(1)["url"]})
    fields = confirmation(upload(client, dump(row(), row(2), row(3))))
    with db.connect(tmp_path, write=True) as conn:
        conn.execute("""CREATE TRIGGER refuse BEFORE INSERT ON articles WHEN NEW.id=3
                      BEGIN SELECT RAISE(ABORT,'stop'); END""")
    assert client.post("/imports/confirm", data=fields).status_code == 409
    assert "Статья №1" in client.get("/articles/1").text
    assert len(html(client.get("/catalog")).select("tbody tr")) == 1


def test_c07_busy(client, tmp_path):
    fields = confirmation(upload(client, dump(row())))
    with db.connect(tmp_path, write=True):
        busy = client.post("/imports/confirm", data=fields)
    assert busy.status_code == 503
    assert "занята" in busy.text
    assert "пока нет статей" in client.get("/catalog").text


def test_c04_other_session_and_expiry(client, monkeypatch):
    now = 0
    monkeypatch.setattr(snapshots, "monotonic", lambda: now)
    fields = confirmation(upload(client, dump(row())))
    with TestClient(client.app, follow_redirects=False) as foreign:
        for path in ["/imports/cancel", "/imports/confirm"]:
            result = foreign.post(path, data=dict(fields, csrf=csrf(foreign)))
            assert result.status_code == 410
        assert "пока нет статей" in client.get("/catalog").text
        report = client.post("/imports/confirm", data=fields).headers["location"]
        assert foreign.get(report).status_code == 410
    another = confirmation(upload(client, dump(row(2))))
    now = 600
    assert client.post("/imports/confirm", data=another).status_code == 410
    assert client.get(report).status_code == 410
    assert client.get("/articles/2").status_code == 404


def test_c06_json_before_manual(client):
    preview = upload(client, dump(row(), row(2), row(2)))
    assert client.post("/imports/confirm", data=confirmation(preview)).status_code == 303
    repeated = client.post(
        "/articles", data={"csrf": csrf(client), "url": row(1)["url"]}, follow_redirects=True
    )
    assert "Уже в библиотеке" in repeated.text
    assert "JSON" in repeated.text and "Название №1" in repeated.text
    assert len(html(client.get("/catalog")).select("tbody tr")) == 2
