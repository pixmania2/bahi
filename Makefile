# Bahi developer commands. Run `make help` for the list.
#
# Go itself is pinned in go.mod; an older local Go downloads the pinned
# toolchain automatically (GOTOOLCHAIN=auto, the default).

PLATFORM_DIR ?= ../money-stack-platform
COMPOSE      := docker compose -f $(PLATFORM_DIR)/docker-compose.yml

# golangci-lint is pinned here and in .tool-versions and CI. It is installed
# into ./bin so it never touches go.mod.
GOLANGCI_LINT_VERSION := v2.16.0
GOLANGCI_LINT         := $(CURDIR)/bin/golangci-lint-$(GOLANGCI_LINT_VERSION)

# The Go version from go.mod. golangci-lint must be built with at least this
# version or it refuses to lint the module.
GO_VERSION := $(shell awk '/^go /{print $$2}' go.mod)

.DEFAULT_GOAL := help
.PHONY: help up down test lint vet build migrate demo bench

help: ## list the targets
	@grep -E '^[a-z]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-8s %s\n", $$1, $$2}'

up: ## start Postgres from PLATFORM_DIR/docker-compose.yml (default ../money-stack-platform)
	$(COMPOSE) up -d --wait postgres

down: ## stop the platform containers (data volume is kept)
	$(COMPOSE) down

build: ## build ./bin/bahi
	go build -o bin/bahi ./cmd/bahi

test: ## unit tests with the race detector
	go test ./... -race

vet: ## go vet
	go vet ./...

lint: $(GOLANGCI_LINT) ## golangci-lint with .golangci.yml
	$(GOLANGCI_LINT) run

$(GOLANGCI_LINT):
	GOTOOLCHAIN=go$(GO_VERSION) GOBIN=$(CURDIR)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	mv $(CURDIR)/bin/golangci-lint $@

migrate: ## run goose migrations (placeholder)
	@echo "make migrate: not implemented yet; the first migration arrives with W1-04" >&2; exit 1

demo: ## run the demo scenario (placeholder)
	@echo "make demo: not implemented yet; see W6-01" >&2; exit 1

bench: ## reproduce the benchmarks (placeholder)
	@echo "make bench: not implemented yet; see W6-03" >&2; exit 1
