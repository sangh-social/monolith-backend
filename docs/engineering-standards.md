# Engineering standards

Cross-cutting rules for how the monolith backend is built and run, agreed before building. Newest topic last. Product and architecture choices live in the Sangh design documents.

## 1. Environments (2026-12-28)

Three environments: **dev**, **staging**, **production**. `APP_ENV` accepts only these values.

| | dev | staging | production |
| --- | --- | --- | --- |
| Runs on | Your machine: the Go binary plus Docker Compose (Postgres; photo storage from Phase 3) | AWS, same setup as production | AWS Singapore (`ap-southeast-1`) |
| Data | Seed script | Fake data from a seed script | Real data, never copied elsewhere |
| Email | Printed to the log | SES (sandbox) | SES |
| Queue | In-process | SQS | SQS |
| Photos | Local S3-compatible storage, chosen in Phase 3 | S3 `sangh-staging-*` | S3 `sangh-production-*` |
| Database | Docker Postgres | Neon, separate from production (own project or an empty, schema-only branch, never a copy of production) | Neon |
| Logs | Readable text, debug | JSON, debug | JSON, info |
| Sign-in, push | Test clients | Staging OAuth clients, Firebase `sangh-staging` | Production OAuth clients, Firebase `sangh-prod` |
| Address | `localhost:8080` | `api.staging.<domain>` | `api.<domain>` |

- **One image everywhere.** The image that passed on staging is the one promoted to production. Code never branches on the environment name; each difference is a named setting. The only exception: in staging and production the app refuses to start with an unsafe setting (such as email printed to the log).
- **Tests are a command, not an environment.** `make test` needs only Docker: it starts the `postgres-test` service from Docker Compose, with its data in memory, and gives each test a fresh database. Tests build their own settings in code with fake keys and fake email and push. CI runs the same command.
- **One AWS account.** Every resource is named by environment (`sangh-staging-api`, `sangh-production-api`), and each environment's IAM role can reach only its own resources.
- **Secrets** live in SSM Parameter Store under `/sangh/staging/` and `/sangh/production/`, and the app reads them at cold start. They never pass through Terraform, whose state file would hold them in plain text. Normal settings are Lambda environment variables set by Terraform. In dev, both come from a git-ignored `.env`, documented by the committed `.env.example`.
- **Deploys:** the `staging` branch deploys to staging and `main` to production, using the same image (topic 18).
- **Mobile app:** matching build flavors (dev, staging, prod), each with its own API address, app id and Firebase config.

## 2. Configuration (2026-12-28)

All settings come from environment variables, read once at startup into one typed `Config` struct in `internal/platform/config`. The struct is passed into each module: no globals, no `os.Getenv` elsewhere. Tests build the struct directly.

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Source | Environment variables only, no config files | Lambda, Docker and GitHub Actions all pass settings this way; one image serves every environment | Config files per environment: would have to be built into or mounted on the image |
| Library | `caarlos0/env` | Small, no dependencies; typed struct with defaults and required fields | Viper (big, built around files); plain `os.Getenv` (hand-written parsing) |
| Picking the environment | `APP_ENV` = `dev`, `staging` or `production`; no default | One switch; a function that forgot it stops instead of acting like dev | A `--env` flag: a second mechanism |
| Dev settings | Git-ignored `.env`, read with `joho/godotenv` only when `APP_ENV` is not set (never overrides variables already set) | `make run` works with no setup; AWS always sets `APP_ENV`, so it never reads a stray `.env` | Exporting variables by hand |
| Staging and production secrets | SSM Parameter Store: everything under `/sangh/<env>/` read at cold start, page by page (AWS returns at most 10 at a time); `/sangh/production/JWT_KEY` becomes `JWT_KEY` | Secrets stay encrypted in AWS and never pass through Terraform state | Secrets as Lambda variables set by Terraform |
| Checking | Validate at startup and list every problem at once; staging and production also refuse unsafe values (email to log, a missing or short CloudFront secret, the example `JWT_KEY`, in-process queue) | Bad settings stop the program before it serves anyone | Checking on first use |
| Leaks | Secret fields have a type that prints as `[redacted]`; config is never logged | Logging the struct by mistake leaks nothing | — |
| Key rotation | Optional `JWT_KEY_PREVIOUS`, accepted alongside `JWT_KEY` for verification; new tokens use `JWT_KEY` | Rotate the signing key without signing everyone out | One key only |
| Documentation | Committed `.env.example` with a comment per setting and dev-safe values; a test fails if it misses a field of `Config`. `make keys` generates fresh dev keys | The list of settings cannot drift from the code | — |

Startup order in `config.Load`: (1) if `APP_ENV` is unset, load `.env`; still unset is an error. (2) In staging and production, read the SSM parameters; they win over Lambda variables, except `APP_ENV`. (3) Parse into `Config`. (4) Validate. The sources are merged in memory, never written to the process environment, so child processes do not inherit secrets. A variable set to nothing counts as unset.

## 3. Logging (2026-12-28)

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Library | Go's `log/slog` | Standard library, no dependency; other libraries already log through it | zap, zerolog: faster, but speed doesn't matter at ~20 requests/s peak |
| Format | dev: readable text. staging, production: one JSON object per line | Easy to read locally; CloudWatch can filter JSON by field | JSON everywhere |
| Destination | Standard output; Lambda sends it to CloudWatch Logs | No agent or files; same on Lambda, ECS or a laptop | Log files, or calling a log service from code |
| Retention | Staging 7 days, production 30 days | Enough to investigate; CloudWatch charges for storage | Forever |
| Level | Production `info` and up; staging and dev also `debug` | Detail where free, quiet where it costs | — |

Levels: `debug` = detail for diagnosing; `info` = one line per request plus important events (account created, proposal passed); `warn` = unexpected but handled (refresh token reused, job will retry); `error` = needs a person (a 500, a job that failed its last retry).

- **One `info` line per finished request:** time, level, `msg:"request"`, `request_id`, `method`, `path`, `operation`, `status`, `ms`, `user_id`, `ip`, `app_version`, `platform`. `path` is the route pattern (`/invites/:code`), never the real path, because an invite path holds a live code; a request that reaches no route has `unmatched`. Successful health check and warm-up calls are not logged.
- **Request fields are added automatically.** Middleware puts `request_id` and `user_id` in the context; a slog handler wrapper adds them to every `log.InfoContext(ctx, ...)` line. The logger is passed into modules like the config; no global. The request id is saved with each outbox event, so a background job logs the id of the request that caused it.
- **Errors are logged once, at the edge.** Module code wraps errors with context (`fmt.Errorf("load user: %w", err)`) and returns them. Only the HTTP error handler and the worker log them, with the full chain. 4xx responses are not logged as errors; the request line shows them.
- **Never logged:** tokens, login codes, keys, passwords, email addresses, and the text of posts, comments and messages. Users appear by id. As a safety net, the logger blanks fields whose name contains `token`, `password`, `secret`, `authorization`, `cookie`, `email`, `api_key`, `private_key` or `jwt_key`, is exactly `otp` or `body`, or ends in `code` (except `error_code`, `status_code` and `exit_code`). It cannot see inside messages, errors or whole structs. Log an error's code as `error_code`, because `code` is blanked. The one exception is local work: with `MAIL_FROM` empty, each email is written to the log with its address and login code, and staging and production refuse to start that way. IP addresses are logged in the request line for abuse investigation and expire with the logs.
- Error alerts (Sentry), tracing and metrics belong to the observability topic.

## 4. Error handling (2026-12-28)

Two kinds of error: **expected** (the client's problem or a business rule: bad input, wrong code, handle taken, no permission) get a clear code and message; **unexpected** (our problem: database down, a bug) get a generic 500 for the client and full detail in the logs.

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Error type | One shared `apperr.Error`: kind, code, message, optional details, optional wrapped cause (logged, never sent) | Every module reports errors the same way; one place renders them | Per-module error values mapped to HTTP in each handler |
| Kind, not HTTP status | Modules say what went wrong; only the HTTP layer maps kind to status | Modules stay free of HTTP; the worker (and a later microservices version) reuse the same errors | Modules setting HTTP status codes |
| Codes | Stable snake_case strings listed in the API spec; never changed once released | The app branches on the code | Matching on message text |
| Where defined | Each module's `errors.go`, e.g. `var ErrHandleTaken = apperr.Conflict("handle_taken", "That handle is taken.")` | All of a module's failures in one reviewable file | Errors created inline |
| Messages | Plain English, safe to show, no internals | Fallback and developer aid; the app shows its own text per code, ready for translation | Raw Go or database error text |
| Response | `{"error": {"code", "message", "details", "request_id"}}` | Users and testers can quote the request id to find the log line | Id only in a response header |

| Kind | Status | Example codes |
| --- | --- | --- |
| Invalid | 400 | `invalid_input` (also for a body or headers over the size limit), `invalid_code` |
| Unauthenticated | 401 | `unauthenticated`, `token_expired` |
| Forbidden | 403 | `missing_permission`, `onboarding_required`, `muted` |
| NotFound | 404 | `not_found`, also for Hidden groups the caller can't see, unknown paths and wrong methods |
| Conflict | 409 | `handle_taken`, `seat_taken`, `proposal_open` |
| Unprocessable | 422 | `handover_required`, `handle_change_too_soon` |
| RateLimited | 429 | `rate_limited`, with `Retry-After` |
| Unavailable | 503 | `service_unavailable` when the database can't be reached or the request runs out of time, with `Retry-After`; `provider_unavailable` when Google or Apple fails |
| Internal | 500 | `internal`: anything else |

- **Wrap, don't log:** unexpected errors are wrapped with context and returned; they are logged once at the edge (topic 3).
- **Database errors are translated in the module** (unique violation → `handle_taken`, no rows → `not_found`); raw database errors never reach the client.
- **Validation errors list every bad field:** `details: {"fields": [{"field": "name", "reason": "..."}]}`.
- **Panics are bugs:** caught, answered with 500, logged with a stack trace. Code never panics for expected errors.
- **Client disconnects** (cancelled context) are not logged as errors.
- **Worker:** temporary failures are retried, then go to the dead-letter queue, which alerts. Permanent failures (such as an unreadable payload) are marked failed at once and logged, not retried.

## 5. Request validation (2026-12-28)

Three layers, each catching what the one before cannot:

| Layer | Checks | Where |
| --- | --- | --- |
| 1. Shape, against the API spec | Required fields, types, lengths, ranges, enums, patterns, formats (email, UUID), page limits, required headers | Middleware, before any handler |
| 2. Business rules | Rules needing context or the database: reserved handles, handle change once per 30 days, one setting per change, permissions, seat limits | The module's service code |
| 3. Database constraints | Safety net: unique keys, checks, foreign keys | Postgres |

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Shape tool | `kin-openapi` validates each request against the spec embedded in the binary | Rules written once in `openapi.yaml`; the app's generated client sees the same limits | Struct tags (`go-playground/validator`): rules written twice; hand-written checks per handler |
| Unknown request fields | Rejected (`invalid_input`), via `additionalProperties: false` in request schemas | Catches typos instead of silently ignoring them; safe because the backend deploys before any app version that sends new fields | Ignoring them |
| Errors | Every bad field listed (topic 4) | — | — |
| Body | JSON only, at most 1 MB | Photos never pass through the API | — |
| Malformed path ids | `400 invalid_input` | Says plainly the request is broken | `404` |

**Normalise, then check (layer 2):** trim surrounding spaces (only-spaces counts as empty); lowercase emails and handles; uppercase invite codes and drop the hyphen; Unicode NFC for names and handles; lengths counted in characters, not bytes. Names and bios lose control characters, characters that set the writing direction and zero-width ones, but keep the joiners U+200C and U+200D, which Indian scripts and emoji need. In a name, any run of spaces, tabs and line breaks becomes one space. A name that shows nothing is refused.

**Contract checks in tests:** every response in tests is validated against the spec, so the backend can't drift from the app's generated client. Not done in production.

## 6. Project structure and module boundaries (2026-12-28)

A modular monolith: one program and one database, split into modules with hard boundaries so any module could be extracted later.

```text
cmd/sangh/main.go          one program: sangh api | worker | migrate
api/openapi.yaml           pinned copy of the spec (from api-spec, by tag)
internal/
  api/                     generated from the spec, never edited by hand
  app/                     composition root; the only package importing every module
  authn/ authz/ group/ governance/ post/ chat/ media/ notification/ moderation/ profile/
  platform/                shared building blocks: config, db, logging, apperr, outbox, mail, storage, ...
migrations/                numbered SQL files
docs/                      engineering standards, runbooks
```

Every module has the same files:

```text
internal/group/
  service.go               Service type: the module's public methods
  handlers.go              HTTP: API request -> Service call -> response
  errors.go                the module's error codes
  events.go                events it publishes; handlers for events it consumes
  queries.sql              its SQL
  internal/store/          sqlc code from queries.sql; the compiler stops other modules importing it
  *_test.go
```

| Rule | How |
| --- | --- |
| One deployable | One binary, one image |
| Modules follow business capabilities | The ten modules from the system design |
| Each module owns its data | **One Postgres schema per module** (`authn`, `groups`, `governance`, `post`, `chat`, `media`, `notification`, `moderation`; the shared support tables sit in `platform`; `authz` and `profile` own none; `group` uses `groups` because `group` is reserved). Queries always name the schema. Foreign keys across schemas are allowed. Only the owner reads or writes its schema |
| Small public API, the rest hidden | Exported `Service` methods, types, errors and event payloads are the contract; generated store code lives under the module's own `internal/`, so importing it from elsewhere does not compile |
| Talk only through the API or events | Direct call when the answer must be right now; outbox event when a short delay is fine |
| No shared data models | Modules pass ids and small types from the provider's public API, never another module's rows |
| Extractable | Callers depend on interfaces and events go through a queue, so a module can be swapped for a network client |

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Module shape | One flat package per module | Small and matches the module list | Layer folders (`handler/`, `service/`, `repository/`) per module |
| Data access | The sqlc store is the repository; no interface on top | Tests use a real database, so nothing to mock | Hand-written repository interfaces for mocks |
| Handlers | Thin: parse, call one Service method, respond | Rules in one place, reusable by the worker | Logic in handlers |
| Calls between modules | The provider defines its public API; the caller declares a small interface with only the methods it uses; `internal/app` wires the real service in | No import cycles; the caller depends on the minimum; marks where a network client would go | Importing concrete types everywhere |
| Same-transaction calls | Allowed only where the docs require atomicity (such as account deletion ending memberships); each case listed in the module's docs | It couples modules; these are the places that need a saga if split | Using it freely |
| Governance | Never imports Group, Post or Chat; modules register their actions (`group.rename`, `post.remove`) at startup | Keeps the engine generic | Governance knowing every module |
| Events | Names and payload types live in the publishing module | One owner per event | A shared events package |
| Shared code | In `platform` only once two or more modules need it; `platform` never imports a module; no `utils` or `common` | Small platform, one-way dependencies | — |
| Time | Clock injected (`now func() time.Time`) | Tests check cooldowns and limits without waiting | `time.Now()` directly |

**Checked by a test:** a module importing another module's internals fails to compile; an import test fails the build when `platform` imports a module or a module imports anything beyond its declared dependencies. Each module's SQL touching only its own schema is checked in review (schema names make it visible).

## 7. Database access and migrations

**Connecting**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Driver | `pgx/v5` with its pool | Fastest, most complete Go driver; sqlc supports it | `database/sql` + `lib/pq` (maintenance mode) |
| Address | API and worker: Neon's **pooled** address (PgBouncer). `sangh migrate`: the **direct** address, in its own setting `MIGRATOR_DATABASE_URL`, which the API never reads | Many short-lived Lambda instances would exhaust direct connections; migrations are one connection doing long work | Direct address for the app |
| TLS | Staging and production refuse an address without `sslmode=verify-full` | Weaker modes can fall back to plain text or accept any certificate | The driver's default |
| First connection | On the first query, never at startup | Starting up and `/healthz` must not wake Neon | Checking the database at startup |
| Pool size | 2 connections per Lambda instance | One request at a time per instance; the second covers work started inside it | Large pools |
| Pooler limits | No session features: no LISTEN/NOTIFY, no session advisory locks, no `SET`; row locks inside a transaction are fine | The pooler reassigns the connection after each transaction | — |
| Request deadline | 8 s in the API, then 503; checking an idle connection gets 1 s, a rollback 2 s | A connection that died silently must not hold the request until Lambda ends it at 10 s | Relying on `statement_timeout`, which a dead connection never triggers |
| Timeouts | `statement_timeout` 5 s, `lock_timeout` 3 s, `idle_in_transaction_session_timeout` 10 s, set on `sangh_app`; `sangh_migrator` has only the `lock_timeout`, because building an index can be slow. Migrations take a session lock, so two deploys at once take turns | Slow queries and stuck locks fail fast instead of piling up | No timeouts |

**Writing queries**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Query layer | **sqlc**: plain SQL in each module's `queries.sql`, compiled to typed Go | Full control over SQL and locking (governance needs it); errors caught at build time | ORMs (GORM, ent); untyped query builders (squirrel) |
| Dynamic queries | sqlc nullable parameters for optional filters; the rare truly dynamic query hand-written with pgx inside the module's store | Nearly everything stays typed | — |
| Generated code | Committed; CI fails if out of date | Builds without extra tools; changes visible in review | Generating at build time |

**Schema conventions** (database design kept, with two changes)

- Kept: UUID v7 ids made in Go, `timestamptz` in UTC, `deleted_at` soft deletes, snake_case, no `ON DELETE CASCADE`.
- **Change: `text` + `CHECK` instead of Postgres `ENUM` types.** Enum values can't be removed or renamed without rebuilding the type; a `CHECK` changes in one short migration. Unknown values are still refused.
- **Change: every constraint named explicitly** (`uq_users_handle`, `fk_posts_group`, `ck_users_status`). Error translation maps constraint names to error codes, so names must never be Postgres-generated. Prefixes: `pk_`, `uq_`, `fk_`, `ck_`, and `ix_<table>_<columns>` for other indexes; a test checks them.

**Database users**

| User | Can do | Used by |
| --- | --- | --- |
| `sangh_migrator` | Owns the schemas; create, alter, drop | `sangh migrate` only |
| `sangh_app` | Read and write data; no schema changes. **No DELETE on user-content tables**; DELETE only on technical tables: those the daily sweep cleans, and `authn.devices`, whose row logout removes | API and worker |

This enforces the soft-delete rule in the database: a bug cannot hard-delete user content. `deploy/postgres/roles.sql` creates both users; each migration grants what `sangh_app` may do with its tables. Tests connect as `sangh_app`, and one lists every table it may delete from.

**Migrations**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Tool | **goose**, SQL files embedded in the binary | Plain SQL; `sangh migrate up` runs wherever the image runs | golang-migrate; Atlas (heavier) |
| Numbering | Sequential, module in the name: `00001_authn_accounts.sql`, `00002_groups_core.sql` | Readable order; one developer rarely clashes | Timestamps |
| When they run | **Separate deploy step before** new code goes live: CI runs the image as `sangh migrate up` with the migrator user. Never on startup; in dev, run `make migrate` | Lambda instances must not race to migrate; a failed migration stops the deploy before new code is live | Migrating on startup |
| Compatibility | Every migration works with the code already running (expand, then contract). Rename = add column → write both → backfill → read new only → drop old later | Lambda rollbacks don't undo migrations | Breaking changes in one step |
| Rolling back | Down migrations exist for dev only; **refused in staging and production**. Mistakes are fixed with a new forward migration | Down migrations on live data can lose it | Relying on `migrate down` |
| Big indexes | `CREATE INDEX CONCURRENTLY`, in its own migration file (no transaction) | No table lock while building | — |

**Seed data:** `sangh seed` fills dev and staging with fake users, groups and posts; it refuses to run in production.

## 8. Transactions, concurrency and idempotency

**Transactions**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Who opens them | The Service method, through `db.InTx`; handlers never do; store functions accept a pool or a transaction | One place decides what is atomic; the worker reuses the same methods | Transactions in handlers; one transaction per request from middleware |
| Isolation | Read committed plus explicit `SELECT … FOR UPDATE` where a rule depends on what was read | Predictable; matches the database design's vote query | Serializable everywhere (retry storms) |
| Lock order | Group row first, then proposal, then membership and role rows, then anything else. The one exception is the idempotency key, claimed before them all; only repeats of the same request want it. The group row is the lock for everything in that group | A fixed order prevents deadlocks | Ad-hoc order |
| Deadlock retry | `InTx` reruns the function up to 3 times with jittered backoff on deadlock (40P01) or serialization (40001) errors only | Safe because nothing outside the database happens inside a transaction | No retry |
| Side effects | Never inside a transaction: no email, push, S3 or HTTP calls. Use the outbox (delay fine) or `tx.AfterCommit` (must be immediate, such as the login-code email) | A rollback can't undo a sent email; slow calls hold locks | Calls mid-transaction |
| Counters | One statement: `UPDATE … SET n = n + 1` | No lost updates | Read-modify-write in Go |
| Duplicate inserts | Unique constraint plus `ON CONFLICT`, or the unique error translated to 409. Never check then insert | Check-then-insert races | — |
| Concurrent edits | Group settings edits carry the `version` the client saw; a mismatch gives 409 `stale_version`. Single actions (votes, joins, posts) don't need it | Two admins editing at once would silently overwrite each other | Last write wins |

**Idempotency** (`Idempotency-Key` on signed-in create endpoints listed in the spec)

| Part | Choice | Why |
| --- | --- | --- |
| Storage | Key saved in the same transaction as the created thing | Both commit or neither; no half-done state |
| Concurrent duplicates | The second insert of the same key waits on the unique index, then returns the saved result; past the 3 s lock timeout it gets 409 `request_in_progress` | No "in progress" state needed |
| What's saved | The Service result as JSON, not the HTTP response | Services stay HTTP-free |
| Reused key, different request | A hash of the operation, path parameters and body is stored; a mismatch gives 422 `idempotency_key_reused` | Catches client bugs |
| Failures | Not saved (rolled back); a retry runs again | Nothing changed, so rerunning is safe |
| Rules | Scoped per user; 1–64 printable ASCII characters (the app sends a UUID); missing gives 400 `idempotency_key_required`, sent by request validation because the spec marks the header required; kept 24 h, removed by the sweep | Matches the docs |
| Scope | Create endpoints only; votes, joins and settings edits are naturally repeatable | — |
| Code | `idempotency.Run(ctx, tx, user, key, requestHash, fn)` in `platform` | One-line wrap per endpoint |

Schema change: `idempotency_keys` gains `request_hash`; `status` is dropped.

**Background work**

| Part | Choice | Why |
| --- | --- | --- |
| Outbox events | At-least-once delivery; the handler's database changes commit in the same transaction that marks the event done, so database effects happen once; push and email may rarely repeat | SQS can't deliver exactly once |
| Parallel workers | `FOR UPDATE NOWAIT` on the delivery row. A busy delivery is reported as failed, so SQS keeps its message | One handler never runs twice at the same time, and handlers of one event never wait for each other. A handler that calls an outside service (`outbox.Call`, topic 12) is the exception: it holds no lock, so it can |
| Scheduled jobs | Lock group, then proposal, then check it's still open; a repeat run does nothing | EventBridge can fire twice |

## 9. Authentication and sessions

**Tokens**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Access token | JWT, 15 minutes, HS256; claims `sub`, `sid`, `iss`, `aud`, `iat`, `exp`; 30 s clock leeway | One program signs and checks | RS256/EdDSA (switch at the microservice split, when other services verify) |
| Key rotation | Sign with `JWT_KEY`; verify with `JWT_KEY` or `JWT_KEY_PREVIOUS` | Rotation doesn't sign everyone out | Single key |
| Refresh token | `sessionId.secret`, 32 bytes: random at sign-in, then HMAC-SHA256 of the secret before it, with a key derived from `JWT_KEY`; only SHA-256 stored | Repeating a refresh gives the same token, so it does not matter which request is handled last; high entropy, so a plain hash is safe; a leak of the database gives no usable tokens | A random secret each time (a late first request would replace the token the app has); JWT refresh tokens (not revocable) |
| Rotation | New refresh token on every use; reuse of an old one ends the session | AUTH-06 | — |
| Weak-network grace | The previous token's hash is kept for 60 s; reuse inside that window gets the same new refresh token, later reuse ends the session; using it does not restart the 60 s; the app sends one refresh at a time | A lost refresh reply on weak 4G must not sign the user out | Strict reuse detection |
| Lifetime | Sliding: each refresh sets expiry to now + 30 days | Active users stay signed in; idle 30 days signs out | Fixed 30 days from sign-in |
| Per-request check | Every request loads session + user in one indexed query | Logout, suspension and deletion apply immediately; status and onboarding state are needed anyway | Stateless JWT (up to 15 min of stale access) |
| Transport | `Authorization: Bearer` only | No CSRF surface | Cookies |
| Errors | 401 `token_expired` → app refreshes; 401 `unauthenticated` → app shows sign-in | Clear client action | One code |
| On the phone | `flutter_secure_storage` | OS-encrypted | Shared preferences |

Schema: `sessions` keeps `previous_hash` with `rotated_at`, and gains a nullable `device_id`.

**Sign-in**

| Part | Choice |
| --- | --- |
| Google | ID token checked with `go-oidc` against Google's keys, RS256 only: issuer, expiry, audience (our client ids), nonce. `email_verified` decides whether the email may link |
| Apple | Identity token checked against Apple's keys (audience = bundle id), nonce; authorization code exchanged for a refresh token before the transaction, stored AES-GCM encrypted, revoked on deletion (AUTH-10). Without the refresh token nobody is signed in: 503 `provider_unavailable` if Apple fails, 400 `invalid_code` if it refuses the code |
| Provider not set up | The server starts, and that sign-in answers 503 `provider_unavailable`. Half of Apple's settings is a startup error |
| Name and photo | Saved from the provider only on a new account, to fill in onboarding; never over what an account has. A Google photo is saved as a link, only if it is https on `googleusercontent.com` |
| Nonce | The app generates a random nonce, the provider embeds its hash, the server checks it (lowercase hex SHA-256); spec adds `nonce` to both requests |
| Email code | 6 digits, 10 min, single use, cancelled after 5 wrong tries, HMAC with a key derived from `JWT_KEY` (changing it only cancels codes already sent); a new code cancels the old one; resend after 30 s; 5 per email and 200 per IP per hour (topic 13); same reply whether or not the account exists. Sent during the request, not through the outbox, which would store the code as plain text; if sending fails, the answer is 503 and the hourly limit does not count it. The code is deleted only if the email was certainly not sent; after a timeout it may still arrive |
| One account per email | Signing in by any method with a verified email already in use signs into that account and links the new identity to it (AUTH-09). Unverified emails never link. Apple "Hide my email" relay addresses match nothing, so they create a new account |
| Deletion | One transaction sets `status` and `deleted_at`, ends all sessions, deletes all devices and saves `user.deleted`. Handle, name, age, `onboarded_at` and the 30-day handle wait stay, so a restored account needs no onboarding |
| Apple after deletion | A background job revokes the Apple refresh token and then clears it, so deletion never waits for Apple. Before each token it checks that the account is still deleted. If the user comes back while Apple is being asked about one (at most 3 s), only that token is cleared, never a newer one. Every answer but 200 keeps the token and is retried |
| Status | Suspended: sign-in refused (403 `account_suspended`); sessions ended (their requests get 401 `unauthenticated`). Deleted: sign-in restores with `restored: true` |
| Onboarding gate | Until age, handle and name are all set, only these work: `GET` and `PATCH /me`, `DELETE /me/photo`, `POST /me/deletion`, `GET /handles/{handle}/available`, `POST /onboarding/age` and logout. Any other operation that needs a session answers 403 `onboarding_required`, so a new one is closed unless it is added to `beforeOnboarding` in `authn`. Checked with the session, in the same query |
| Onboarding done | The steps come in any order. `onboarded_at` is set once, in the transaction of the last step |
| Logout | Ends the session and deletes the device row linked to it, so the phone stops receiving pushes |
| Review account | If `REVIEW_ACCOUNT_EMAIL` and secret `REVIEW_ACCOUNT_CODE` are set, that email accepts that fixed 6-digit code and no email is sent. The rest is the same: the code must be asked for, lasts 10 minutes and allows 5 wrong tries, and rate limits still apply |

**Handles and devices**

| Part | Choice |
| --- | --- |
| Format | 3 to 20 of `a-z`, `0-9`, underscore and dot; no dot at the start or end, and no two in a row. Trimmed and lowercased first. The database checks only the characters and the length |
| Reserved | Names that could pass for us or clash with links and routes, listed in `authn/handles.go`. Dots and underscores are ignored, so `s.upport` is refused too |
| Answers | The availability check gives `valid: false` for a bad format, and `available: false` for a reserved or taken handle; the user's own counts as available. `PATCH /me` gives 400 `invalid_input` and 409 `handle_taken` |
| Changing | Choosing a handle during onboarding is not a change. After it, the first change is free at once, and each change starts a 30-day wait (422 `handle_change_too_soon`). The same handle again is not a change |
| Old handles | Free for others at once. A deleted account keeps its handle |
| Devices | Registering links the device to the session, and to no other, so it goes when the session that registered it last ends. The sweep deletes devices of expired sessions. Only the phone knows its push token, so the phone goes to the last user and device id that sent it. Another user's device id with a different token is refused (403 `forbidden`), and the app then makes a new id |

## 10. Authorization

**Doc conflict settled:** the role catalogue lives in `authz`, not Group. Group stores who holds which role (`role_assignments`); `authz` owns what each role may do. (The database design's line "a versioned file in the Group module" needs updating.)

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Shape | Pure functions, no database; callers load the facts (membership, active role keys, muted, following; group privacy, structure, restrictions, status; post privacy when posted, audience, status) and pass them in | Table tests across every viewer × privacy × structure without a database | `authz` reading other modules' tables |
| Permissions | Typed constants (`post.create`, `member.invite`, `role.assign`, `moderate`, `chat.send`, …) | Compiler catches typos | Loose strings |
| Role catalogue | Go file: structure → roles → name, seats, permissions; `CatalogueVersion`; snapshot test fails on any change | Versioned and reviewable | A table |
| Effective permissions | Union of active roles' permissions (default Member if none), minus the group's `restrictions`; role names never grant anything | ROLE-09 | Role-name checks |
| Where checked | First step of every Service method, using the principal | Middleware can't know the target group; the worker reuses Service methods | Route middleware |
| Writes | Facts loaded inside the transaction after locking the group row | A just-removed role can't be used | Check before the transaction |
| App hints | `my_permissions` from the same function | Buttons and server can't disagree | Separate logic |
| Signed photo links | `authz` approves the viewer before signing | SAFE-07 | — |
| Lists | Visibility filtered in SQL; an **agreement test** builds every combination (member/follower/outsider × Public/Private/Hidden × posted-while-public × audience × deleted/held) and checks the SQL list equals what the Go rule allows | Pagination needs SQL filtering; the test stops the two copies drifting | Filtering in Go |

**Refusals**

| Situation | Response |
| --- | --- |
| Viewer may not know it exists (Hidden group, unreadable post, chat they're not in) | 404 `not_found` |
| Visible but not allowed | 403 with a specific code: `permission_denied`, `chat_off`, `muted` |
| Needs a vote or notice | 202 with a proposal (not a refusal) |

**Staff access:** no staff role or admin API. Suspend and restore are commands (`sangh admin suspend <handle>`, `sangh admin restore <handle>`) run as one-off tasks with AWS access; each run writes an audit line.

**No policy engine (Casbin rejected).** Casbin still needs the facts, keeps its own copy of role assignments (`casbin_rule`) that must stay in sync with `role_assignments` and goes stale in per-instance Lambda memory, expresses our attribute rules as untyped strings, and can't produce SQL filters for lists. Revisit only if non-developers must change rules without a deploy or several services share rules; then prefer OpenFGA (relationship-based, answers list queries).

**Ready for custom roles (v2).** Permissions stay fixed in code forever, because code enforces each one. Roles are only a name plus a permission set. `authz` turns role keys into permissions through a small role-resolver interface: v1 reads only the Go catalogue; v2 also reads a `group_roles` table, with custom keys like `custom:<id>` in `role_assignments`. Nothing else changes. New structures stay in code because they carry voting behaviour. When custom roles land, the docs' "roles are not a table" rule must be updated for them.

## 11. API conventions

The mobile app is the only client, and its old versions stay installed for months, so the rules are built around supported app versions, not URL versions.

**Versioning**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Core rule | The server supports every app version at or above the minimum; nothing may break for a supported version | The real promise of a mobile backend | "Breaking changes go to `/v2`" (the API doc) |
| No version in the URL | Paths have no prefix: `https://api.{domain}/groups`. A full redesign would use a new host (`api2.{domain}`) | One API, kept compatible; a prefix next to header-based version checks would confuse developers | `/v1` prefix |
| Breaking changes | Expand, then contract: add the new field or endpoint → ship the app → watch `X-App-Version` in logs → raise the minimum → remove the old one | No parallel API trees | Copying the API |
| Change rules | New request fields optional; new response fields fine; removing or renaming a response field, or making a request field required, is breaking; new enum values fine (apps treat unknown as "unknown") | Not a judgement call each time | — |
| Automatic check | `oasdiff` in api-spec CI fails on breaking changes unless part of a planned contract step | Protects old apps | Review only |
| Spec version | Semver: minor for additions, major only when a contract step removes something. Before 1.0.0, a removal is a minor version | Matches the rules | — |
| App version | The app sends `X-App-Version` and `X-Platform` on every request. This identifies the build, it is **not** API versioning. Both are logged | Minimum-version enforcement; see what's in use | — |
| Updates | Public `GET /app-config` at app start returns `min_version` and `latest_version` per platform: below latest → dismissible "update available"; below minimum → blocking screen. Backstop: any request from below the minimum gets 426 `app_update_required`, except on `/healthz` and `/app-config`. Minimums are settings, changeable without a deploy. Feature flags can be added when there is a feature to switch off | Soft nudge first; an old app must still be able to read `/app-config` | Hard block only |

**Contract workflow and spec style**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Spec location | `api-spec` repo, tagged; the backend keeps `api/openapi.yaml` + `api/SPEC_VERSION`; `make spec V=vX.Y.Z` fetches a tag; CI checks the copy matches | No network or submodules at build; changes reviewed as diffs | Git submodule; Go module |
| Naming | operationId `camelCase` verbs; one tag per module; `additionalProperties: false` on request schemas only, because responses must be able to gain fields; example on every response; Redocly lint | Readable generated code; examples double as mocks | — |
| Dart-friendly | Every schema named (no inline objects); no `allOf`/`oneOf`/`anyOf`, flat schemas even with repetition; unions as one object with a `kind` field and nullable per-kind fields; the Dart client is generated and compiled in api-spec CI | openapi-generator's Dart output is weak at polymorphism; `kind` unions survive unknown values | Polymorphic schemas |

**Shape of data**

| Part | Choice | Why |
| --- | --- | --- |
| Format | JSON, `snake_case`, UUID ids | Matches Postgres; Dart generator maps to camelCase |
| Times | UTC with milliseconds: `2026-12-03T10:00:00.123Z` | One fixed format |
| Empty fields | Always present, `null` when empty | Simple Dart models |
| PATCH | Absent = unchanged; `null` is rejected. An empty string clears a text; anything else that can be removed has its own `DELETE` | The generated Dart client leaves out `null` fields, so the server would never see them |
| Wrapping | Single items named (`{group}`); lists `{items, next_cursor}`; chat sync keeps its own change-feed shape | Room to add fields alongside |
| Enums | Lowercase `snake_case`; the app handles unknown values | New values aren't breaking |
| Text lengths | Characters, after trim and NFC | Hindi and emoji count correctly |

**Endpoint changes from the API doc**

| Doc | Now | Why |
| --- | --- | --- |
| `GET /search?type=groups\|people` | `GET /search/groups`, `GET /search/people` | One response type per endpoint, no union |
| `DELETE /me {confirm}`, `DELETE /groups/{id} {confirm_name}` | `POST /me/deletion {confirm}`, `POST /groups/{id}/deletion {confirm_name}` | DELETE bodies have no defined meaning and get dropped; plain DELETE stays for body-less removals |
| `PATCH /groups/{id}` with exactly one of eight fields (422 `one_change_at_a_time`) | One endpoint per setting: `PUT /groups/{id}/name`, `/privacy`, `/chat-mode`, … each with a typed body including `version` | The spec can express it; maps one-to-one to governance actions; the 422 disappears |
| `SignInResponse` as `allOf` | One flat object | Dart-friendly |
| `PATCH /me` with `photo_media_id: null` | `DELETE /me/photo` | The Dart client cannot send `null` |

**Pagination:** keyset; the cursor is versioned base64url JSON of the last item's sort key and id; 20 per page, max 50; bad cursor → 400 `invalid_cursor`; not signed, because visibility is filtered in SQL.

**HTTP details**

| Part | Choice |
| --- | --- |
| Request id | A UUIDv7 made by the server, as `X-Request-Id` on every response and as `request_id` in error bodies. An id sent by the client is ignored, because it could be repeated or faked |
| Caching | `Cache-Control: no-store` on all API responses |
| Compression | CloudFront (gzip/brotli) |
| CORS | None |
| Language | Error `message` in English for logs and fallback; the app shows translated text by `code` |
| Retiring | `Deprecation` and `Sunset` headers, then removal through the expand/contract steps |

## 12. Background jobs and scheduling

From the docs: outbox in the same transaction, SQS, a separate `sangh-worker` Lambda, one EventBridge schedule per deadline, never polling the database, a daily sweep.

**Events**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Names | `thing.past_verb` (`post.created`, `user.deleted`, `proposal.passed`) | Readable; the publishing module owns them | — |
| Payload | Ids plus a version (`{"v":1,"post_id":…}`); handlers load current state | No stale copies, no personal data in the outbox | Full snapshots |
| Queue | SQS standard with a dead-letter queue | Cheap; order not needed | FIFO |
| Order | Handlers never rely on order; they check current state | Standard queues and retries reorder | — |

**One event, many jobs**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Storage | `outbox` stores each event **once**. `outbox_deliveries` (PK `event_id` + `handler`; `attempts`, `last_error`, `done_at`, `failed_at`) has one row per registered handler, saved with the event | The outbox is a true record of what happened; who reacts is tracked separately | One outbox row per job; one handler run for all jobs |
| Dispatch | After commit, one SQS message per registered handler: `{event_id, handler}` | Each job retries and fails on its own; a broken push sender doesn't repeat or block photo moves | One message per event |
| Run once | The handler's database changes and its `done_at` commit in one transaction; a repeat message finds it done and skips | Database effects happen once | — |
| Calls to outside services | Not inside that transaction (topic 8). The second kind of handler, `outbox.Call`, runs outside any transaction, and its delivery is marked done afterwards. It gets the same retries, time limit and log lines. Nothing stops two messages from running it at once, so a repeat must do no harm. If one is given up while it runs and then succeeds, it counts as done | A push or email may rarely repeat, but holds no locks | Keeping the row locked during the call |
| Done | An event is done when none of its deliveries is unfinished. The daily sweep resends unfinished ones after 15 minutes, and gives up (`failed_at`, alert) when the event is 7 days old | Nothing is lost, and nothing is resent for ever | — |
| New subscribers | Registering a handler is enough; it gets events from then on, not older ones | Maps onto SNS or Kafka later | — |

**Retries and failures**

| Part | Choice | Why |
| --- | --- | --- |
| Temporary (network, FCM 5xx) | Reported in the batch response; SQS retries after 30 s, 2 min, 8 min and 30 min, set by the worker per message; 5 tries, then the dead-letter queue and an alert | Built-in retry |
| Panic, or a handler this build does not know | Treated as temporary | Runs once the bug is fixed or the deploy is finished |
| Permanent (bad payload, a saved token that is damaged) | Not retried: delivery marked `failed_at` with the error; alert | Retrying can't help and hides bugs |
| Our own settings are missing or refused (Apple's `invalid_client` or `invalid_grant`, a key that is not set) | Treated as temporary, so it alerts after 5 tries, and the sweep keeps trying for 7 days | Runs by itself once someone corrects the settings |
| Target already gone | A push for a deleted post does nothing and counts as success | Normal with reordering |
| Time limits | 10 s per handler, 50 s per batch; messages not reached are logged and reported as failed | Lambda ends the worker at 60 s |
| Batches | 5 messages per run, partial failure reporting | One bad message doesn't retry the others; 5 × 10 s fits the time limit |
| Concurrency | At most 5 workers at once, through the SQS trigger's maximum-concurrency setting (see topic 19) | Bursts can't exhaust Neon connections |
| Large fan-out | Pushes split into child tasks of 500 devices | Pieces retry alone, stay inside the timeout |

**Deadlines**

| Part | Choice | Why |
| --- | --- | --- |
| Lazy expiry | Mutes, role offers (7 days), invites, login codes are timestamps checked on read; no jobs | Nothing must happen at expiry |
| Schedules | Only when something must happen: closing a vote, applying a 48-hour notice | — |
| Target | EventBridge Scheduler sends `{"task":"proposal.close","id":…}` to SQS | Same retries, DLQ and alerts as every job |
| Creation | The `proposal.opened` handler creates the schedule (never inside the transaction) | No orphan schedules after a rollback |
| Repeat-safe | Named `proposal-<id>`; deletes itself after running; early close deletes it | No leftovers |
| Safety net | Any read or vote on an expired proposal closes it first (docs) | No stale votes |

**Recurring:** daily sweep at 03:00 IST (Scheduler sends `{"task":"sweep.daily"}` → SQS → worker; each module adds a step for its own tables); warm-up every 5 minutes (directly to the API, skipping the database).

**Local and tests:** with no `QUEUE_URL`, handlers run in-process right after the commit, once; the sweep retries failures. Staging and production refuse to start without it.

## 13. Rate limiting

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Reads | **Not counted** (except search and the handle check) | Counting makes every GET a database write; cost is capped by API Lambda concurrency, content needs sign-in and membership; AWS WAF rate rules at CloudFront later if abuse appears | 300 reads/min in Postgres (API doc) |
| Refresh | `/auth/refresh` is not counted | Refusing a made-up token is one indexed read, and counting it would be a write; the lock on the session makes its refreshes take turns | A limit per IP (carrier NAT) or per session |
| IP limits | High, backstop only; IPv6 grouped by /64 | Carrier NAT puts thousands of Indian mobile users behind one IP; a /64 is one device or home | Tight per-IP limits |
| Storage | `rate_limits` as an `UNLOGGED` table | Much cheaper writes; losing counters on a crash or compute restart is acceptable for ≤ 24 h windows | Logged table; Redis |
| Method | Fixed window (minute, hour, UTC day), one `INSERT … ON CONFLICT DO UPDATE … RETURNING count` | One statement; boundary bursts harmless at these levels | Sliding window, token bucket |
| Where | Generic write limit as middleware on every non-GET route, after validation, so a bad request costs no database write; it skips requests without a user; specific limits inside the Service | Generic can't be forgotten; specific depend on context | All in middleware |
| Transaction | Counted in its own statement before the main transaction | Failed attempts still count | Inside the transaction |
| Response | 429 `rate_limited`, `Retry-After` seconds, `details: {limit, window}` | The app can say when to retry | — |
| Config | Named rules in one Go file, overridable in tests | One place to tune | Scattered numbers |
| Cleanup | Daily sweep deletes windows older than 24 h | Docs | — |

| Action | Per user / email | Per IP (backstop) |
| --- | --- | --- |
| Any write | 60/min | — |
| Email login code | 5/hour per email | 200/hour |
| Code verify | 5 wrong tries per code (on the code row) | 300/hour |
| Google or Apple sign-in | — | 300/hour |
| Search | 30/min | — |
| Handle check | 60/min | — |
| Invite links | 10/hour | — |
| Personal invites | 30/day | — |
| Proposals | 20/day | — |
| Other reads | Not counted | — |

## 14. Testing

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Database | Real Postgres, never mocked: each test gets its own database cloned from a migrated template (the `postgres-test` service in Docker Compose, the same locally and in CI) | Most risk is in SQL, locks, constraints and privacy filters, which mocks can't exercise. Cost: Docker | Mocked store; SQLite; one shared test database; testcontainers (about 50 more modules, and a container per test package) |
| External services | In-memory fakes behind interfaces (Mailer, Push, S3 presigner, Scheduler) recording calls; `authn/authntest` signs Google and Apple test JWTs and answers the server's requests to them in-process | Fast, offline, deterministic; token checks still run | Real providers; HTTP mocking libraries |
| Real providers | Manual checks on staging plus a post-deploy smoke test | — | — |
| Time | Injected clock, advanced in tests | Cooldowns and notices tested instantly | `time.Sleep` |
| Parallel | `t.Parallel()` everywhere | Fast; exposes shared state | Sequential |
| Race detector | `go test -race` in CI | Catches data races | — |
| Assertions | `testify/require` | Short, readable, stops at first failure | Plain `if`; Ginkgo |
| Test data | Per-module builders (`testkit.User(t)`, `testkit.Group(t, …)`) that go through Service methods | Data obeys real rules and module ownership | SQL fixtures |
| Coverage | Measured and shown, no percentage gate; `authz` and `governance` reviewed by hand | Gates reward useless tests | 80 % gate |
| Flaky tests | A bug: fixed or deleted; no CI retries | Retries hide races | Retrying |

| Kind | What |
| --- | --- |
| Unit | Pure logic: `authz` table tests across every combination, governance routing, handle and invite code rules, role catalogue snapshot (no Docker) |
| Service | Service methods against real Postgres: rules, transactions, events written |
| API | Full HTTP stack in-process; every response validated against the spec |
| Spec coverage | A full run of `internal/app` fails if any operationId has no API test that gets a success answer |
| Concurrency | Many goroutines released at once (simultaneous votes, last seat, vote vs schedule); invariants checked: seats never exceeded, one result, no deadlock |
| Visibility agreement | SQL list filters equal the Go rule for every combination (topic 10) |
| Fuzz | Cursors, invite codes, handles, refresh tokens; short runs in CI |
| Migrations | Up from empty, down, up again; generated code up to date |
| Load | k6 on feed and chat sync against staging before the beta and big releases |

| Command | Runs |
| --- | --- |
| `make test` | Everything (needs Docker) |
| `make test-unit` | Fast tests only (`-short`) |
| `go test ./internal/authn -run TestRefresh` | One test |
| `make load` | k6 against staging |

## 15. Observability

Within the budget: CloudWatch free tier (10 custom metrics, 10 alarms, 3 dashboards).

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Built-in metrics | Lambda (invocations, errors, duration, throttles, concurrency), SQS depth and age, SES bounce and complaint rates | Free | — |
| Custom metrics | Embedded Metric Format log lines: requests by status class, latency, permanently failed jobs, stuck events | No SDK or API calls; inside the free 10 | Prometheus/Grafana; CloudWatch API |
| Product numbers | SQL on `usage_events` | Analytics, not monitoring | — |
| Latency alert | Target p95 300 ms on the dashboard; **alert at p95 > 1 s for 15 min** | Lambda cold starts and Neon wake-ups each add 300–600 ms; a 300 ms alarm would fire constantly at beta traffic | Alarm at 300 ms (docs) |
| Tracing | None until the microservice split; request id in logs links a request to its jobs | One process; OTel adds 100–200 ms cold start | OpenTelemetry, X-Ray now |
| Backend errors | CloudWatch only: stack traces in 5xx/panic logs; saved Logs Insights queries group by code and location | One place; no user data leaves AWS | Sentry (add later if needed) |
| App crashes | Firebase Crashlytics | Free; Firebase already used | Sentry for Flutter |
| Version | Every log line has `version` (git commit) | Match spikes to deploys | — |
| As code | Dashboard, alarms and saved queries in Terraform | Reviewed and reproducible | Console clicks |
| Runbooks | One per alarm in `docs/runbooks/` | Know what to check first | — |

**Alarms** (CloudWatch → SNS → email)

| Alarm | Fires when |
| --- | --- |
| API errors | 5xx > 1% of requests over 5 min |
| API latency | p95 > 1 s for 15 min |
| Dead-letter queue | Any message |
| Failed jobs | Any permanent job failure |
| Stuck events | An event could not be queued (logged at once), or the daily sweep found one undelivered for > 15 min. Nothing checks in between, because that would keep Neon awake |
| Throttles | Any Lambda throttle |
| SES health | Bounces > 2% or complaints > 0.05% (AWS pauses at 5% / 0.1%) |
| Neon usage | 70 CU-hours this month (daily sweep reads Neon's API and writes a metric) |
| AWS budget | 80% and 100% (AWS Budgets) |

**Health checks:** `GET /healthz` checks nothing and returns the version (warm-up, uptime); `GET /internal/health/deep` checks the database and that the migration version matches the build (post-deploy smoke test).

## 16. Security

Already covered elsewhere: tokens and sessions (9), authorization (10), validation (5), secrets in SSM (2), log redaction (3), rate limits (13).

**Network**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| API entry | Only through CloudFront; the function URL rejects requests without the origin secret in `X-Origin-Secret`, except `/healthz` and `/internal/health/deep`; `ORIGIN_SECRET_PREVIOUS` is also accepted during rotation. `CloudFront-Viewer-Address` is believed only after this check | No bypassing CloudFront | CloudFront OAC with IAM auth (POST/PUT clients must send a body SHA-256 header) |
| Internal routes | `/internal/health/deep` needs its own secret in `X-Internal-Secret`. Without it, or with an `X-Origin-Secret` header (so through CloudFront), the answer is 404. No secret set means nobody gets in | The smoke test runs on GitHub, outside AWS, and calls the function URL | The origin secret: CloudFront adds it to every outside request |
| Worker | No public address; invoked only by SQS and Scheduler | — | — |
| TLS | TLS 1.2+ at CloudFront; HSTS on web pages | Standard | — |
| App certificate pinning | None | AWS certificate rotation would lock out installed apps | Pinning |

**Data**

| Part | Choice | Why |
| --- | --- | --- |
| At rest | Neon and S3 default encryption; Apple refresh tokens AES-GCM encrypted in code with a key id in front for rotation. The key is `APPLE_TOKEN_KEY`, not derived from `JWT_KEY`, because the tokens outlive any signing key; `APPLE_TOKEN_KEY_PREVIOUS` still decrypts | Extra protection for the most sensitive token |
| Login codes | Store an HMAC of the email, not the email | A leak doesn't reveal who is signing in |
| Human access | Only CI's migrator changes production schemas; `sangh_readonly` role for rare, logged debugging | No hand edits of production data |
| Comparisons | Constant-time for codes, token hashes, origin secret | Timing attacks |
| JWT | HS256 only (algorithm pinned) | Algorithm confusion |

**Uploads**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Method | Presigned POST with a policy enforcing content type and max size (10 MB) | S3 refuses oversized files | Presigned PUT (no size limit) |
| Checking | Worker sniffs the real type from the first bytes; rejects files with GPS data | Clients can lie | — |
| Re-encoding | Every image re-encoded when resized | Strips payloads and metadata | — |
| Server-side fetches | Only Google profile photos, from an allowlist of Google hosts | SSRF | — |

**Code and supply chain** (public repos)

| Part | Choice |
| --- | --- |
| Secret leaks | gitleaks pre-commit and in CI; GitHub secret scanning with push protection |
| Dependencies | `govulncheck` in CI; Dependabot weekly |
| Static checks | `golangci-lint` with `gosec`; SQL only through sqlc |
| CI to AWS | GitHub OIDC, short-lived credentials, no stored keys |
| Actions | Third-party actions pinned to commit hashes |
| `main` | Protected: pull requests with CI passing |
| Container | Distroless, non-root; ECR scanning |
| IAM | One least-privilege role per function |

**Web pages and disclosure:** invite pages use escaped output, a strict CSP and no third-party scripts, and show no name or photo for Hidden groups; API responses send `nosniff` and `no-store`; `SECURITY.md` in each repo and `/.well-known/security.txt` on the domain.

## 17. Developer tooling

**Local**

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Services | docker-compose with Postgres; an S3-compatible store joins in Phase 3 (MinIO was the first choice; check it still publishes images) | Presigned POST uploads must work locally as on S3 | LocalStack; a real dev bucket |
| Postgres | 18 everywhere: compose, tests, Neon | Same behaviour in every environment | Mixed versions (tests used 16) |
| Queue, schedules, email, push | In-process; emails and pushes printed to the log | No AWS needed | — |
| Signing in | Email code shown in the log; `make token EMAIL=…` prints an access token, creating the account if needed; dev only | No Google/Apple setup for daily work | — |
| Hot reload | air | Fast feedback | Manual restarts |

**Pinned tools:** oapi-codegen and air through the `go.mod` `tool` directive (`go tool …`); goose as a library only, because its command would add over 60 modules, so `make migrate-new` is a few lines of shell; sqlc and golangci-lint as pinned Docker images via the Makefile; Go through the `toolchain` line.

**Makefile** (CI runs the same targets): `setup`, `up`/`down`, `dev`, `gen`, `gen-check`, `migrate-new NAME=…`, `migrate`, `seed`, `token`, `keys`, `spec V=…`, `lint`, `fmt`, `test`, `test-unit`, and `check` (everything CI runs).

**Code checks**

| Part | Choice | Not chosen |
| --- | --- | --- |
| Formatting | gofumpt + goimports via golangci-lint | gofmt only |
| Linters | errcheck, govet, staticcheck, gosec, errorlint, noctx, bodyclose, sqlclosecheck, contextcheck, exhaustive, forbidigo | Everything enabled |
| forbidigo | Forbids `time.Now()` outside the clock package, `fmt.Print*` and `log` (use slog), `os.Getenv` outside config, `panic` outside `main` — earlier topics become build failures | Review only |
| Git hooks | lefthook: format, gitleaks, lint on staged files | pre-commit (Python); none |

**Git workflow:** trunk-based, short branches, pull requests, squash merge; Conventional Commits (`feat(group): …`, `fix(authn): …`) so release notes can be generated.

**Also:** `.editorconfig`, `.env.example`, `CLAUDE.md` with these commands, README with `make setup && make up && make migrate && make dev`.

## 18. CI/CD and releases

**Branches and environments**

```
feature branch ──PR──▶ staging ──PR──▶ main
                         │                │
                   deploys staging   deploys production
```

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Environments by branch | `staging` branch → staging; `main` branch → production | Simple: what's on a branch is what runs there | Merge to `main` → staging plus release tags; feature flags |
| Feature → `staging` | Pull request, CI green, squash merge | One commit per change | — |
| `staging` → `main` | Pull request = the release and the approval; **merge commit, never squash** | Squashing makes the branches drift and conflict | Extra approval click |
| Selective release | Not supported: merging `staging` releases everything on it; unready work stays out of `staging` | Simplicity at this size | Feature flags; cherry-picking |
| Hotfix | Branch off `main` → PR into `main` → deploy → merge `main` back into `staging` | Keeps branches aligned | — |
| Versions | release-please on `main`: changelog and version from Conventional Commits | No manual bumps | Hand tagging |

**Pull request checks:** `make check` (format, lint, generated code current, spec copy matches `SPEC_VERSION`, tests with `-race`, govulncheck, gitleaks) and a Docker build without push. Required before merge.

**Deploy steps** (both environments, one at a time per environment via a GitHub concurrency group)

1. Build the image (or reuse it, below), push to ECR.
2. Migrate: the CI runner runs the image as `sangh migrate up` with the migrator user (credentials from SSM via OIDC).
3. Point both Lambdas at the image, publish a version, move the `live` alias.
4. Smoke test: deep health check plus one signed-in request with the review account.
5. Watch the error alarm for 10 minutes; on smoke failure or alarm, move the alias back automatically.

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Same image in production | Images are labelled with the git tree hash; production reuses the image that ran on staging when `main`'s code is identical, and stops otherwise | What was tested is what ships | Rebuilding for production |
| Manual rollback | `make rollback ENV=…` moves the alias back; migrations stay (backward compatible) | Seconds to undo | — |
| Infrastructure vs code | Terraform owns infrastructure and ignores the live image; CI deploys images with the AWS CLI | Code deploys don't need infrastructure permissions | Terraform apply per deploy |
| Migrations run from | The CI runner | Neon reachable over TLS; nothing extra to build | Migration Lambda; ECS task |
| CPU | arm64 (Graviton), built on GitHub's free arm64 runners | ~20% cheaper; native builds | x86 |
| Image | Multi-stage → distroless, non-root, Lambda Web Adapter | Small and safe | — |
| Staging reset | `make staging-reset` rebuilds the staging database, migrates and reseeds | Staging never holds real data | — |

**Across repos:** api-spec CI lints, runs oasdiff and compiles the generated Dart client; an app release may only use spec versions already live on the production backend (backend first, then app); mobile build and store release are set up with the mobile repo.

## 19. Infrastructure (Terraform)

| Part | Choice | Why | Not chosen |
| --- | --- | --- | --- |
| Repo | `sangh-infra`, its own repo, started now | Infrastructure outlives the monolith; app code and AWS permissions stay apart | `infra/` in monolith-backend |
| Tool | Terraform | Named in the docs; most help available | OpenTofu; CDK; console clicks |
| State | S3 bucket, versioned and encrypted, S3 native locking (`use_lockfile`, Terraform 1.10+) | No DynamoDB needed | Terraform Cloud; local state |
| Bootstrap | `bootstrap/` (state bucket, GitHub OIDC) applied once by hand | The only manual apply | — |
| Environments | One folder and state per environment, both calling one module | Can't apply to the wrong environment by forgetting a switch | Workspaces |

```
sangh-infra/
  bootstrap/        state bucket, GitHub OIDC
  global/           ECR, Route 53 zone, SES domain, AWS budget
  modules/sangh/    2 Lambdas, SQS + DLQ, Scheduler, CloudFront, 2 S3 buckets, IAM, alarms, dashboard
  envs/staging/     module with staging settings; own state
  envs/production/  module with production settings; own state
```

**Outside Terraform**

| Thing | How | Why |
| --- | --- | --- |
| Secret values | `make secrets ENV=…` writes SSM; Terraform only grants read on `/sangh/<env>/*` | Secrets never in state |
| Neon | Created by hand once, written down in a runbook; roles and grants by a setup script | Community provider; a recreate bug would destroy the database |
| Firebase | Console | No useful provider |
| Live Lambda image | CI deploys it; Terraform ignores it | Topic 18 |

**Settings**

| Part | Choice |
| --- | --- |
| Region | ap-southeast-1 (next to Neon, which has no Mumbai region); us-east-1 only for the CloudFront certificate |
| API Lambda | arm64, 512 MB, 10 s timeout |
| Worker Lambda | arm64, 512 MB, 60 s timeout; at most 5 at once via the SQS trigger's maximum concurrency (new accounts allow only 10 concurrent Lambdas and no reserved concurrency) |
| API cost cap | Reserved concurrency once AWS raises the account limit (early request in the docs) |
| API entry | CloudFront → Lambda function URL |
| DNS | Route 53; certificates validated automatically |
| Logs | 7 days staging, 30 days production |
| Tags | `app`, `env`, `managed_by=terraform` on everything |

**Infra CI:** pull request runs `terraform fmt`, validate, tflint and posts plans for both environments as a comment; merge to `main` applies staging, then production. One `main` branch only.
