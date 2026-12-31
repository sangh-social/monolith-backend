# Sangh monolith backend

The backend for Sangh, a group-first social app: Go, Fiber and PostgreSQL, built as a modular monolith. It is at an early stage; see [the task list](docs/tasks.md).

## Start

You need Go, Docker and Make. Go downloads the exact version the project uses.

```sh
make setup   # git hooks, modules and .env, once
make up      # start Postgres on localhost:5432
make migrate # create the tables; run it again after pulling new migrations
make dev     # run the API on localhost:8080, restarted on every change
make worker  # run the background worker on localhost:8081, when you need it
make check   # everything CI runs
```

Check that it answers with `curl -i localhost:8080/healthz`.

To sign in, ask for a code and read it from the API's log:

```sh
curl localhost:8080/auth/email/start -H 'Content-Type: application/json' -d '{"email":"asha@example.com"}'
curl localhost:8080/auth/email/verify -H 'Content-Type: application/json' -d '{"email":"asha@example.com","code":"<code>"}'
```

`make token EMAIL=asha@example.com` skips the code and prints an access token.

Settings are read from `.env`, which `make setup` copies from [.env.example](.env.example). `make keys` prints a new signing key.

The API is described in [api/openapi.yaml](api/openapi.yaml), a copy of a release of [api-spec](https://github.com/sangh-social/api-spec). To change it, release a new version there, then run `make spec V=<version>` here.

Run `make` to list every command.

## Read more

- [Engineering standards](docs/engineering-standards.md): how the code is built and run
- [Tasks](docs/tasks.md): what is done and what is next
- [Security](SECURITY.md): how to report a problem
