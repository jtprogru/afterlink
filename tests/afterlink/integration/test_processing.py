import httpx
import pytest

from afterlink import processing
from afterlink.ports import Record


def test_p01a_pandoc_required(tmp_path, monkeypatch):
    monkeypatch.setenv("PATH", str(tmp_path))
    with pytest.raises(processing.ConverterUnavailable, match="Pandoc"):
        processing.check_pandoc()


URL = "https://habr.com/ru/articles/42/"
PAGE = """<link rel="canonical" href="https://habr.com/ru/articles/42/">
<nav>Меню</nav><article><h1>Проверка</h1>
<a class="tm-user-info__username">Автор</a><time datetime="2026-03-01"></time>
<a class="tm-hubs-list__link">Python</a>
<div id="post-content-body"><pre><code class="language-python">print(42)</code></pre>
<a href="/ru/users/x/">Профиль</a><img src="//images.test/a.png">
<table><tr><th>Тема</th></tr><tr><td>Пост</td></tr></table>
<aside>Реклама</aside></div><div>Комментарии</div></article>""".encode()


def test_p02_body_and_metadata():
    details, fragment = processing.extract(Record(42, URL), PAGE)
    text = processing.convert(fragment).decode()
    assert details == Record(42, URL, "Проверка", "Автор", "2026-03-01", ("Python",))
    for value in (
        "# Проверка",
        URL,
        "```",
        "print(42)",
        "| Тема",
        "| Пост",
        "[Профиль](https://habr.com/ru/users/x/)",
        "https://images.test/a.png",
    ):
        assert value in text
    assert not any(word in text for word in ("Меню", "Реклама", "Комментарии"))


def test_publication_labels_and_invalid_optional_data():
    fields = """<div class="tm-article-labels">
      <div class="publication-label"> Кейс </div><div class="publication-label">Кейс</div>
      <div class="publication-label"><a>Из песочницы</a></div>
      <div class="publication-label"> </div></div>
      <span class="tm-article-complexity__label"> </span>
      <script type="application/ld+json">invalid</script>
      <script type="application/ld+json">{"@type":"Article","dateModified":"bad"}</script>"""
    details, _ = processing.extract(Record(42, URL), fields.encode() + PAGE)
    assert details.labels == ("Кейс", "Из песочницы")
    assert details.complexity is None and details.modified_at is None


def test_current_hub_markup():
    hubs = b'<a class="tm-publication-hub__link"><span>Python</span>'
    hubs += b'<span class="tm-article-snippet__profiled-hub"> * </span></a>'
    raw = PAGE.replace(b'<a class="tm-hubs-list__link">Python</a>', hubs)
    details, _ = processing.extract(Record(42, URL), raw)
    assert details.hubs == ("Python",)


def test_p02_company_article():
    url = "https://habr.com/en/companies/acme/articles/42/"
    raw = b"""<article data-article-id="42"><h1>B</h1><div class="tm-article-body">
      <p>Body</p><pre>sample</pre><a href="link">link</a>
      <div class="tm-comments">noise</div></div></article>"""
    _, body = processing.extract(Record(42, url), raw)
    text = processing.convert(body).decode()
    assert "# B" in text and "sample" in text and "Body" in text
    assert url + "link" in text and "noise" not in text


def test_p03_check_page_id():
    with pytest.raises(processing.ProcessingError, match="ID"):
        processing.extract(Record(42, URL), PAGE.replace(b"42/", b"99/"))


def test_p03_stub():
    stub = b"""<article data-article-id="42"><h1>Login</h1>
        <div id="post-content-body"><form>Only login</form></div></article>"""
    with pytest.raises(processing.ProcessingError, match="текст"):
        processing.extract(Record(42, URL), stub)


@pytest.mark.parametrize(
    "address",
    [
        "https://evil.test/ru/articles/42/",
        "/ru/articles/99/",
        "https://habr.com:443/ru/articles/42/",
    ],
)
def test_p03_redirect(address):
    seen = []

    def reply(request):
        seen.append(str(request.url))
        if len(seen) == 1:
            return httpx.Response(302, headers={"location": address})
        return httpx.Response(200, headers={"content-type": "text/html"}, content=PAGE)

    with httpx.Client(transport=httpx.MockTransport(reply)) as client:
        with pytest.raises(processing.ProcessingError, match="переход"):
            processing.fetch(Record(42, URL), client, lambda first: None)
    assert seen == [URL]


@pytest.mark.parametrize("status", (401, 403, 404, 410, 451))
def test_p03_unavailable(status):
    with httpx.Client(transport=httpx.MockTransport(lambda req: httpx.Response(status))) as client:
        with pytest.raises(processing.UnavailableError, match=f"HTTP {status}"):
            processing.fetch(Record(42, URL), client, lambda first: None)


@pytest.mark.parametrize("status", (204, 400, 405))
def test_p03_unexpected_status(status):
    with httpx.Client(transport=httpx.MockTransport(lambda req: httpx.Response(status))) as client:
        with pytest.raises(processing.ProcessingError, match=f"HTTP {status}") as result:
            processing.fetch(Record(42, URL), client, lambda first: None)
    assert result.type is processing.ProcessingError


def test_p03_mime():
    with httpx.Client(
        transport=httpx.MockTransport(lambda req: httpx.Response(200, text="oops"))
    ) as client:
        with pytest.raises(processing.ProcessingError, match="HTML"):
            processing.fetch(Record(42, URL), client, lambda first: None)


def test_p03_size():
    def too_large(req):
        yield b"x" * (8 * 1024 * 1024)
        yield b"!"
        pytest.fail("Дальнейшее чтение ответа")

    with httpx.Client(
        transport=httpx.MockTransport(
            lambda req: httpx.Response(
                200, content=too_large(req), headers={"content-type": "text/html"}
            )
        )
    ) as client:
        with pytest.raises(processing.ProcessingError, match="размер"):
            processing.fetch(Record(42, URL), client, lambda first: None)


def test_p04_rate_limit():
    with httpx.Client(
        transport=httpx.MockTransport(
            lambda req: httpx.Response(429, headers={"Retry-After": "60"})
        )
    ) as client:
        with pytest.raises(processing.TemporaryError, match="429") as result:
            processing.fetch(Record(42, URL), client, lambda first: None)
    assert result.value.retry_after == "60"
    assert result.value.pause_all


@pytest.mark.parametrize("status", (408, 503, None))
def test_p04_transient(status):
    def respond(request):
        if status is None:
            raise httpx.ReadTimeout("timeout")
        return httpx.Response(status)

    with httpx.Client(transport=httpx.MockTransport(respond)) as client:
        with pytest.raises(processing.TemporaryError) as result:
            processing.fetch(Record(42, URL), client, lambda first: None)
    assert not result.value.pause_all


def test_p06_conversion_failure(tmp_path, monkeypatch):
    binary = tmp_path / "pandoc"
    binary.write_text("#!/bin/sh\nexit 9\n")
    binary.chmod(0o700)
    monkeypatch.setenv("PATH", str(tmp_path))
    with pytest.raises(processing.ProcessingError, match="Pandoc"):
        processing.convert("<p>input</p>")


def test_p03_links_do_not_break_conversion():
    raw = PAGE.replace(b"/ru/users/x/", b"http://[").replace(
        b"//images.test/a.png", b"javascript:alert(1)"
    )
    _, body = processing.extract(Record(42, URL), raw)
    assert "javascript:" not in body and "http://[" not in body


def test_p03_timeout_for_slow_stream(monkeypatch):
    now = 0.0
    monkeypatch.setattr(processing, "monotonic", lambda: now)

    def trickle():
        nonlocal now
        for _ in range(3):
            now += 11
            yield b"x"

    def reply(request):
        return httpx.Response(200, headers={"content-type": "text/html"}, content=trickle())

    with httpx.Client(transport=httpx.MockTransport(reply)) as client:
        with pytest.raises(processing.TemporaryError, match="Таймаут"):
            processing.fetch(Record(42, URL), client, lambda first: None)
