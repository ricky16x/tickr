SHELL := /usr/bin/env bash
.DEFAULT_GOAL := help

GO_MODULES := \
	github.com/tickr/tickr/pkg/... \
	github.com/tickr/tickr/apps/market-simulation/... \
	github.com/tickr/tickr/apps/trading-platform/...

CPP_DIR := apps/analytics-service
CPP_BUILD_DIR := $(CPP_DIR)/build

.PHONY: help dev infra-up infra-down down logs ps verify-infra \
	build test lint migrate seed \
	go-build go-test go-vet \
	cpp-configure cpp-build cpp-test cpp-lint \
	web-install web-build web-lint

help: ## Show available TICKR Makefile targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

dev: infra-up ## Start local development infrastructure containers
	@docker compose ps

infra-up: ## Start PostgreSQL, MongoDB, Redis, Kafka, and RabbitMQ
	docker compose up -d

infra-down: ## Stop infrastructure containers (preserving volumes)
	docker compose down

down: infra-down ## Alias for infra-down

logs: ## Follow Docker Compose logs
	docker compose logs -f

ps: ## Show Docker Compose container status
	docker compose ps

verify-infra: ## Verify PostgreSQL, MongoDB, Redis, Kafka, and RabbitMQ connectivity
	./scripts/verify-infra.sh

migrate: ## Run PostgreSQL up migrations across all domain databases
	./scripts/migrate.sh up

migrate-down: ## Roll back PostgreSQL migrations across all domain databases
	./scripts/migrate.sh down

seed: ## Run development seed script
	./scripts/seed.sh

go-build: ## Build all Go workspace packages and services
	go build $(GO_MODULES)

go-test: ## Run Go tests with the race detector
	go test -race $(GO_MODULES)

go-vet: ## Run go vet across all Go modules
	go vet $(GO_MODULES)

cpp-configure: ## Configure C++20 analytics service with sanitizers enabled
	cmake -S $(CPP_DIR) -B $(CPP_BUILD_DIR) -DENABLE_SANITIZERS=ON

cpp-build: cpp-configure ## Build C++20 analytics service and tests
	cmake --build $(CPP_BUILD_DIR)

cpp-test: cpp-build ## Run C++20 GoogleTest suite via CTest
	ctest --test-dir $(CPP_BUILD_DIR) --output-on-failure

cpp-lint: ## Run cppcheck static analysis on C++20 analytics source
	cppcheck --enable=warning,style,performance,portability --std=c++20 --error-exitcode=1 -I $(CPP_DIR)/include $(CPP_DIR)/src

web-install: ## Install npm workspace dependencies
	npm install

web-build: ## Build Next.js frontend
	npm run build:web

web-lint: ## Lint Next.js frontend
	npm run lint:web

build: go-build cpp-build web-build ## Build Go, C++20, and Next.js workspaces

test: go-test cpp-test ## Run all automated backend tests

lint: go-vet cpp-lint web-lint ## Run linters and static analysis across Go, C++, and Next.js
