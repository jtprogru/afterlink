from bs4 import BeautifulSoup
from fastapi.testclient import TestClient

from habr_web.app import create_app
from habr_web.ports import Record


def test_overview_and_catalog(tmp_path):
    with TestClient(create_app(tmp_path)) as client:
        client.app.state.catalog.merge_batch(
            [Record(i, f"https://habr.com/ru/articles/{i}/") for i in range(1, 27)], "json"
        )
        home = client.get("/")
        assert home.status_code == 200 and "Обзор" in home.text
        assert not BeautifulSoup(home.text, "html.parser").select("table, .pager, #collection")
        for path, count in [("/catalog", 25), ("/catalog?page=2", 1)]:
            response = client.get(path)
            assert response.status_code == 200 and "Каталог" in response.text
            assert len(BeautifulSoup(response.text, "html.parser").select("tbody tr")) == count
