# Run `make` to list the commands. CI runs `make check`, the same as you do.

GOLANGCI_VERSION    := v2.16.0
GITLEAKS_VERSION    := v8.30.1
LEFTHOOK_VERSION    := v2.3.3
GOVULNCHECK_VERSION := v1.11.0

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

.DEFAULT_GOAL := help
.PHONY: help setup keys up down dev fmt lint tidy-check test test-unit vuln secrets secrets-staged check

help: ## List the commands
	@grep -hE '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

setup: ## Install the git hooks, download modules, create .env (run once after cloning)
	@test -e .env || cp .env.example .env
	go mod download
	GOTOOLCHAIN=$(GO_TOOLCHAIN) GOBIN=$(CURDIR)/bin go install github.com/evilmartians/lefthook/v2@$(LEFTHOOK_VERSION)
	./bin/lefthook install

keys: ## Print a new JWT_KEY for .env
	@echo "JWT_KEY=$$(openssl rand -base64 32)"

up: ## Start local services (Postgres)
	docker compose up -d --wait

down: ## Stop local services; the data is kept
	docker compose down

dev: | $(CACHE) ## Run the API and restart it when the code changes
	go tool air

fmt: | $(CACHE) ## Format the code
	$(GOLANGCI) fmt

lint: | $(CACHE) ## Check formatting and lint rules
	$(GOLANGCI) run

tidy-check: ## Check that go.mod and go.sum are tidy
	go mod tidy -diff

test: ## Run every test with the race detector
	go test -race ./...

test-unit: ## Run only the fast tests
	go test -short ./...

vuln: ## Check dependencies for known vulnerabilities
	GOTOOLCHAIN=$(GO_TOOLCHAIN) go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

secrets: ## Scan the git history for secrets
	$(GITLEAKS) git --no-banner --redact

secrets-staged: ## Scan staged changes for secrets (used by the git hook)
	$(GITLEAKS) git --staged --no-banner --redact

check: ## Run everything CI runs, in parallel
	@$(MAKE) --no-print-directory -j4 --output-sync=target lint tidy-check test vuln secrets

$(CACHE):
	@mkdir -p $@
