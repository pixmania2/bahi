# Bahi developer commands. Run `make help` for the list.
#
# Go itself is pinned in go.mod; an older local Go downloads the pinned
# toolchain automatically (GOTOOLCHAIN=auto, the default).

# Settings from .env (gitignored; copy .env.example) override the defaults
# below and are exported to every recipe. Values in .env must not be quoted.
-include .env
export

PLATFORM_DIR ?= ../money-stack-platform
COMPOSE      := docker compose -f $(PLATFORM_DIR)/docker-compose.yml

# golangci-lint is pinned here and in .tool-versions and CI. It is installed
# into ./bin so it never touches go.mod.
GOLANGCI_LINT_VERSION := v2.16.0
GOLANGCI_LINT         := $(CURDIR)/bin/golangci-lint-$(GOLANGCI_LINT_VERSION)

# sqlc is pinned here and in .tool-versions and CI. Installed into ./bin too.
SQLC_VERSION := v1.31.1
SQLC         := $(CURDIR)/bin/sqlc-$(SQLC_VERSION)

# k6, the load generator of make bench. Installed into ./bin too.
K6_VERSION := v2.4.0
K6         := $(CURDIR)/bin/k6-$(K6_VERSION)

# The Go version from go.mod. golangci-lint must be built with at least this
# version or it refuses to lint the module.
GO_VERSION := $(shell awk '/^go /{print $$2}' go.mod)

.DEFAULT_GOAL := help
.PHONY: help up dashboard down test lint vet build generate sqlc-check migrate verify bench-report purge demo bench contract contract-check

help: ## list the targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-14s %s\n", $$1, $$2}'

up: ## start Postgres from PLATFORM_DIR/docker-compose.yml (default ../money-stack-platform)
	$(COMPOSE) up -d --wait postgres

# Grafana's own login is the default of the development image.
dashboard: ## start Grafana and the collector, and load deploy/grafana/bahi-m1.json
	$(COMPOSE) up -d otel-lgtm
	{ printf '{"overwrite":true,"dashboard":'; cat deploy/grafana/bahi-m1.json; printf '}'; } | \
		curl -sS --fail --retry 60 --retry-delay 2 --retry-all-errors -o /dev/null -u admin:admin \
		-H 'Content-Type: application/json' --data-binary @- http://localhost:3000/api/dashboards/db
	@echo "http://localhost:3000/d/bahi-m1"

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

generate: $(SQLC) ## regenerate internal/store/db from internal/store/queries (sqlc)
	$(SQLC) generate

contract: ## copy the contract version named in api/PIN from the platform repository into api/
	scripts/contract.sh update

contract-check: ## fail if api/ differs from the version named in api/PIN (CI runs this)
	scripts/contract.sh check

sqlc-check: $(SQLC) ## fail if the committed sqlc code is out of date (CI runs this)
	$(SQLC) diff

$(SQLC):
	GOBIN=$(CURDIR)/bin go install github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)
	mv $(CURDIR)/bin/sqlc $@

$(GOLANGCI_LINT):
	GOTOOLCHAIN=go$(GO_VERSION) GOBIN=$(CURDIR)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	mv $(CURDIR)/bin/golangci-lint $@

# make migrate settings. The defaults match the platform docker-compose and
# are synthetic development values; real ones belong in .env.
BAHI_DATABASE_URL   ?= postgres://money:money@localhost:5433/money?sslmode=disable
BAHI_OWNER_PASSWORD ?= dev-bahi_owner
BAHI_APP_PASSWORD    ?= dev-bahi_app
BAHI_RELAY_PASSWORD  ?= dev-bahi_relay
BAHI_MAINT_PASSWORD  ?= dev-bahi_maint
BAHI_VERIFY_PASSWORD ?= dev-bahi_verify
# psql client used for the bootstrap. Without a local psql, use the one in
# the postgres image, for example:
#   make migrate PSQL="docker run --rm -i --network host postgres:16 psql"
PSQL ?= psql

migrate: ## create the roles (deploy/bootstrap.sql, as BAHI_DATABASE_URL's superuser), then run goose as bahi_owner
	$(PSQL) "$$BAHI_DATABASE_URL" -X -q -v ON_ERROR_STOP=1 \
		-v owner_password="$$BAHI_OWNER_PASSWORD" \
		-v app_password="$$BAHI_APP_PASSWORD" \
		-v relay_password="$$BAHI_RELAY_PASSWORD" \
		-v maint_password="$$BAHI_MAINT_PASSWORD" \
		-v verify_password="$$BAHI_VERIFY_PASSWORD" \
		< deploy/bootstrap.sql
	go run ./cmd/bahi-migrate

# go run answers 1 for every failure, so build first and run the binary: its
# exit code tells a violation (2) from an error (1).
BAHI_VERIFY_DATABASE_URL ?= postgres://bahi_verify:dev-bahi_verify@localhost:5433/money?sslmode=disable

verify: build ## check the ledger invariants (bahi verify, as bahi_verify)
	./bin/bahi verify

BAHI_MAINT_DATABASE_URL ?= postgres://bahi_maint:dev-bahi_maint@localhost:5433/money?sslmode=disable

purge: build ## delete idempotency keys older than 7 days (bahi purge, as bahi_maint)
	./bin/bahi purge

# The newest benchmark. For another one: make bench-report BENCH_DIR=docs/benchmarks/<name>
BENCH_DIR ?= $(patsubst %/,%,$(lastword $(sort $(dir $(wildcard docs/benchmarks/*/summary.csv)))))

bench-report: ## write the tables and charts of a benchmark report from its raw data (BENCH_DIR, default the newest)
	@test -n "$(BENCH_DIR)" || { echo "make bench-report: no docs/benchmarks/*/summary.csv; run make bench first" >&2; exit 1; }
	go run ./bench/report "$(BENCH_DIR)"

# make demo settings: synthetic development values, the same as in
# .env.example.
BAHI_ADMIN_DATABASE_URL ?= postgres://bahi_owner:dev-bahi_owner@localhost:5433/money?sslmode=disable
BAHI_APP_DATABASE_URL   ?= postgres://bahi_app:dev-bahi_app@localhost:5433/money?sslmode=disable
BAHI_KEY_PEPPER         ?= dev-pepper-not-secret-0123456789abcdef

demo: build ## play the demo scenario in a new tenant (after make up and make migrate)
	go run ./cmd/bahi-demo

# make bench settings; docs/benchmarks/README.md explains them. Not NAME: WSL
# sets that variable to the name of the computer.
BENCH_FLAGS = $(if $(CELL),-cell=$(CELL)) $(if $(MODE),-mode=$(MODE)) $(if $(RUNS),-runs=$(RUNS)) \
	$(if $(DURATION),-duration=$(DURATION)) $(if $(WARMUP),-warmup=$(WARMUP)) $(if $(RATE),-rate=$(RATE)) \
	$(if $(BENCH_NAME),-name=$(BENCH_NAME)) $(if $(BENCH_DATE),-date=$(BENCH_DATE))

bench: build $(K6) ## run the benchmark matrix, or one cell: CELL=lock-w2-64 (docs/benchmarks/README.md)
	go run ./bench/run -k6 $(K6) -container "$$($(COMPOSE) ps -q postgres)" $(BENCH_FLAGS)

# k6 sends no usage data here: bench/run turns that off.
$(K6):
	GOBIN=$(CURDIR)/bin go install go.k6.io/k6/v2@$(K6_VERSION)
	mv $(CURDIR)/bin/k6 $@
