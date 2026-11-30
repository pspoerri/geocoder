.DEFAULT_GOAL := help
COMPOSE := podman compose -f compose.yaml
INDEX ?= data/geocoder.sqlite
ADDR ?= :8080

.PHONY: help run compose-build compose-up compose-down

help: ## Show available commands
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | sort | awk 'BEGIN{FS=":.*## "}{printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}'

run: ## Run the server locally + debug UI (INDEX=, ADDR= to override)
	go run ./src serve -index $(INDEX) -addr $(ADDR)

compose-build: ## Build the container image
	$(COMPOSE) build

compose-up: ## Start the geocoder server (http://localhost:9008)
	$(COMPOSE) up -d

compose-down: ## Stop and remove the container
	$(COMPOSE) down
