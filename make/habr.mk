HABR_PORT ?= 8000
HABR_DATA_DIR ?= data/habr_web
HABR_LEGACY_DIR ?= data/habr_bookmarks
export HABR_PORT HABR_DATA_DIR HABR_LEGACY_DIR

.PHONY: habr-setup habr-run
habr-setup: ## Установить зависимости и Chromium для тестов
	uv sync --locked --group dev
	uv run --locked python -m playwright install chromium

habr-run: ## Запустить веб-приложение на 127.0.0.1
	uv run --locked python -m afterlink

.PHONY: habr-worker habr-worker-once habr-schedule habr-db-status habr-migrate
.PHONY: habr-import-preview habr-import habr-verify
habr-worker: ## Обрабатывать очередь (нужен Pandoc)
	uv run --locked python -m afterlink.worker

habr-worker-once: ## Выполнить один шаг обработчика и выйти
	uv run --locked python -m afterlink.worker --once

habr-schedule: ## Проверить расписание и поставить очередную партию
	uv run --locked python -m afterlink.scheduler

habr-db-status: ## Проверить версию схемы без изменений
	uv run --locked python -m afterlink.adapters.db status

habr-migrate: ## Создать БД или обновить схему с резервированием
	uv run --locked python -m afterlink.adapters.db migrate

habr-import-preview: ## Проверить перенос старого архива без записи в цель
	uv run --locked python -m afterlink.legacy preview

habr-import: ## Перенести архив HABR_LEGACY_DIR в пустой HABR_DATA_DIR
	uv run --locked python -m afterlink.legacy import

habr-verify: ## Сверить размеры и контрольные суммы файлов архива
	uv run --locked python -m afterlink.verify

HABR_SOURCES := afterlink tests/afterlink

.PHONY: habr-lint habr-format-check habr-format habr-types
habr-lint: ## Проверить код Ruff
	uv run --locked python -m ruff check $(HABR_SOURCES)

habr-format-check: ## Проверить форматирование без правок
	uv run --locked python -m ruff format --check $(HABR_SOURCES)

habr-format: ## Отформатировать код приложения и тесты
	uv run --locked python -m ruff format $(HABR_SOURCES)

habr-types: ## Проверить типы в строгом режиме
	uv run --locked python -m mypy --strict afterlink

CASE ?= tests/afterlink
export CASE

.PHONY: habr-lock-check habr-test habr-smoke
habr-lock-check: ## Проверить актуальность uv.lock без изменений
	uv lock --check

habr-test: ## Запустить тесты приложения (CASE=путь::тест)
	uv run --locked python -m pytest --junitxml=test-results/tests.xml -- "$${CASE:?Укажите тест}"

habr-smoke: ## Проверить запуск и остановку сервера
	uv run --locked python -m pytest --junitxml=test-results/smoke.xml tests/afterlink/smoke

.PHONY: habr-e2e habr-check
habr-e2e: ## Проверить интерфейс в Chromium
	uv run --locked python -m pytest --junitxml=test-results/e2e.xml tests/afterlink/e2e

habr-check: ## Последовательно выполнить все проверки
	$(MAKE) habr-lock-check
	$(MAKE) habr-lint
	$(MAKE) habr-format-check
	$(MAKE) habr-types
	$(MAKE) habr-test CASE=tests/afterlink
	$(MAKE) habr-smoke
	$(MAKE) habr-e2e
