.DEFAULT_GOAL := help

include make/afterlink.mk

.PHONY: help
help: ## Показать команды
	@awk -F ':.*## ' '/^[a-z0-9-]+:.*## / {printf "  %-26s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
