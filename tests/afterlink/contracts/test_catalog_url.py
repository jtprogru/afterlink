import pytest

from afterlink.catalog import parse_url


def test_two_urls_one_id():
    assert parse_url("https://habr.com/ru/articles/1/") == (1, "https://habr.com/ru/articles/1/")
    assert parse_url("https://habr.com/en/companies/a_b-4/articles/0001?x=y#z") == (
        1,
        "https://habr.com/en/companies/a_b-4/articles/1/",
    )


@pytest.mark.parametrize(
    "url",
    [
        "https://habr.com/ru/articles/0/",
        "https://habr.com/ru/articles/9223372036854775808/",
        "https://habr.com/ru/articles/١/",
        "https://user@habr.com/ru/articles/1/",
        "https://habr.com:443/ru/articles/1/",
        "https://habr.com.evil/ru/articles/1/",
        "http://habr.com/ru/articles/1/",
        "https://habr.com/ru/companies/../articles/1/",
        "https://habr.com/ru/articles/1//",
        "https://habr.com/ru/articles/1/\n",
    ],
)
def test_invalid_url(url):
    with pytest.raises(ValueError, match="стать"):
        parse_url(url)
