# Tasks

One task per session, one pull request per task. The order follows the roadmap: each phase is built backend first, then app, and ends with a demo on a real phone.

**To start a session:** "Start task B2".

## How each task runs

1. **Agree.** Claude explains the task, the files involved and any open choice. No code until Suraj agrees.
2. **Build.** Code and tests, for this task only. Anything extra that turns up becomes a new line in this file.
3. **Walk through.** Claude explains the code; Suraj runs it and asks questions.
4. **Review and merge.** Tick the task here in its own pull request, never in a separate one. Review the pull request, fix, merge.

If a task grows too big to review in one sitting, split it.

## The draft code

The `draft` branch holds the first version of the backend, written before the standards were agreed. It is reference only and is never merged. Each task copies the piece it needs, corrects it to [engineering-standards.md](engineering-standards.md) and adds tests. View a file with `git show draft:internal/platform/config/config.go`. Delete the branch after B11b, once nothing in it is needed.

"Topics" below are sections of the engineering standards.

## Phase 1: Foundation and accounts

### Backend foundation

| Done | Task | Scope | Topics | Done when |
| --- | --- | --- | --- | --- |
| [x] | **B1 Repo setup** | Go module, Makefile, Docker Compose (Postgres 17), linters, git hooks, CI checks, `CLAUDE.md`, README, `staging` and `main` branches | 17, 18 | `make up` and `make check` pass locally and in CI |
| [x] | **B2 Config and logging** | Typed config, `.env.example`, SSM loading, secret type; slog with redaction and request fields | 1, 2, 3 | A bad config lists every problem; tests prove secrets are never printed |
| [x] | **B3 Errors and HTTP server** | `apperr` kinds, error response with request id, middleware, `/healthz`, clean shutdown | 3, 4, 11, 15 | `/healthz` answers locally; a panic gives a 500 with a request id that finds its log line |
| [x] | **B4 Database** | pgx pool, `InTx` with deadlock retry, `sangh migrate`, one schema per module, named constraints, database users, sqlc, test database setup, `GET /internal/health/deep` (database reachable, migration version matches the build; not reachable from outside) | 7, 8, 14, 15 | Migrations run up, down, up; the app user cannot delete user content |
| [x] | **B5 API spec and validation** | In `api-spec`: remove `/v1`, add `nonce`, `POST /me/deletion`, `GET /app-config`, flat responses, `oasdiff`, Dart client check. In the backend: `make spec`, generated types, request validation, minimum app version check (426), `operation` in the request log line. See the notes from B3 | 5, 11 | A bad request lists every bad field; tests check responses against the spec |
| [x] | **B6 Outbox and worker** | `sangh worker`, `POST /internal/events`, `outbox`, `outbox_deliveries`, many handlers per event, in-process and SQS queues, retries, daily sweep | 8, 12 | One failing handler neither blocks nor repeats another; lost events are resent |
| [x] | **B7 Rate limits and idempotency** | Named limit rules, write-limit middleware, `idempotency.Run`, caller's IP passed to the services | 8, 13 | Tests with simultaneous duplicate requests create one thing |

### Backend accounts

| Done | Task | Scope | Topics and requirements | Done when |
| --- | --- | --- | --- | --- |
| [x] | **B8 Sessions** | Access and refresh tokens, key rotation, 60 s refresh grace, session check on every request, logout. As the first module, it also adds the import test for module boundaries | 6, 9; AUTH-06 | Reusing an old refresh token after the grace period ends the session |
| [x] | **B9 Email-code sign-in** | Send and verify codes, mailer (log and SES), HMAC of the email, review account, `make token` | 9, 13, 16; AUTH-02 | Full sign-in works with curl, with the code read from the log |
| [x] | **B10 Google and Apple sign-in** | Token and nonce checks, linking by verified email, encrypted Apple refresh token | 9, 16; AUTH-01, AUTH-09 | Tests with locally signed tokens pass, including linking and refused tokens |
| [x] | **B11a Onboarding, profile and devices** | Age, handle, name and bio, removing the photo, onboarding gate, devices | 9, 11; AUTH-03, 04, 05, PROF-01, 06 | Sign up, onboard and edit the profile works end to end through the API |
| [x] | **B11b Account deletion** | `POST /me/deletion`, ending all sessions, delete and restore, Apple revoke, the second kind of outbox handler. Needs B11a | 9, 11, 12; AUTH-08, 10 | Delete and return works end to end through the API, and the Apple token is revoked |
| [ ] | **B12a Staging infrastructure** | `sangh-infra` Terraform for staging, without the photo buckets until Phase 3; Neon, CloudWatch metrics, alarms, runbooks. Both Lambda roles need `ssm:GetParametersByPath` and decryption on `/sangh/<env>/`; the migrator login must be stored outside that path, where the Lambdas cannot read it | 15, 16, 19 | `terraform apply` builds staging, and a second plan shows no changes |
| [ ] | **B12b Staging deployment** | Dockerfile, deploy pipeline, smoke test. See the notes from B3. Needs B12a | 15, 16, 18 | Merging to `staging` deploys, and `/healthz` answers over the internet |

**Notes from B3 for later tasks**

What B3 left in place, and what each task must add to it:

- **Every module (B8 on):** list failures in the module's `errors.go` with `apperr` constructors. Return errors and never log them; `httpx` logs a 5xx once and answers. Take a `clock.Clock` instead of calling `time.Now`.
- **B4:** a database that cannot be reached is `apperr.Unavailable("service_unavailable", …)`, which also sends `Retry-After`. Close the pool after `httpx.Serve` returns, so running requests can finish. `/internal/health/deep` must refuse calls from outside even when they carry the origin secret.
- **B5:** the spec's `Error` needs `request_id` (required) and `details` always present, `null` when empty. Serve `/healthz` through the generated types, still before `RequireOrigin` in `internal/app/app.go`. Validation runs after `RequireOrigin`. Error text from the validator must not reach the client unless it is safe to show. Add 426 as a new `apperr` kind.
- **B6:** the worker reuses `httpx.New` and `httpx.Serve`, without `RequireOrigin` because it has no public address. Save `logging.RequestID(ctx)` with each outbox event, and put it back with `logging.WithRequestID` when the event runs.
- **B9, B10:** `clientIP` in `httpx/origin.go` is the only place that reads the address header. Services get the address from `caller.IP(ctx)`; it is missing if CloudFront does not forward the header, and `HitIP` then fails with a 500 instead of counting everyone together.
- **B8:** after checking the session, call `c.SetContext(caller.WithUser(…))`; the write limit then applies, and `user_id` appears in every log line of the request.
- **A1 to A3:** `HOST=127.0.0.1` in `.env` keeps the API on your machine. For a real phone, use `adb reverse tcp:8080 tcp:8080` over USB, or empty `HOST` on a network you trust.
- **B12:** leave `HOST` unset on Lambda. CloudFront adds `X-Origin-Secret` to every request and forwards `CloudFront-Viewer-Address`, `X-App-Version` and `X-Platform`. The Lambda Web Adapter uses `PORT` and checks `/healthz`. The warm-up call is `GET /healthz`. Set `version` with `-ldflags "-X main.version=…"`. Requests by status class and latency are counted from `httpx`.

**Notes from B4 for later tasks**

- **Every module (B8 on):** each migration names every constraint and index, creates its schema if new, and grants `sangh_app` what it may do. A new table with DELETE must be added to the list in `TestAppPermissions`. Add an entry to `sqlc.yaml` and run `make gen`.
- **Every module:** services open transactions with `db.InTx` and pass the `tx` to `store.New`. The function may run again after a deadlock, so it must change nothing except through `tx`. Turn a refused write into the module's own error with `db.Constraint(err)`. An unreachable database becomes a 503 by itself.
- **Tests:** `testdb.New(t)` gives a fresh database with the API's permissions.
- **B5:** decided: internal routes, such as `/internal/health/deep`, stay out of the spec, because the app never calls them.
- **B8 to B11b:** every operation without a module is a 404 in `notBuilt` (`internal/app/server.go`). The task that builds one deletes its stub and embeds the module's handlers in `server`. Tests send requests through `apitest.Require`, which checks the answer against the spec; a listed status with a wrong body, or a status the spec does not list, fails.
- **B8:** validation accepts secured operations without a token until the session check exists (`NoopAuthenticationFunc` in `httpx/validate.go`). A request without a valid session must get its 401 before any field errors. Times need exactly three decimals, which Go's JSON does not write by default; `apitest` refuses others.
- **Every module:** validation checks lengths on trimmed NFC text but passes the text on unchanged, so services still trim and normalise it.
- **B11b:** once `notBuilt` is empty, delete it and add the check that every `operationId` has an API test (topic 14).
- **B6, B7:** the first of them creates the `platform` schema. `AfterCommit` functions run before the request is answered, so keep them short; they must never panic. The worker passes its own timeout to `httpx.New`.
- **B12:** run `deploy/postgres/roles.sql` on Neon once. `INTERNAL_SECRET` and `DATABASE_URL` (pooled) go under `/sangh/<env>/`; `MIGRATOR_DATABASE_URL` (direct) stays outside it and is passed to `sangh migrate up` with `APP_ENV`. CloudFront must not forward `/internal/*`. The smoke test calls the function URL with `X-Internal-Secret`. Check that Neon's pooler accepts the prepared statements `pgx` uses by default.

**Notes from B6 for later tasks**

- **The first module that publishes an event:** build the `Outbox` in `app.API` too, with the same handlers registered as in `app.Worker`, because the API saves one delivery per handler it knows. Publish with `jobs.Add(ctx, tx, …)` inside `db.InTx`. List a module's handlers as `outbox.Subscription`s in its `events.go`.
- **Handlers:** change nothing except through `tx`, return `nil` when the target is gone, and use `outbox.Permanent` only when trying again cannot help. Renaming a handler strands its unfinished deliveries until the sweep gives them up.
- **B8, B9:** add a step to `sweepSteps` in `internal/app/worker.go`: expired sessions after 7 days (B8), login codes after 7 days (B9). Delete in pages, to stay under the 5 s statement limit. The `platform` schema exists.
- **B11b:** revoking the Apple token calls Apple, which must not happen inside the transaction. Add the second kind of handler (topic 12) for it.
- **B12:** on the worker function set `AWS_LWA_PASS_THROUGH_PATH=/internal/events`, `AWS_LWA_READINESS_CHECK_PATH=/healthz` and `AWS_LWA_ERROR_STATUS_CODES=500-599`; without the last one a 500 may count as success, and SQS then deletes the whole batch. The SQS trigger needs `ReportBatchItemFailures` and batches of at most 5; the queue needs `maxReceiveCount` 5 (`outbox.MaxTries`) and a visibility timeout of 6 minutes. Set `QUEUE_URL` on both functions. Both need `sqs:SendMessage`; the worker also needs `sqs:ChangeMessageVisibility`. Check on staging that the retry delays are kept. Alarm on the log lines `job failed for good`, `job given up after 7 days`, `job not started in time on its last try`, `event not queued` and `unreadable message dropped`.

**Notes from B7 for later tasks**

- **B8:** the user must be in the context before `httpx.LimitWrites` runs in `internal/app/app.go`. `/auth/refresh` has no limit: it has no user, and a limit per address could block many phones behind one carrier. Consider one per session.
- **B9, B10:** call `limiter.Hit` or `HitIP` before the main transaction, never inside it. The rules are ready in `ratelimit/rules.go`. The key for an email is its HMAC, never the address.
- **Every new limit:** add its rule to `ratelimit.Rules` with the feature. Search, invites and proposals are not there yet.
- **The first create endpoint (Phase 2):** mark the `Idempotency-Key` header required in the spec, 1 to 64 characters, and list the 400, 409 and 422 answers. Check permission through `authz` before `idempotency.Run`, because a repeat skips the create and the user may have lost access. Then wrap the create in `Run`, first in the transaction. Give `idempotency.Hash` the path parameters as well as the body.

**Notes from B8 for later tasks**

- **B9, B10:** sign in with `authn`'s `StartSession(ctx, tx, userID)`, inside the transaction that finds or creates the account. It does not check the account's status, so refuse suspended accounts and restore deleted ones first.
- **B9:** `signIn` in `internal/app/sessions_test.go` and `user` in `internal/authn/sessions_test.go` insert accounts with SQL. Use the real sign-in once it exists.
- **B11b:** deleting an account must also end all its sessions. `Authenticate` refuses them while it is deleted, but they would work again once it is restored. The same goes for suspending (Phase 6).
- **Every new module:** add it to `uses` in `internal/app/imports_test.go`, with the modules it may import. In `internal/app/server.go`, embed its `Handlers` through an alias such as `authnHandlers`, because embedded types need different names.
- **Every endpoint:** it needs a session unless the spec gives it `security: []`. Wrap times in `api.Time`, which writes the three decimals.

**Notes from B9 for later tasks**

- **B10:** call `signIn` in `internal/authn/signin.go` with an `identity`, inside `InTx`, then `logNew` after the commit. It links by verified email, restores deleted accounts and refuses suspended ones. Leave `verifiedEmail` empty when the provider has not verified it, and otherwise pass it through `cleanEmail`. The name and photo from the provider are not saved yet.
- **B11b:** `me` in `internal/authn/me.go` builds the profile, and `toAPI` in `handlers.go` its answer. Signing in restores the account by changing only its status, so if deletion clears the handle, name or age, it must clear `onboarded_at` too, or `ck_users_onboarded` refuses the restore.
- **B12:** set `MAIL_FROM` on both functions, because the worker checks the same settings. Only the API needs `ses:SendEmail`. `REVIEW_ACCOUNT_CODE` goes under `/sangh/<env>/`. No real email has been sent yet: check one on staging, where the SES sandbox delivers only to verified addresses. A refused email logs only the SES error code, because its text can hold the address.
- **A2, A3:** `make token EMAIL=…` gives an access token without a code; it lasts 15 minutes.

**Notes from B10 for later tasks**

- **A3:** `name` and `photo_url` may be set before onboarding, from Google or Apple, so a name alone does not mean onboarding is done. Signing in again never changes them.
- **B11b, Apple revoke:** the token is in `auth_identities.apple_refresh_token_enc`, on the row whose provider is `apple`. Read it with `s.apple.tokens.open(sealed, providerID)`, add a `revoke` beside `exchange` in `internal/authn/apple.go` (it needs the same `clientSecret`), and clear the column afterwards. Signing in again stores a new token. The worker already gets the Apple settings. In tests, `authntest` must learn to answer `/auth/revoke`.
- **B12:** set `GOOGLE_CLIENT_IDS`, `APPLE_CLIENT_ID`, `APPLE_TEAM_ID` and `APPLE_KEY_ID` on both functions. `APPLE_PRIVATE_KEY` (the whole text of the .p8 file) and `APPLE_TOKEN_KEY` go under `/sangh/<env>/`. Keep a copy of `APPLE_TOKEN_KEY`: without it, no stored token can be revoked. Until they are set the server starts and that sign-in answers 503, which logs an error. The five Apple settings are all set or none, or startup fails. Both functions must reach Google and Apple over the internet, so not from inside a VPC without NAT.
- **A4, Google:** make an OAuth client for each app flavor, and one of type Web. Android asks for tokens with the Web client id as `serverClientId`, so the token's audience is the Web one; list every id a token can carry in `GOOGLE_CLIENT_IDS`.
- **A4, both:** make a new random nonce of 32 to 128 characters for each try. Give the provider its SHA-256 in lowercase hex, and the API the nonce itself.
- **A4, Apple:** the code works once, so after any failure ask Apple again instead of sending the same request. Apple gives the name only the first time: keep it on the phone until sign-in succeeds, and cut it to 60 characters, or the API refuses it.
- **A4, errors:** 401 `unauthenticated` means a refused token, 400 `invalid_code` a refused Apple code, 503 `provider_unavailable` try again later. In dev and staging, the debug line `sign-in refused` says why a token was refused.
- **A4:** no real Google or Apple token has been checked yet, only ones signed in tests. Try both on staging.

**Notes from B11a for later tasks**

- **Every endpoint:** it answers 403 `onboarding_required` until onboarding is done. To open one earlier, add its `operationId` to `beforeOnboarding` in `internal/authn/profile.go` and to the list in `TestOnboardingGate`.
- **B11b:** `deleteMe` is already open before onboarding. Change the account under `LockUser`, as `changeMe` does; `changeMe` refuses an account that is no longer active. Deleting must also delete the user's devices, or they keep getting pushes. `onboarded_at`, the handle and its 30-day wait can stay as they are, so a restored account needs no onboarding.
- **A3:** branch on `onboarded` in `user`, not on which step was last: the steps work in any order. Check the handle after a short pause in typing, because the check allows 60 a minute. `PATCH /me` can still answer 409 `handle_taken` for a handle the check called available.
- **A3, A5:** `bio` may hold line breaks; names and bios lose other control, direction and zero-width characters, and a name that shows nothing is a 400. `handle_changeable_at` is null until the first change after onboarding.
- **Phase 3, media:** `PATCH /me` refuses every `photo_media_id` with 400 `invalid_input`. Accept a ready photo of the user in `ProfileChange.clean` and `UpdateMe`, and show it in `me`, before the provider's photo. `DELETE /me/photo` already clears both.
- **Phase 4, app:** register the device after onboarding and whenever the push token changes. On 403 `forbidden` the device id belongs to another account: make a new id and register again.
- **Phase 4, pushes:** delete a device when Firebase says its token is no longer registered. A phone that got a new id or token without signing out leaves its old row behind. A session that expired keeps its device until the sweep deletes both 7 days later: decide whether to send pushes to it until then.

**Notes from B11b for later tasks**

- **Every module that publishes an event:** the `Outbox` now runs in the API too. Give the module `Jobs` in its `Deps` and a `Subscriptions` method, and register them in `newModules` in `internal/app/app.go`, which the API and the worker share. A handler that calls an outside service is an `outbox.Call`.
- **Every endpoint:** the tests of `internal/app` fail until one of them gets a success answer from it.
- **A5:** send `{"confirm":"DELETE"}`. After 202, forget both tokens and show sign-in; no logout is needed. If the reply is lost, the repeat answers 401 `unauthenticated`, which means the same. Signing in again answers `restored: true`: tell the user that the account is back, and from Phase 2 that they must rejoin their groups.
- **Phase 2, groups:** `DeleteMe` in `internal/authn/deletion.go` must also end the user's memberships in the same transaction, and answer 422 `handover_required` while they hold a top role, unless `without_handover` is true; today that field changes nothing. Mind the lock order of topic 8: the group rows come before the user's. `authn` may not import `group`, so `internal/app` passes in what it needs.
- **B12b:** the Apple settings on the worker now matter, because it revokes the tokens; the API and the worker need the same `APPLE_TOKEN_KEY`. While Apple refuses our settings or cannot be reached, `job failed, will be retried` names handler `authn.revoke_apple` and the reason, such as `invalid_client` (our key or ids are wrong) or `invalid_grant` (most likely a wrong `APPLE_CLIENT_ID`). The fifth try logs `job failed its last try` and puts the message in the dead-letter queue. The sweep sends it again each day, until `job given up after 7 days`. The token then stays saved but nothing revokes it. For the runbook: to try again within the next 7 days, set `failed_at` of its row in `platform.outbox_deliveries` to null and send `{"event_id":"…","handler":"authn.revoke_apple"}` to the queue by hand, because the sweep gives up an event this old at once.
- **A4, Apple:** nothing was revoked at the real Apple yet. On staging, sign in twice with one Apple ID, delete the account, and check that the app is gone from the Apple ID's settings. We keep and revoke only the newest token. [Apple's page](https://developer.apple.com/documentation/signinwithapplerestapi/revoke-tokens) says that revoking invalidates "the tokens and associated user authorizations", but also only "the user session associated with the token provided", so it does not say whether older tokens end too. Also check what happens to a sign-in that is made while the old token is being revoked, at most 3 seconds for each token. And check that revoking a token twice answers 200, as Apple's page says: any other answer is retried, and after 5 tries it alerts.

B12 is split in two: B12a builds the AWS infrastructure, then B12b deploys to it. Notes for B12 above are for whichever of the two they touch. Profile photo upload waits for the media module in Phase 3.

### App

Starts after B9. A1 to A3 run against the backend on your machine, so they do not need B12. A1 and A2 need nothing after B9; A3 waits for B11a, and A5 for B11b.

| Done | Task | Scope | Requirements | Done when |
| --- | --- | --- | --- | --- |
| [x] | **A0 App standards** | Agree the app's own choices before any code: structure, state, errors, storage, testing, flavors, release. Start from `docs/reference/technical-architecture.md` | none | `mobile-app/docs/app-standards.md` is agreed |
| [x] | **A1 App skeleton** | Flutter project, dev/staging/prod flavors, theme from the colour palette, navigation, CI | none | The app opens on a real Android phone |
| [x] | **A2 API client** | Generated Dart client, token storage, one refresh at a time, error handling (branch on `code`, never on `message`; show `request_id` on unexpected errors so testers can quote it), `X-App-Version` and `X-Platform` on every request, update screen | AUTH-06 | The app stays signed in after its access token expires |
| [x] | **A3 Email sign-in and onboarding** | Email and code screens, age, handle and name, empty feed. The design leaves the bio to the profile (A5). Needs B11a | AUTH-02 to 05 | A new user reaches the empty feed on a real phone |
| [ ] | **A4 Google and Apple sign-in** | Both buttons, with nonce. Needs B10, and B12b for the iPhone, which can only reach the staging backend | AUTH-01, AUTH-09 | Google works on Android; Google and Apple work on an iPhone |
| [ ] | **A5 Settings** | Edit profile with bio, sign out, delete account. Needs B11b | AUTH-04, 05, 06, 08 | All three work on a real phone |

Notes from A3:

- **A4:** `EmailScreen` marks where the Google and Apple buttons go. The design puts them above the email field, with an "or" line.
- **A5:** `SessionCubit.signOut()` exists and also works without a network. The feed still needs the design's profile button.
- **Phase 2:** the empty feed leaves out the design's buttons for creating and joining a group.
- **Every form:** a field that keeps the focus while it is read-only opens the keyboard again afterwards, over the error. Call `closeKeyboard()` first. Only a real phone showed this.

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

- [ ] The API specification's error example shows `"request_id": "01J..."`; it is a UUID, such as `"0192..."`. Update the original document first, then the copy.
- [ ] Before the store release: the Terms and Privacy pages, and their line on the sign-in screen, which A3 left out.
- [ ] Give the dismissible "new version" notice of the app a task; the update screen of A2 covers only versions that are too old.
- [ ] Choose the local photo storage for development (Phase 3).
- [ ] The database design says the role catalogue lives in the Group module; topic 10 moved it to `authz`. Update the original document first, then the copy (before Phase 2).
- [ ] Allowed values: topic 7 says `text` + `CHECK`, the database design says `text` domains. sqlc turns domain columns into `any` unless each domain has an override in `sqlc.yaml`. Choose one, then fix the other document (before Phase 2).
- [ ] No task creates `usage_events` (app opens and invite views, for the business goals). Choose one.
- [ ] The database design's entity map leaves out `outbox_deliveries`: it says 34 tables, the introduction says 35. Update the original document first, then the copy.
- [ ] The system design says the API creates the schedule that closes a vote; topic 12 says the `proposal.opened` handler does. Update the original document first, then the copy (before Phase 4).
- [ ] `decisions.md` still names ElasticMQ for local work and `/internal/tick` for schedules; topic 12 uses in-process handlers and Scheduler → SQS. Update the original document first, then the copy.
- [ ] The system design's data model lists attempts and done time on `outbox`; they are on `outbox_deliveries`. Update the original document first, then the copy.
- [ ] An identity keeps the verified email of its first sign-in. If that address later belongs to someone else, their sign-in links to the old owner's account. Google also says that `email_verified` is only sure for Gmail and Workspace addresses. The other way round, an email that was unverified at the first sign-in and is verified later is never saved, so signing in with an email code then makes a second account. Choose one rule for when a later sign-in updates the saved email (before the beta). Fix with it: two first sign-ins of one new Google user at the same moment, one token with an email and one without, take different locks, so one can fail with a 500 (`uq_auth_identities_provider`).
- [ ] After `APPLE_TOKEN_KEY` changes, a stored Apple token keeps the old key until its user signs in again, so `APPLE_TOKEN_KEY_PREVIOUS` can never be removed safely. Add a command that encrypts them again before the first change of the key.
- [ ] `/auth/apple` in `api-spec` does not say that 400 `invalid_code` means a refused authorization code. Add it with the next spec change.
- [ ] An old handle is free for others at once, so someone could take it to pass for its old owner. Review this before the beta.
- [ ] The spec allows an `fcm_token` of 4096 characters, but the unique index cannot hold that many, so the API refuses more than 2048. Lower `maxLength` in `api-spec` with the next spec change.
- [ ] The spec lists 403 for `DELETE /me/photo` and `POST /me/deletion`, which both work before onboarding, so they never answer `onboarding_required`. Check both with the next spec change.
