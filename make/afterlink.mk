.PHONY: afterlink-setup afterlink-run
afterlink-setup: ## Установить зависимости и Chromium для тестов
	uv sync --locked --group dev
	uv run --locked python -m playwright install chromium

afterlink-run: ## Запустить веб-приложение на 127.0.0.1
	uv run --locked python -m afterlink

.PHONY: afterlink-worker afterlink-worker-once afterlink-schedule afterlink-db-status afterlink-migrate
.PHONY: afterlink-import-preview afterlink-import afterlink-verify
afterlink-worker: ## Обрабатывать очередь (нужен Pandoc)
	uv run --locked python -m afterlink.worker

afterlink-worker-once: ## Выполнить один шаг обработчика и выйти
	uv run --locked python -m afterlink.worker --once

afterlink-schedule: ## Проверить расписание и поставить очередную партию
	uv run --locked python -m afterlink.scheduler

afterlink-db-status: ## Проверить версию схемы без изменений
	uv run --locked python -m afterlink.adapters.db status

afterlink-migrate: ## Создать БД или обновить схему с резервированием
	uv run --locked python -m afterlink.adapters.db migrate

afterlink-import-preview: ## Проверить перенос старого архива без записи в цель
	uv run --locked python -m afterlink.legacy preview

afterlink-import: ## Перенести архив AFTERLINK_LEGACY_DIR в пустой AFTERLINK_DATA_DIR
	uv run --locked python -m afterlink.legacy import

afterlink-verify: ## Сверить размеры и контрольные суммы файлов архива
	uv run --locked python -m afterlink.verify

AFTERLINK_SOURCES := afterlink tests/afterlink

.PHONY: afterlink-lint afterlink-format-check afterlink-format afterlink-types
afterlink-lint: ## Проверить код Ruff
	uv run --locked python -m ruff check $(AFTERLINK_SOURCES)

afterlink-format-check: ## Проверить форматирование без правок
	uv run --locked python -m ruff format --check $(AFTERLINK_SOURCES)

afterlink-format: ## Отформатировать код приложения и тесты
	uv run --locked python -m ruff format $(AFTERLINK_SOURCES)

afterlink-types: ## Проверить типы в строгом режиме
	uv run --locked python -m mypy --strict afterlink

CASE ?= tests/afterlink
export CASE

.PHONY: afterlink-lock-check afterlink-test afterlink-smoke
afterlink-lock-check: ## Проверить актуальность uv.lock без изменений
	uv lock --check

afterlink-test: ## Запустить тесты приложения (CASE=путь::тест)
	uv run --locked python -m pytest --junitxml=test-results/tests.xml -- "$${CASE:?Укажите тест}"

afterlink-smoke: ## Проверить запуск и остановку сервера
	uv run --locked python -m pytest --junitxml=test-results/smoke.xml tests/afterlink/smoke

.PHONY: afterlink-e2e afterlink-check
afterlink-e2e: ## Проверить интерфейс в Chromium
	uv run --locked python -m pytest --junitxml=test-results/e2e.xml tests/afterlink/e2e

afterlink-check: ## Последовательно выполнить все проверки
	$(MAKE) afterlink-lock-check
	$(MAKE) afterlink-lint
	$(MAKE) afterlink-format-check
	$(MAKE) afterlink-types
	$(MAKE) afterlink-test CASE=tests/afterlink
	$(MAKE) afterlink-smoke
	$(MAKE) afterlink-e2e
