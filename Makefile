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

# The API spec at a release of the api-spec repo: $(call SPEC_URL,v0.2.0).
SPEC_URL = https://raw.githubusercontent.com/sangh-social/api-spec/$(1)/openapi.yaml
OAPI     := go tool oapi-codegen -config internal/api/oapi-codegen.yaml

# Creates the database users in a local Postgres service: $(call ROLES,postgres).
ROLES = docker compose exec -T -e MIGRATOR_PASSWORD=sangh_migrator -e APP_PASSWORD=sangh_app $(1) \
        psql -q -U sangh -d sangh < deploy/postgres/roles.sql

.DEFAULT_GOAL := help
.PHONY: help setup keys up down dev migrate migrate-new spec spec-check gen gen-check token worker fmt lint tidy-check test-db test test-unit \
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

spec: ## Copy a release of the API spec and generate its code: make spec V=v0.2.0
	@echo "$(V)" | grep -qE '^v[0-9]+\.[0-9]+\.[0-9]+$$' || { echo "usage: make spec V=v0.2.0"; exit 1; }
	@mkdir -p api
	curl -fsSL --retry 3 -o api/openapi.yaml.new $(call SPEC_URL,$(V))
	@mv api/openapi.yaml.new api/openapi.yaml && echo "$(V)" > api/SPEC_VERSION
	$(OAPI) -o internal/api/api.gen.go api/openapi.yaml

spec-check: | $(CACHE) ## Check that the API spec is an unchanged copy of its release
	@curl -fsSL --retry 3 -o $(CACHE)/spec.yaml $(call SPEC_URL,$(shell cat api/SPEC_VERSION))
	@diff api/openapi.yaml $(CACHE)/spec.yaml || \
	{ echo "api/openapi.yaml differs from its release: change the api-spec repo, then run make spec"; exit 1; }

gen: ## Generate Go code from the SQL queries and the API spec
	$(SQLC) generate
	$(OAPI) -o internal/api/api.gen.go api/openapi.yaml

gen-check: ## Check that the generated code is up to date
	$(SQLC) diff
	@new=$$(mktemp) && trap 'rm -f "$$new"' EXIT && $(OAPI) -o "$$new" api/openapi.yaml && \
	diff -q "$$new" internal/api/api.gen.go >/dev/null || { echo "internal/api/api.gen.go is out of date: run make gen"; exit 1; }

dev: | $(CACHE) ## Run the API and restart it when the code changes
	go tool air

token: ## Print an access token for local work, creating the account: make token EMAIL=asha@example.com
	@test -n "$(EMAIL)" || { echo "usage: make token EMAIL=asha@example.com"; exit 1; }
	@go run ./cmd/sangh token "$(EMAIL)"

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
	@$(MAKE) --no-print-directory -j4 --output-sync=target lint tidy-check spec-check gen-check test vuln secrets

$(CACHE):
	@mkdir -p $@
