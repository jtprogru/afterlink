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

.PHONY: help
help: ## Показать команды
	@awk -F ':.*## ' '/^[a-z0-9-]+:.*## / {printf "  %-26s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
