# Getting started

This guide puts your own project on Proteus, one piece at a time. It assumes you have run the [quick start](../README.md#quick-start), so you have seen a stack come up once. Every key is described in full in the [reference](reference.md).

## 1. Decide where the stack file lives

A stack file describes how your repos run together, so it usually sits beside them rather than inside one:

```
work/
  acme-stack/            # proteus.stack.toml and a short README, committed
  acme-backend/          # your repos, checked out as usual
  acme-web/
```

Paths in the stack file are relative to the file, so `path = "../acme-backend"` works for anyone who checks the repos out side by side. For a monorepo, put the stack file at its root and use `path = "backend"`.

Commit the stack file so the team shares it. Proteus writes two things next to it that must not be committed: `.proteus/` (logs, run state, compose files) and `.proteus.env` (each developer's secrets). `proteus init` adds both to `.gitignore`.

`proteus` finds the stack file by walking up from the current directory, like git, so run commands from the stack folder or below it, or pass `--stack <path>`.

## 2. Write a starter

```sh
cd acme-stack
proteus init
```

This writes a commented `proteus.stack.toml` with one service, Postgres and a generated secret. Its first line points editors at the JSON Schema, so an editor that reads `#:schema` lines (VS Code with the Even Better TOML extension, for one) completes and checks keys as you type. Rename `[stack] name` if you like; it keys the state directory and the compose project.

## 3. Describe one service

Start with the service everything else depends on, usually the API. Find how it is started today (a Makefile, package scripts, its README) and which port it listens on.

```toml
[services.backend]
path = "../acme-backend"
run = "poetry run python manage.py runserver 127.0.0.1:{{port}}"
port = 8000
ready = "http://127.0.0.1:{{port}}/health"
env.PYTHONUNBUFFERED = "1"
```

- `run` is a shell command, run in `path`. Use `{{port}}` instead of writing the port twice.
- `port` is where the service listens. Proteus treats the service as ready once it accepts a TCP connection there, so make it listen on `127.0.0.1` or all interfaces, not only `localhost` (which can mean `::1`).
- `ready` is optional: an HTTP URL that must answer before the service counts as ready. Use it when the port opens before the app can serve, as with Django.
- A service without a port (a worker) is ready as soon as it starts.

## 4. Add its infrastructure

Each container the service expects becomes an `[infra.<name>]` entry:

```toml
[infra.postgres]
image = "postgres:17"
port = 5433                      # the host port
container_port = 5432            # the image's own port
env = { POSTGRES_USER = "acme", POSTGRES_PASSWORD = "acme", POSTGRES_DB = "acme" }
volumes = ["pgdata:/var/lib/postgresql/data"]
healthcheck = "pg_isready -U acme"
url = "postgres://acme:acme@127.0.0.1:{{port}}/acme"
```

- Pick a host `port` that nothing else on your machine uses. Many developers already run a Postgres on 5432, or another stack does. Keep `container_port` at the image's default.
- `healthcheck` runs inside the container; dependants wait until it passes.
- `url` is what services receive when they reference `{{postgres.url}}`.
- Without `volumes`, the data is gone every time the stack stops. Keep a volume unless a fresh database on every start is what you want.

## 5. Wire them together

The service declares what it needs and receives the addresses through its environment:

```toml
[services.backend]
# ...
needs = ["postgres"]
env.DATABASE_URL = "{{postgres.url}}"
```

`needs` sets the start order: the backend starts once Postgres is healthy. `{{postgres.url}}` is filled in when the stack starts, so changing the port in one place is enough. A service can reference another service the same way: `env.API_URL = "{{backend.url}}"`.

Check your work without starting anything:

```sh
proteus check     # every problem in the file, one per line
proteus plan      # start order, and the exact command and environment each service gets
```

Read the `plan` output as a reviewer: does every URL point where you meant it to?

## 6. Start it

```sh
proteus up
```

On a terminal you get a split screen: components and their states on the left, logs on the right. `↑`/`↓` selects, `enter` shows that component's logs, `a` shows all of them, `r` restarts the selected service, and `q` or Ctrl-C stops everything. The [reference](reference.md#interactive-up) lists every key.

When something fails to start, Proteus stops what it started and prints the failing component's last log lines. The [troubleshooting](troubleshooting.md) page covers the usual causes.

To keep your terminal, run it in the background instead:

```sh
proteus up -d             # returns once everything is ready, or with the reason it failed
proteus status            # every component's state, port and PID
proteus logs backend -f   # follow one component
proteus down
```

## 7. Prepare services before they start

A fresh clone needs its dependencies installed and its database migrated before the service can run. Setup steps do that, in order, after the service's `needs` are ready and before it starts:

```toml
[[services.backend.setup]]
name = "install"
run = "poetry install"
inputs = ["poetry.lock"]

[[services.backend.setup]]
name = "migrate"
run = "poetry run python manage.py migrate"
inputs = ["**/migrations/*.py"]
```

A step with `inputs` remembers what the matching files looked like when it last succeeded, and is skipped while they are unchanged, so day-to-day starts stay fast. A step without `inputs` runs on every start. Each step gets the service's environment, so `migrate` finds the database through `DATABASE_URL`.

Things to decide:

- **Which service migrates.** When several services share a database, give the migrate step to one of them and have the others `need` it. It then runs once, before them.
- **Databases without a volume** start empty every time, but a skipped migration would not know that. Leave `inputs` off the migrate step for such a database; `proteus check` warns when you forget.
- **When you need a clean slate**: `proteus down --volumes` deletes the database volumes and the remembered setup state, so the next `up` installs and migrates from scratch. `proteus up --setup` reruns every step without touching data.

## 8. Add secrets

Session keys, signing keys and tokens for private package registries don't belong in a committed file. Declare them in `[secrets]` and reference them like anything else:

```toml
[secrets]
django_secret_key = { generate = "hex32" }        # made up once per developer
npm_token = { command = "gh auth token" }         # fetched once from a tool the developer has
stripe_test_key = {}                              # each developer pastes their own

[services.backend]
env.DJANGO_SECRET_KEY = "{{secrets.django_secret_key}}"
```

Values are kept in `.proteus.env` beside the stack file, one `name=value` per line. Each developer has their own, and it is never committed. A generated or fetched value is saved there the first time it is needed; a `{}` secret must be added by hand, and `proteus check` lists the ones still missing. A shell variable of the same name overrides the file, which suits CI. To fetch a value again, such as a rotated token, delete its line and restart.

## 9. Grow the stack

Add the remaining services the same way, then group them with profiles:

```toml
[profiles]
full = ["backend", "worker", "web"]
api = ["backend", "worker"]
default = "full"
```

`proteus up api` starts that profile; `proteus up web` starts one service plus what it needs. Run `proteus up web` from another terminal while a stack is up and it is added to the running stack, without restarting anything.

A reference to a service that isn't running resolves to an empty string. With the `api` profile, `"http://localhost:{{web.port}}"` becomes `http://localhost:`. Run `proteus plan api` for each profile you care about, and check the environment it prints.

## 10. Day to day

- **Changed configuration** that a service reads at start: press `r` in the UI, or run `proteus restart backend`.
- **Debugging one service from your IDE**: start the rest with it marked external, then run it yourself with the environment Proteus would have given it:

  ```sh
  proteus up --external backend
  eval "$(proteus env backend)"    # or paste the output into your IDE's run configuration
  ```

- **After a crash or a killed terminal**: `proteus down` cleans up whatever the last run left behind.

## Before you hand it to your team

A stack file can't tell you everything. Look for these on purpose:

- **Seed data and dev accounts.** Say in the stack folder's README how to get a usable login, or add a setup step that creates one.
- **Demo or fixture modes.** Apps often have a flag that serves canned data (`DEMO_MODE`, `USE_FIXTURES`). Decide whether the stack turns it on or off, and set it in `env`.
- **Logins through a browser.** OAuth and SSO send the browser to the real provider. Look for a dev sign-in the app already has and enable it in `env`, or note that this flow needs real credentials.
- **Secrets each developer must set.** List the `{}` secrets in the README, with where to get each one.

Then check it from a clean state: `proteus down --volumes`, `proteus up`, and the app should work without anything you did by hand.

Using an AI coding agent? `proteus agent-guide` gives it the same workflow, and `proteus check --json` and `proteus plan --json` let it check its own work. See [docs/agents.md](agents.md).
