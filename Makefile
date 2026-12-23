.DEFAULT_GOAL := help

BIN := $(CURDIR)/dist/afterlink
VERSION := $(shell git describe --always --dirty --abbrev=12 2>/dev/null || echo dev)

.PHONY: setup build run test smoke e2e check
setup: ## Подготовить модули Go и Chromium при доступной сети
	go mod download all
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

smoke: build ## Проверить отдельный процесс без инструментов разработки
	AFTERLINK_BIN="$(BIN)" go test -tags=smoke -count=1 ./tests/smoke

e2e: build ## Проверить интерфейс в Chromium
	AFTERLINK_BIN="$(BIN)" npm --prefix tests/e2e test

check: ## Полная проверка после setup
	go mod verify
	go mod tidy -diff
	@files=$$(gofmt -l cmd internal tests/integration tests/smoke tests/e2e/*.go) && { test -z "$$files" || { echo "$$files"; exit 1; }; }
	go vet -tags='smoke e2e acceptance' ./...
	CGO_ENABLED=0 go test -count=1 -v -run '^TestFTS5Support$$' ./internal/store
	$(MAKE) test smoke e2e
	git diff --exit-code -- go.mod go.sum tests/e2e/package-lock.json

.PHONY: help
help: ## Показать команды
	@awk -F ':.*## ' '/^[a-z0-9-]+:.*## / {printf "  %-26s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
