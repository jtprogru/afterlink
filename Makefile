.DEFAULT_GOAL := help

BIN := $(CURDIR)/dist/afterlink
VERSION := $(shell git describe --always --dirty --abbrev=12 2>/dev/null || echo dev)

.PHONY: setup build run test smoke e2e check
setup: ui-setup ## Подготовить модули Go, Vue и Chromium при доступной сети
	go mod download
	go mod tidy -diff
	npm --prefix tests/e2e ci
	cd tests/e2e && ./node_modules/.bin/playwright install chromium

build: ## Собрать автономный dist/afterlink
	mkdir -p dist
	CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -ldflags '-X main.version=$(VERSION)' -o "$(BIN)" ./cmd/afterlink

run: export DATA_DIR := $(CURDIR)/.afterlink-local
run: export PORT := 8000
run: WORKER := 0
run: build ## Запустить локально (PORT=8000, WORKER=1 для обработки очереди)
	@if [ ! -e "$$DATA_DIR" ]; then "$(BIN)" init --data-dir "$$DATA_DIR"; fi
	exec "$(BIN)" serve --data-dir "$$DATA_DIR" --port "$$PORT" $(if $(filter 1,$(WORKER)),--worker)

test: ## Запустить тесты Go, в том числе с детектором гонок
	go test -count=1 ./...
	go test -race -count=1 ./...
	go test -race -count=1 -tags=slice -run '^(TestCommands|TestSyntheticDelivery|TestExportFeedIntegrity|TestIntake|TestFeedStand|TestNewInstalled)$$' ./tests/storage/direct ./internal/postgres ./internal/web
	go test -race -count=1 -tags=pgapp ./cmd/afterlink
	go test -race -count=1 -tags=pgapp internal/store/busy_pgapp.go internal/store/busy_pgapp_test.go
	@deps=$$(CGO_ENABLED=0 go list -deps -tags=pgapp ./cmd/afterlink ./cmd/afterlink-backup) || exit 1; \
	if printf '%s\n' "$$deps" | grep -qi sqlite; then echo 'SQLite в зависимостях pgapp' >&2; exit 1; fi

smoke: build ## Проверить отдельный процесс без инструментов разработки
	AFTERLINK_BIN="$(BIN)" go test -tags=smoke -count=1 ./tests/smoke

e2e: build ## Проверить интерфейс в Chromium
	AFTERLINK_BIN="$(BIN)" npm --prefix tests/e2e test

.PHONY: ui-setup ui-check ui-build ui-contract ui-demo-build ui-demo ui-e2e
ui-setup: ## Установить зависимости отдельного интерфейса
	npm --prefix frontend ci --no-audit --no-fund

ui-check: ## Проверить типы компонентов Vue
	npm --prefix frontend run check

ui-build: ## Собрать статику Nginx в frontend/dist
	npm --prefix frontend run build

ui-contract: ## Проверить браузерный API и защиту обоих контрактов
	go test -count=1 -run '^(TestUI|TestArticlesAPI|TestAddArticlesAPI)' ./internal/web
	go test -count=1 -tags=uiapi -run '^TestUIOnly' ./internal/web
	go test -tags=pgapp,uiapi ./cmd/afterlink
	@test -z "$$(go list -tags=pgapp,uiapi -f '{{join .EmbedFiles " "}}' ./internal/web)"

ui-demo-build: ui-build
	mkdir -p dist
	go test -c -tags=e2e,uiapi -o dist/ui-demo ./tests/e2e

ui-demo: ui-demo-build ## Показать Vue на временной библиотеке без обращений к издателям
	node frontend/demo.mjs

ui-e2e: ui-demo-build ## Проверить Vue и Go API на временных данных (Chromium, UI_BROWSER=webkit — WebKit)
	node tests/e2e/spa.mjs

check: ## Полная проверка после setup
	go mod verify
	go mod tidy -diff
	@files=$$(gofmt -l cmd internal tests/integration tests/smoke tests/storage tests/e2e/*.go) && { test -z "$$files" || { echo "$$files"; exit 1; }; }
	go vet -tags='smoke e2e acceptance storage slice pgcorpus' ./...
	go vet -tags=pgapp ./cmd/afterlink ./cmd/afterlink-backup
	CGO_ENABLED=0 go test -count=1 -v -run '^TestFTS5Support$$' ./internal/store
	$(MAKE) test smoke e2e ui-check ui-contract ui-e2e
	git diff --exit-code -- go.mod go.sum tests/e2e/package-lock.json frontend/package-lock.json

# Не передавать реквизиты Compose удалённому демону даже при смене контекста.
ifneq ($(filter docker-% storage-% check-storage,$(filter-out docker-backup-verify docker-backup-verify-legacy storage-backup-verify,$(MAKECMDGOALS))),)
LOCAL_DOCKER := $(or $(DOCKER_HOST),$(shell docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null))
ifeq ($(filter unix:///%,$(LOCAL_DOCKER)),)
$(error Нужен локальный Docker через Unix-сокет)
endif
override export DOCKER_HOST := $(LOCAL_DOCKER)
unexport DOCKER_CONTEXT
endif
# Имя томов переключается только вместе с каталогом реквизитов новой пары.
ifneq ($(filter docker-upgrade-init,$(MAKECMDGOALS)),)
ifneq ($(words $(MAKECMDGOALS)),1)
$(error Запускайте docker-upgrade-init отдельно от других целей)
endif
endif
STAND_DIR := $(HOME)/.config/afterlink/stand-04
override AFTERLINK_VOLUME_PREFIX := $(if $(wildcard $(STAND_DIR)/volumes-v11),afterlink-04-v11,afterlink-04)
export AFTERLINK_VOLUME_PREFIX
COMPOSE := docker compose
APP_CLI := $(COMPOSE) exec -T afterlink afterlink
SQLITE_COMPOSE := $(filter compose.sqlite.yaml,$(firstword $(subst :, ,$(COMPOSE_FILE))))
APP_DIR := $(if $(SQLITE_COMPOSE),--data-dir /library)
STORAGE_IMAGES := $(COMPOSE) config --no-env-resolution --images pg s3

# Пока владелец не подтвердил переход, make docker-up сохраняет встроенный интерфейс.
UI_SERVICE := $(if $(SQLITE_COMPOSE),,$(if $(filter 1,$(SPLIT_UI)),ui))
APP_SERVICES := afterlink $(UI_SERVICE)
APP_CLIENTS := worker $(if $(SQLITE_COMPOSE),,ui) afterlink
ifneq ($(filter docker-%,$(MAKECMDGOALS)),)
override AFTERLINK_API_PORT := $(if $(UI_SERVICE),$(or $(AFTERLINK_API_PORT),18080))
export AFTERLINK_API_PORT
endif

.PHONY: docker-config docker-build docker-init docker-up docker-check docker-logs docker-stop docker-smoke docker-ports
docker-ports:
ifneq ($(UI_SERVICE),)
	@AFTERLINK_PORT="$${AFTERLINK_PORT:-18000}" sh frontend/nginx-start.sh --check-ports
endif

docker-config: docker-ports ## Проверить конфигурацию приложения без вывода секретов
	$(COMPOSE) --profile worker --profile ui config --quiet $(APP_SERVICES) worker

docker-build: docker-ports ## Пересобрать образы приложения без перезапуска (отдельный UI: SPLIT_UI=1)
	$(COMPOSE) --profile ui build $(APP_SERVICES)

ifneq ($(SQLITE_COMPOSE),)
docker-init:
	$(COMPOSE) run --rm --build afterlink init --data-dir /library

.PHONY: docker-import
docker-import: SHELL := /bin/bash
docker-import:
	@set -eo pipefail; dir="$${IMPORT_DIR:?Укажите IMPORT_DIR}"; \
	test -s "$$dir/.afterlink" && test -s "$$dir/afterlink.sqlite3" && test -d "$$dir/objects" || \
		{ echo 'В IMPORT_DIR нет полной библиотеки' >&2; exit 1; }; \
	for suffix in journal wal shm; do \
		test ! -e "$$dir/afterlink.sqlite3-$$suffix" || { echo 'Сначала закройте библиотеку' >&2; exit 1; }; \
	done; \
	COPYFILE_DISABLE=1 tar -C "$$dir" -cf - .afterlink afterlink.sqlite3 objects | \
	$(COMPOSE) run --rm --no-deps -T --entrypoint sh afterlink -ec '\
		cd /library; \
		contents=$$(ls -A); test -z "$$contents" || { echo "Том библиотеки не пуст" >&2; exit 1; }; \
		umask 077; tar -xf -; \
		afterlink verify --data-dir /library; \
		afterlink search rebuild --data-dir /library; \
		afterlink status --data-dir /library'

docker-up:
	$(COMPOSE) up -d --build --force-recreate --wait --wait-timeout 45 afterlink
	$(MAKE) docker-check
	$(if $(filter 1,$(WORKER)),$(MAKE) docker-worker-up)

else
.PHONY: docker-app-up docker-api-up docker-ui-up
docker-init: docker-storage-up docker-build ## Создать библиотеку только в новой пустой паре PostgreSQL и RustFS
	$(COMPOSE) run --rm --no-deps -T afterlink init

docker-up: docker-ports docker-storage-up ## Запустить хранилища, сервер и worker (отдельный UI: SPLIT_UI=1)
	$(MAKE) docker-app-up
	$(MAKE) docker-worker-check

docker-app-up: docker-build
	$(COMPOSE) run --rm --no-deps -T afterlink status
	$(COMPOSE) --profile ui stop $(APP_CLIENTS)
	$(COMPOSE) --profile ui up -d --no-build --pull never --force-recreate --wait --wait-timeout 60 $(APP_SERVICES)
	$(MAKE) docker-worker-start

docker-api-up: docker-ports ## Перезапустить только API без запуска worker (SPLIT_UI=1)
	@test "$(UI_SERVICE)" = ui || { echo 'Укажите SPLIT_UI=1' >&2; exit 1; }
	@worker=$$($(COMPOSE) ps -q worker) || exit 1; test -z "$$worker" || { echo 'Сначала остановите обработчик' >&2; exit 1; }
	$(COMPOSE) up -d --no-deps --build --force-recreate --wait --wait-timeout 60 afterlink

docker-ui-up: docker-ports ## Перезапустить только Nginx и статику (SPLIT_UI=1)
	@test "$(UI_SERVICE)" = ui || { echo 'Укажите SPLIT_UI=1' >&2; exit 1; }
	$(COMPOSE) --profile ui up -d --no-deps --build --force-recreate --wait --wait-timeout 60 ui
endif

.PHONY: docker-pages docker-article-status docker-article-retry
docker-article-retry: ## Повторить одно неудачное задание без снимка (ARTICLE_ID, FAILED_JOB_ID, jq)
docker-article-status: ## Показать последнюю проверку и задание одной статьи (ARTICLE_ID, jq)
docker-check: ## Показать образы и проверить запущенный Afterlink без перезапуска
docker-pages: ## Проверить страницы и ресурсы интерфейса без вывода содержимого библиотеки
docker-check docker-pages docker-reactions-check docker-article-status docker-article-retry:
	@bash ops/docker-check.sh $@

docker-logs: ## Показать последние 100 строк журнала Afterlink
	$(COMPOSE) --profile ui logs --tail 100 afterlink $(if $(SQLITE_COMPOSE),,ui)

.PHONY: docker-backend-logs
docker-backend-logs: SHELL := /bin/bash
docker-backend-logs: ## Показать журналы сервера и обработчика без Nginx (TAIL=100, SINCE=15m, FOLLOW=1)
	@set -e; \
	[[ $${TAIL-100} =~ ^[0-9]+$$ ]] || { echo 'TAIL: нужно целое число от 0' >&2; exit 2; }; \
	[[ -z $$SINCE || $$SINCE =~ ^[0-9]+[smh]$$ ]] || { echo 'SINCE: укажите интервал, например 15m' >&2; exit 2; }; \
	[[ $${FOLLOW-0} =~ ^[01]$$ ]] || { echo 'FOLLOW: укажите 0 или 1' >&2; exit 2; }; \
	args=(--no-color --no-log-prefix --tail "$${TAIL-100}"); \
	if [[ -n $$SINCE ]]; then args+=(--since "$$SINCE"); fi; \
	if [[ $$FOLLOW == 1 ]]; then args+=(--follow); fi; \
	services=(afterlink); \
	if [[ -n "$(SQLITE_COMPOSE)" ]]; then \
		worker=$$($(COMPOSE) --profile worker ps -aq worker); \
		if [[ -n $$worker ]]; then services+=(worker); fi; \
	else services+=(worker); fi; \
	exec $(COMPOSE) --profile worker logs "$${args[@]}" "$${services[@]}"

.PHONY: docker-app-stop
docker-app-stop: ## Остановить клиентов для холодной копии
	$(COMPOSE) --profile worker --profile ui stop $(APP_CLIENTS)

docker-stop: docker-app-stop ## Остановить приложение и хранилища, сохранив тома
ifeq ($(SQLITE_COMPOSE),)
	$(MAKE) docker-storage-stop
endif

.PHONY: docker-rm docker-worker-up docker-worker-check docker-worker-logs docker-worker-stop docker-worker-volume
docker-rm: ## Удалить остановленные контейнеры приложения, сохранив тома
	$(COMPOSE) --profile worker --profile ui rm -f $(APP_CLIENTS)

ifneq ($(SQLITE_COMPOSE),)
docker-worker-up:
	$(COMPOSE) up --no-start --build --no-deps worker
	$(MAKE) docker-worker-volume
	$(COMPOSE) start worker
	$(MAKE) docker-worker-check

docker-worker-volume:
	@set -e; volume() { \
		id=$$($(COMPOSE) --profile worker ps -aq "$$1"); \
		test -n "$$id" || { echo "Нет контейнера $$1 в этом проекте" >&2; return 1; }; \
		docker inspect --format '{{range .Mounts}}{{if and (eq .Destination "/library") (eq .Type "volume")}}{{.Name}}{{end}}{{end}}' "$$id"; \
	}; app=$$(volume afterlink); queue=$$(volume worker); \
	test -n "$$app" && test "$$app" = "$$queue" || { echo 'У сервера и обработчика разные тома /library. Проверьте проект и compose.override.yaml.' >&2; exit 1; }

docker-worker-check: docker-worker-volume
	$(COMPOSE) ps -a worker
	@$(COMPOSE) exec -T worker sh -ec '\
		heartbeat() { report=$$(afterlink status --data-dir /library); echo "$${report##*heartbeat_ms=}" | head -n 1; }; \
		before=$$(heartbeat); i=0; while [ $$i -lt 15 ]; do \
			sleep 1; now=$$(heartbeat); \
			if [ "$$now" -gt "$$before" ]; then echo "Обработчик активен: heartbeat_ms=$$now"; exit 0; fi; \
			i=$$((i+1)); \
		done; echo "Нет нового сигнала обработчика. См. make docker-worker-logs" >&2; exit 1'

else
.PHONY: docker-worker-start
docker-worker-up: docker-worker-start ## Запустить обработчик на том же образе, что и сервер, без пересборки
	$(MAKE) docker-worker-check

docker-worker-start: docker-check
	@$(APP_CLI) status >/dev/null
	$(COMPOSE) up --no-start --no-build --pull never --no-deps worker
	@bash ops/worker-binding.sh
	$(COMPOSE) start worker

docker-worker-check: ## Проверить образ, состояние и три соединения worker с PostgreSQL
	@bash ops/worker-binding.sh
	@set -e; $(COMPOSE) exec -T worker afterlink status >/dev/null; \
	for i in 1 2 3 4 5; do \
		n=$$($(COMPOSE) exec -T pg psql -XAt -U afterlink -d afterlink_test -v ON_ERROR_STOP=1 -c "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename=current_user AND application_name='afterlink-worker'"); \
		if [ "$$n" = 3 ]; then echo 'Worker: сервер и обработчик на одном образе, 3 сеанса PostgreSQL'; exit 0; fi; sleep 1; \
	done; echo 'Не подтверждены сеансы worker. См. make docker-worker-logs' >&2; exit 1
endif

docker-worker-logs: ## Показать последние 100 строк журнала обработчика
	$(COMPOSE) logs --tail 100 worker

docker-worker-stop: ## Остановить только отдельный обработчик, не трогая сервер
	$(COMPOSE) stop worker

.PHONY: docker-pg-smoke docker-backup-rehearse
docker-pg-smoke: ## Проверить образы Compose и обработку на одноразовых PostgreSQL и RustFS
	COMPOSE_FILE=compose.yaml ./tests/storage/slice.sh --compose

docker-backup-rehearse: build-backup build-migrate ## Восстановить доверенный BACKUP_DIR в одноразовую пару и проверить результат
	./tests/storage/slice.sh --recover

.PHONY: docker-upgrade-rehearse docker-backup-verify-legacy docker-backup-upgrade docker-upgrade-init docker-offline-check
docker-upgrade-rehearse: build-backup ## Репетиция перехода 10 → 11 из BACKUP_DIR на одноразовой паре
	./tests/storage/slice.sh --upgrade

docker-backup-verify-legacy: build-backup ## Проверить комплект схемы 10 без подключения к службам
	@dist/afterlink-backup verify-legacy --dir "$${BACKUP_DIR:?Укажите BACKUP_DIR}"

docker-upgrade-init: docker-backup-verify-legacy ## Подготовить новые тома и настройки после остановки схемы 10 (OFFLINE=1)
	./tests/storage/setup.sh --upgrade $(COMPOSE)

docker-backup-upgrade: build-backup ## Перенести проверенную копию 10 в пустую пару схемы 11 (BACKUP_DIR, OFFLINE=1)
	@bash ops/storage.sh upgrade

docker-offline-check: ## Сверить архив и индекс при остановленных клиентах на собранном образе (OFFLINE=1)
	@bash ops/storage.sh check

docker-smoke: docker-pg-smoke ## Проверить Compose на PostgreSQL и прежнюю сборку на SQLite
	./tests/docker/smoke.sh $(COMPOSE)

.PHONY: docker-status docker-work-once docker-schedule-once docker-feeds-poll docker-verify
docker-status: ## Показать состояние библиотеки и очереди в запущенном контейнере
	$(APP_CLI) status $(APP_DIR)

docker-work-once: ## Выполнить одно доступное задание (возможны запросы к сайтам)
	$(APP_CLI) work-once $(APP_DIR)

docker-schedule-once: ## Рассчитать партию по расписанию без выполнения заданий
	$(APP_CLI) schedule-once $(APP_DIR)

docker-feeds-poll: ## Опросить ленты, для которых наступил срок
	$(APP_CLI) feeds poll $(APP_DIR)

docker-verify: ## Сверить архив без удаления (SQLite может отметить повреждения)
	$(APP_CLI) verify $(APP_DIR)

.PHONY: docker-search-status docker-search-rebuild docker-search-update
docker-search-status: ## Проверить поисковый индекс в контейнере
	$(APP_CLI) search status $(APP_DIR)

docker-search-rebuild: ## Пересобрать поисковый индекс в контейнере
	$(APP_CLI) search rebuild $(APP_DIR)

docker-search-update: ## Обновить поисковый индекс в контейнере
	$(APP_CLI) search update $(APP_DIR)

.PHONY: docker-storage-images docker-storage-pull docker-storage-init docker-storage-up docker-storage-ps
.PHONY: docker-storage-resources docker-storage-stop docker-storage-check docker-storage-contract
docker-storage-images: ## Показать закреплённые образы PostgreSQL и RustFS без чтения реквизитов
	@$(STORAGE_IMAGES)

docker-storage-pull: ## Загрузить недостающие образы стенда без запуска служб
	@images=$$( $(STORAGE_IMAGES)) || exit 1; \
	for image in $$images; do \
		docker image inspect "$$image" >/dev/null 2>&1 || docker pull --platform linux/arm64 "$$image" || exit 1; \
	done

docker-storage-init: ## Создать новый постоянный стенд PostgreSQL и RustFS (один раз)
	./tests/storage/setup.sh $(COMPOSE)

docker-storage-up: ## Запустить только подготовленные PostgreSQL и RustFS
	@dir="$$HOME/.config/afterlink/stand-04"; \
	if test -s "$$dir/volumes-v11"; then test "$$AFTERLINK_VOLUME_PREFIX" = afterlink-04-v11; \
	else test ! -e "$$dir-v10" && test "$$AFTERLINK_VOLUME_PREFIX" = afterlink-04; fi || \
	{ echo 'Конфликт настроек и томов. Проверьте stand-04 и volumes-v11.' >&2; exit 1; }
	$(COMPOSE) up -d --wait --wait-timeout 60 --pull never pg s3

.PHONY: docker-storage-inventory
docker-storage-inventory: ## Проверить наличие схемы и объектов без вывода ключей и реквизитов
	@$(COMPOSE) exec -T pg psql -XAt -U afterlink -d afterlink_test -v ON_ERROR_STOP=1 -c "SELECT 'relations='||count(*) FROM pg_class WHERE relnamespace='public'::regnamespace; SELECT 'library_meta='||coalesce(to_regclass('public.library_meta')::text,'absent');"
	@$(COMPOSE) exec -T pg df -Pk /var/lib/postgresql
	@$(COMPOSE) exec -T s3 df -Pk /data
	@bash -eo pipefail -c 'source "$$HOME/.config/afterlink/stand-04/client.env"; printf "user = \"%s:%s\"\n" "$$AWS_ACCESS_KEY_ID" "$$AWS_SECRET_ACCESS_KEY" | curl -qfsS --noproxy "*" --max-time 10 --config - --aws-sigv4 aws:amz:us-east-1:s3 "http://127.0.0.1:19000/afterlink-test?list-type=2&max-keys=1" | grep -Eo "<KeyCount>[0-9]+</KeyCount>"'

docker-storage-ps: ## Показать контейнеры постоянного стенда без перезапуска
	$(COMPOSE) ps -a pg s3

docker-storage-resources: ## Показать контекст и ресурсы стенда, в том числе после сбоя установки
	docker context show
	docker ps -a --filter label=afterlink.stand=04
	docker volume ls --filter label=afterlink.stand=04
	docker network ls --filter label=afterlink.stand=04

docker-storage-stop: ## Остановить только PostgreSQL и RustFS, сохранив тома
	$(COMPOSE) stop pg s3

docker-storage-check: ## Проверить пустую пару до инициализации (с записью)
	@$(MAKE) docker-storage-empty
	./tests/storage/check.sh $(COMPOSE)

docker-storage-contract: ## Проверить перенос без записи и контракт на пустом постоянном стенде
	@$(MAKE) docker-storage-empty
	./tests/storage/contract.sh $(COMPOSE)

.PHONY: docker-storage-empty
docker-storage-empty:
	@report=$$($(MAKE) -s --no-print-directory docker-storage-inventory) && \
	printf '%s\n' "$$report" | grep -qx 'relations=0' && printf '%s\n' "$$report" | grep -qx '<KeyCount>0</KeyCount>' || \
	{ echo 'Проверка с записью разрешена только на пустом стенде.' >&2; exit 1; }

.PHONY: docker-sqlite-copy docker-migrate-dry-run docker-migrate-import docker-audit-init docker-migrate-compare build-migrate
docker-sqlite-copy: build ## Сохранить остановленный том и образы SQLite, проверить восстановление (COPY_DIR, OFFLINE=1)
	@bash ops/sqlite-copy.sh

build-migrate: ## Собрать мигратор с поддержкой старой SQLite
	mkdir -p dist
	CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o dist/afterlink-migrate ./cmd/afterlink-migrate

docker-migrate-dry-run: build-migrate ## Проверить COPY_DIR, пустоту и свободное место перед переносом (OFFLINE=1)
docker-migrate-import: build-migrate ## Перенести COPY_DIR в новую пустую пару (OFFLINE=1)
docker-migrate-compare: build-migrate ## Сверить результат с COPY_DIR без записи (OFFLINE=1)
docker-migrate-dry-run docker-migrate-import docker-migrate-compare:
	@bash ops/storage.sh $(@:docker-migrate-%=%)

.PHONY: docker-enable-reactions docker-enable-deletion docker-reactions-check
docker-reactions-check: ## Проверить фильтр отметок без записи и вывода находок

docker-enable-reactions: ## Добавить оценки находок в существующую библиотеку после резервирования (OFFLINE=1)
	@bash ops/storage.sh enable-reactions

docker-enable-deletion: ## Разрешить удаление статей после резервирования и остановки клиентов (OFFLINE=1)
	@bash ops/storage.sh enable-deletion

docker-audit-init: ## Создать отдельную учётную запись сверки после импорта (однократно, OFFLINE=1)
	@bash ops/storage.sh audit-init

.PHONY: docker-backup-create docker-backup-verify docker-backup-restore
docker-backup-create: build-backup ## Создать холодную копию (новый BACKUP_DIR, OFFLINE=1)
docker-backup-restore: build-backup ## Восстановить BACKUP_DIR в пустую пару (OFFLINE=1)
docker-backup-create docker-backup-restore:
	@bash ops/storage.sh $(@:docker-backup-%=%)

docker-backup-verify: storage-backup-verify ## Проверить BACKUP_DIR без подключения к службам

.PHONY: storage-backup storage-backup-create storage-backup-verify storage-backup-restore build-backup
build-backup: ## Собрать утилиту холодной копии без SQLite
	mkdir -p dist
	CGO_ENABLED=0 go build -mod=readonly -tags=pgapp -trimpath -buildvcs=false -ldflags '-X main.version=$(VERSION)' -o dist/afterlink-backup ./cmd/afterlink-backup

storage-backup-create: build-backup ## Снять холодную копию остановленного тестового стенда (BACKUP_DIR, OFFLINE=1)
	@test "$$OFFLINE" = 1 || { echo 'Остановите запись и укажите OFFLINE=1' >&2; exit 2; }
	@AFTERLINK_INSTALLATION= dist/afterlink-backup create --dir "$$BACKUP_DIR" --offline

storage-backup-verify: build-backup ## Проверить комплект BACKUP_DIR без подключения к службам
	@dist/afterlink-backup verify --dir "$$BACKUP_DIR"

storage-backup-restore: build-backup ## Восстановить BACKUP_DIR в пустую тестовую пару (OFFLINE=1)
	@test "$$OFFLINE" = 1 || { echo 'Нужна новая пустая пара и OFFLINE=1' >&2; exit 2; }
	@AFTERLINK_INSTALLATION= dist/afterlink-backup restore --dir "$$BACKUP_DIR" --offline

storage-backup: ## Снять, проверить и восстановить комплект после переноса 501 статьи
	AFTERLINK_BUILD='$(VERSION)' ./tests/storage/slice.sh --backup

.PHONY: storage-compare storage-migrate storage-search storage-processing storage-app storage-app-web storage-index storage-preview storage-web storage-feeds storage-feeds-web storage-feed-poll storage-feed-load storage-slice storage-failures storage-restore storage-corpus check-storage
storage-compare: ## Сверить копию SQLite с перенесённой библиотекой без записи
	./tests/storage/slice.sh --compare

storage-migrate: ## Репетиция переноса синтетической SQLite в пустые PostgreSQL и RustFS
	./tests/storage/slice.sh --migrate

storage-search: ## Проверить выдачу, пересборку и обслуживание GIN на 5000 статьях
	./tests/storage/slice.sh --search

storage-processing: ## Проверить обработку из карточки, историю, партии и ручной HTML
	./tests/storage/slice.sh --processing

storage-app: ## Проверить сборку pgapp, CLI и обработчик без внешней сети на macOS
	./tests/storage/slice.sh --app

storage-app-web: ## Проверить pgapp в Chromium на временной библиотеке без внешней сети
	./tests/storage/slice.sh --app-web

storage-index: ## Проверить полную пересборку PostgreSQL FTS, отказы и аренды
	./tests/storage/slice.sh --index

storage-preview: ## Запустить просмотр одноразовой библиотеки до Ctrl-C
	./tests/storage/slice.sh --preview

storage-web: ## Проверить просмотр одноразовой библиотеки в Chromium
	./tests/storage/slice.sh --web

storage-feeds: ## Открыть одноразовые подписки с имитацией RSS и Atom до Ctrl-C
	./tests/storage/slice.sh --feeds

storage-feeds-web: ## Проверить управление подписками в Chromium без внешней сети
	./tests/storage/slice.sh --feeds-web

storage-feed-poll: ## Проверить одновременные опросы, добавление ссылок и повторы после перезапуска
	./tests/storage/slice.sh --feed-poll

storage-feed-load: ## Проверить рост истории подписок и планы SQL на одноразовых данных
	./tests/storage/slice.sh --feed-load

storage-slice: ## Проверить публикацию на одноразовых PostgreSQL и RustFS
	./tests/storage/slice.sh

storage-failures: ## Проверить остановку и перезапуск одноразовых служб
	./tests/storage/slice.sh --failures

storage-restore: ## Восстановить холодную копию на одноразовом стенде
	./tests/storage/slice.sh --restore

storage-corpus: ## Проверить поисковый корпус на одноразовом PostgreSQL
	./tests/storage/corpus.sh

check-storage: storage-app storage-processing storage-failures storage-restore storage-feed-poll storage-feed-load storage-index storage-corpus storage-migrate storage-compare storage-backup ## Одноразовые PostgreSQL и RustFS: отказы, восстановление, ленты, поиск и перенос

.PHONY: help
help: ## Показать команды
	@awk -F ':.*## ' '/^[a-z0-9-]+:.*## / {printf "  %-26s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
