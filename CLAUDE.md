# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

Go backend for Sangh, a modular monolith. Work follows `docs/tasks.md`, one task per session: read its "How each task runs" section first, agree the approach before writing code, and stay inside the task's scope.

`docs/engineering-standards.md` is binding. Read the topics the task names. When topics disagree, the later one wins; say so and fix the older one. The product documents are in `../docs/` in the parent workspace, not in this repo.

## Commands

- `make check`: everything CI runs. It must pass before a commit.
- `make dev`: runs the API with hot reload on `localhost:8080`; `go run ./cmd/sangh api` runs it once.
- `make worker`: runs the background worker on `localhost:8081`. Without `QUEUE_URL`, event handlers run inside the API, so it is only needed for the daily sweep: `curl localhost:8081/internal/events -d '{"Records":[{"messageId":"1","body":"{\"task\":\"sweep.daily\"}"}]}'`.
- `make test`, `make test-unit`, `go test ./cmd/sangh -run TestRunVersion`
- `make token EMAIL=asha@example.com`: prints an access token for local work, creating the account if needed. Without `MAIL_FROM`, login codes are in the API's log.
- `make migrate`: brings the local database up to date; `make migrate-new NAME=groups_core` creates the next migration; `go run ./cmd/sangh migrate down` undoes the newest one (dev only).
- `make gen`: regenerates `internal/<module>/internal/store` after a change to `queries.sql` or a migration, and `internal/api`.
- `make spec V=v0.2.0`: copies that release of `api-spec` to `api/openapi.yaml` and regenerates `internal/api`. Never edit either by hand; `make spec-check` compares the copy with the release.
- `make test-db`: starts the test Postgres, needed before running a database test with `go test` directly.
- `make lint`, `make fmt`, `make up`, `make down`
- `make keys`: prints a new `JWT_KEY` for `.env`. `make setup` creates `.env` from `.env.example`; a new setting goes in both `Config` and `.env.example`.

A Makefile command is added by the task that brings the code it runs. Tool versions pinned at the top of the `Makefile` are updated by hand; Dependabot covers the rest.

## Git

- Branch from `staging`; squash-merge the pull request into `staging`.
- `staging` to `main` is a release and uses a merge commit, never a squash.
- Conventional Commits: `feat(group): …`, `fix(authn): …`.
- The local `draft` branch is unreviewed reference code. Never merge or push it.
