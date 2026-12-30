# Run `make` to list the commands. CI runs `make check`, the same as you do.

GOLANGCI_VERSION    := v2.16.0
GITLEAKS_VERSION    := v8.30.1
LEFTHOOK_VERSION    := v2.3.3
GOVULNCHECK_VERSION := v1.11.0
SQLC_VERSION        := 1.32.0

# Build Go tools with the project's Go version, not the one each tool asks for.
GO_TOOLCHAIN := $(shell awk '/^toolchain/ {print $$2}' go.mod)

# Tools run in Docker as your user, so they never leave root-owned files behind.
CACHE      := $(CURDIR)/.cache
DOCKER_RUN := docker run --rm --user $(shell id -u):$(shell id -g) -v $(CURDIR):/src -w /src
GOLANGCI   := $(DOCKER_RUN) -v $(CACHE):/cache -e HOME=/cache -e GOCACHE=/cache/go-build \
              -e GOMODCACHE=/cache/mod -e GOLANGCI_LINT_CACHE=/cache/golangci \
              golangci/golangci-lint:$(GOLANGCI_VERSION) golangci-lint

# The secret scan sees the repo at its real path, along with the shared git folder,
# so it also works in a git worktree. GIT_INDEX_FILE is the temporary index that
# `git commit -a` and `git commit <file>` use. Without these, gitleaks scans nothing
# and still passes.
GIT_COMMON := $(shell git rev-parse --path-format=absolute --git-common-dir)
GITLEAKS   := docker run --rm --user $(shell id -u):$(shell id -g) -v $(CURDIR):$(CURDIR) \
              -v $(GIT_COMMON):$(GIT_COMMON) -w $(CURDIR) $(if $(GIT_INDEX_FILE),-e GIT_INDEX_FILE) \
              ghcr.io/gitleaks/gitleaks:$(GITLEAKS_VERSION)

SQLC       := $(DOCKER_RUN) sqlc/sqlc:$(SQLC_VERSION)

# Creates the database users in a local Postgres service: $(call ROLES,postgres).
ROLES = docker compose exec -T -e MIGRATOR_PASSWORD=sangh_migrator -e APP_PASSWORD=sangh_app $(1) \
        psql -q -U sangh -d sangh < deploy/postgres/roles.sql

.DEFAULT_GOAL := help
.PHONY: help setup keys up down dev migrate migrate-new gen gen-check worker fmt lint tidy-check test-db test test-unit \
        vuln secrets secrets-staged check

help: ## List the commands
	@grep -hE '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

setup: ## Install the git hooks, download modules, create .env (run once after cloning)
	@test -e .env || cp .env.example .env
	go mod download
	GOTOOLCHAIN=$(GO_TOOLCHAIN) GOBIN=$(CURDIR)/bin go install github.com/evilmartians/lefthook/v2@$(LEFTHOOK_VERSION)
	./bin/lefthook install

keys: ## Print a new JWT_KEY for .env
	@echo "JWT_KEY=$$(openssl rand -base64 32)"

up: ## Start local services (Postgres) and create the database users
	docker compose up -d --wait postgres
	$(call ROLES,postgres)

down: ## Stop local services; the data is kept
	docker compose --profile test down

migrate: ## Bring the local database up to date
	go run ./cmd/sangh migrate up

migrate-new: ## Create the next migration file: make migrate-new NAME=groups_core
	@echo "$(NAME)" | grep -qE '^[a-z][a-z0-9_]*$$' || { echo "usage: make migrate-new NAME=groups_core"; exit 1; }
	@last=$$(ls migrations/*.sql | sed -E 's|.*/0*([0-9]+)_.*|\1|' | sort -n | tail -1); \
	file=$$(printf 'migrations/%05d_%s.sql' $$((last + 1)) "$(NAME)"); \
	printf -- '-- +goose Up\n\n-- +goose Down\n' > "$$file"; echo "$$file"

gen: ## Generate Go code from the SQL queries
	$(SQLC) generate

gen-check: ## Check that the generated code is up to date
	$(SQLC) diff

dev: | $(CACHE) ## Run the API and restart it when the code changes
	go tool air

worker: ## Run the worker on localhost:8081, beside the API
	PORT=8081 go run ./cmd/sangh worker

fmt: | $(CACHE) ## Format the code
	$(GOLANGCI) fmt

lint: | $(CACHE) ## Check formatting and lint rules
	$(GOLANGCI) run

tidy-check: ## Check that go.mod and go.sum are tidy
	go mod tidy -diff

test-db: ## Start the Postgres that tests use
	@docker compose up -d --wait postgres-test
	@$(call ROLES,postgres-test)

test: test-db ## Run every test with the race detector (needs Docker)
	go test -race ./...

test-unit: ## Run only the fast tests, without a database
	go test -short ./...

vuln: ## Check dependencies for known vulnerabilities
	GOTOOLCHAIN=$(GO_TOOLCHAIN) go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

secrets: ## Scan the git history for secrets
	$(GITLEAKS) git --no-banner --redact

secrets-staged: ## Scan staged changes for secrets (used by the git hook)
	$(GITLEAKS) git --staged --no-banner --redact

check: ## Run everything CI runs, in parallel
	@$(MAKE) --no-print-directory -j4 --output-sync=target lint tidy-check gen-check test vuln secrets

$(CACHE):
	@mkdir -p $@
