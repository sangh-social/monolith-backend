# Tasks

One task per session, one pull request per task. The order follows the roadmap: each phase is built backend first, then app, and ends with a demo on a real phone.

**To start a session:** "Start task B2".

## How each task runs

1. **Agree.** Claude explains the task, the files involved and any open choice. No code until Suraj agrees.
2. **Build.** Code and tests, for this task only. Anything extra that turns up becomes a new line in this file.
3. **Walk through.** Claude explains the code; Suraj runs it and asks questions.
4. **Review and merge.** Review the pull request, fix, merge, tick the task here.

If a task grows too big to review in one sitting, split it.

## The draft code

The `draft` branch holds the first version of the backend, written before the standards were agreed. It is reference only and is never merged. Each task copies the piece it needs, corrects it to [engineering-standards.md](engineering-standards.md) and adds tests. View a file with `git show draft:internal/platform/config/config.go`. Delete the branch after B11, once nothing in it is needed.

"Topics" below are sections of the engineering standards.

## Phase 1: Foundation and accounts

### Backend foundation

| Done | Task | Scope | Topics | Done when |
| --- | --- | --- | --- | --- |
| [ ] | **B1 Repo setup** | Go module, Makefile, Docker Compose (Postgres 17, MinIO), linters, git hooks, CI checks, `CLAUDE.md`, README, `staging` and `main` branches | 17, 18 | `make up` and `make check` pass locally and in CI |
| [ ] | **B2 Config and logging** | Typed config, `.env.example`, SSM loading, secret type; slog with redaction and request fields | 1, 2, 3 | A bad config lists every problem; tests prove secrets are never printed |
| [ ] | **B3 Errors and HTTP server** | `apperr` kinds, error response with request id, middleware, `/healthz`, clean shutdown | 3, 4, 11, 15 | `/healthz` answers locally; a panic gives a 500 with a request id that finds its log line |
| [ ] | **B4 Database** | pgx pool, `InTx` with deadlock retry, `sangh migrate`, one schema per module, named constraints, database users, sqlc, test database setup | 7, 8, 14 | Migrations run up, down, up; the app user cannot delete user content |
| [ ] | **B5 API spec and validation** | In `api-spec`: remove `/v1`, add `nonce`, `POST /me/deletion`, `GET /app-config`, flat responses, `oasdiff`, Dart client check. In the backend: `make spec`, generated types, request validation, minimum app version check | 5, 11 | A bad request lists every bad field; tests check responses against the spec |
| [ ] | **B6 Outbox and worker** | `outbox`, `outbox_deliveries`, many handlers per event, in-process and SQS queues, retries, daily sweep | 8, 12 | One failing handler neither blocks nor repeats another; lost events are resent |
| [ ] | **B7 Rate limits and idempotency** | Named limit rules, write-limit middleware, `idempotency.Run` | 8, 13 | Tests with simultaneous duplicate requests create one thing |

### Backend accounts

| Done | Task | Scope | Topics and requirements | Done when |
| --- | --- | --- | --- | --- |
| [ ] | **B8 Sessions** | Access and refresh tokens, key rotation, 60 s refresh grace, session check on every request, logout | 9; AUTH-06 | Reusing an old refresh token after the grace period ends the session |
| [ ] | **B9 Email-code sign-in** | Send and verify codes, mailer (log and SES), HMAC of the email, review account, `make token` | 9, 13, 16; AUTH-02 | Full sign-in works with curl, with the code read from the log |
| [ ] | **B10 Google and Apple sign-in** | Token and nonce checks, linking by verified email, encrypted Apple refresh token | 9, 16; AUTH-01, AUTH-09 | Tests with locally signed tokens pass, including linking and refused tokens |
| [ ] | **B11 Onboarding, profile, deletion** | Age, handle, name and bio, onboarding gate, devices, delete and restore, Apple revoke | 9, 11; AUTH-03, 04, 05, 08, 10 | Sign up, onboard, delete and return works end to end through the API |
| [ ] | **B12 Staging deployment** | `sangh-infra` Terraform for staging, Neon, deploy pipeline, smoke test, alarms, runbooks | 15, 16, 18, 19 | Merging to `staging` deploys, and `/healthz` answers over the internet |

B12 may be split: AWS infrastructure first, then the deploy pipeline. Profile photo upload waits for the media module in Phase 3.

### App

Starts after B9. A1 to A3 run against the backend on your machine, so they do not need to wait for B10 to B12.

| Done | Task | Scope | Requirements | Done when |
| --- | --- | --- | --- | --- |
| [ ] | **A0 App standards** | Agree the app's own choices before any code: structure, state, errors, storage, testing, flavors, release. Start from `docs/reference/technical-architecture.md` | none | `mobile-app/docs/app-standards.md` is agreed |
| [ ] | **A1 App skeleton** | Flutter project, dev/staging/prod flavors, theme from the colour palette, navigation, CI | none | The app opens on a real Android phone |
| [ ] | **A2 API client** | Generated Dart client, token storage, one refresh at a time, error handling, update screen | AUTH-06 | The app stays signed in after its access token expires |
| [ ] | **A3 Email sign-in and onboarding** | Email and code screens, age, handle, name and bio, empty feed | AUTH-02 to 05 | A new user reaches the empty feed on a real phone |
| [ ] | **A4 Google and Apple sign-in** | Both buttons, with nonce. Needs B10 | AUTH-01, AUTH-09 | Google works on Android; Google and Apple work on an iPhone |
| [ ] | **A5 Settings** | Edit profile, sign out, delete account. Needs B11 | AUTH-04, 05, 06, 08 | All three work on a real phone |

**Phase demo:** a new user signs up on a real Android phone and a real iPhone, against staging, and reaches an empty feed.

## Later phases

Split into tasks when the phase before is nearly finished, so the list uses what we learned. Each phase is backend first, then app.

2. **Groups and roles:** `authz`, `group`
3. **Posts and feed:** `media`, `post`, search
4. **Governance and notifications:** `governance`, `notification`
5. **Group chat:** `chat`
6. **Safety and polish:** `moderation`, `profile`, load test
7. **Closed beta**

## To sort out

- [ ] Building for iOS needs macOS and the development machine runs Linux. Choose how to build and test on an iPhone (A0).
- [ ] Topic 1 says `main` deploys to staging and a tag deploys to production; topic 18 replaced this with the `staging` and `main` branches. Correct topic 1 (B1).
- [ ] The root `CLAUDE.md` still says there is no code, and uses the old repo names (B1).
- [ ] The database design says the role catalogue lives in the Group module; topic 10 moved it to `authz`. Update the original document first, then the copy (before Phase 2).
