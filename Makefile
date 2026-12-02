SHELL := /usr/bin/env bash
.DEFAULT_GOAL := help

GO_MODULE_DIRS := \
	pkg \
	shared/gen/go \
	apps/market-simulation/instrument-service \
	apps/market-simulation/market-engine \
	apps/market-simulation/market-data-api \
	apps/market-simulation/market-admin-service \
	apps/trading-platform/api-gateway \
	apps/trading-platform/user-service \
	apps/trading-platform/order-service \
	apps/trading-platform/matching-engine \
	apps/trading-platform/portfolio-service \
	apps/trading-platform/ledger-service \
	apps/trading-platform/notification-service

CPP_DIR := apps/analytics-service
CPP_BUILD_DIR := $(CPP_DIR)/build

.PHONY: help dev infra-up infra-down down logs ps verify-infra \
	build test test-integration lint migrate seed proto \
	go-build go-test go-test-integration go-vet \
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
	@set -e; for dir in $(GO_MODULE_DIRS); do echo "==> go build $$dir"; (cd "$$dir" && go build ./...); done

go-test: ## Run Go tests with the race detector
	@set -e; for dir in $(GO_MODULE_DIRS); do echo "==> go test -race $$dir"; (cd "$$dir" && go test -race ./...); done

go-test-integration: ## Run Go integration tests against live Docker infrastructure
	@set -e; for dir in $(GO_MODULE_DIRS); do echo "==> go test integration $$dir"; (cd "$$dir" && TICKR_INTEGRATION_TESTS=1 go test -count=1 -v -race ./...); done

proto: ## Lint and generate Go/gRPC code from shared Protocol Buffers
	cd shared/proto && PATH="$(shell go env GOPATH)/bin:$(PATH)" buf lint && PATH="$(shell go env GOPATH)/bin:$(PATH)" buf generate

go-vet: ## Run go vet across all Go modules
	@set -e; for dir in $(GO_MODULE_DIRS); do echo "==> go vet $$dir"; (cd "$$dir" && go vet ./...); done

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

# ---------------------------------------------------------------------------
# Phase 10: containers, Kubernetes, observability, verification
# ---------------------------------------------------------------------------
APP_COMPOSE := docker compose -f docker-compose.yml -f docker-compose.app.yml

.PHONY: web-test app-build app-up app-down app-logs app-ps k8s-generate k8s-up k8s-down \
	validate-deployments verify-phase10 verify-static verify-bench verify-integration verify-live verify-chaos \
	bench-matching load-test dlq-redrive

web-test: ## Run frontend unit/component tests (Vitest)
	npm run test:web

app-build: ## Build all service images (Go x11, C++20 analytics, Next.js web)
	$(APP_COMPOSE) build

app-up: ## Start infrastructure + the full application stack (web :3000, gateway :8080, Grafana :3001)
	$(APP_COMPOSE) up -d --build

app-down: ## Stop the full stack (keeps volumes)
	$(APP_COMPOSE) down

app-logs: ## Follow logs of the full stack
	$(APP_COMPOSE) logs -f --tail=100

app-ps: ## Show container status/health of the full stack
	$(APP_COMPOSE) ps

k8s-generate: ## Regenerate deployments/k8s/tickr.yaml from repo sources
	python3 deployments/k8s/generate.py

k8s-up: app-build ## Create a kind cluster, load the tickr/*:local images and apply deployments/k8s/tickr.yaml
	kind create cluster --name tickr --config deployments/k8s/kind-config.yaml || true
	@for img in $$(docker images --format '{{.Repository}}:{{.Tag}}' | grep '^tickr/.*:local$$'); do kind load docker-image $$img --name tickr; done
	kubectl apply -f deployments/k8s/tickr.yaml
	kubectl -n tickr rollout status deploy/api-gateway --timeout=300s

k8s-down: ## Delete the local kind cluster
	kind delete cluster --name tickr

validate-deployments: ## Offline consistency checks for compose / k8s / prometheus / grafana
	python3 scripts/validate-deployments.py

verify-phase10: verify-static ## Phase 10 static checks (alias for verify-static)

verify-static: ## Static verification across manifests, scripts, security regressions, and unit suites
	./scripts/verify-phase10.sh static

verify-bench: ## Measure in-process matching-engine throughput
	./scripts/verify-phase10.sh bench

verify-integration: ## Run PostgreSQL/Kafka/Redis/RabbitMQ crash-recovery and DLQ integration tests
	./scripts/verify-phase10.sh integration

verify-live: ## Verify live containerized stack health, Prometheus targets, JSON logs, tracing, and load integrity
	./scripts/verify-phase10.sh live

verify-chaos: ## Execute chaos kill-and-recovery verification across stateful trading services
	./scripts/verify-phase10.sh chaos

bench-matching: verify-bench ## Alias for verify-bench

load-test: ## Black-box load + integrity test against the running gateway (:8080)
	node tests/load/loadtest.mjs

dlq-redrive: ## Move every dead-lettered RabbitMQ message back to its work queue
	cd pkg && go run ./cmd/dlqredrive -all
