---
name: proteus-stack
description: Use when asked to set up, write, fix or extend a proteus.stack.toml (a Proteus local stack) for a codebase — drafting services, infra, mocks and their env wiring, then validating with proteus check/plan --json.
---

# Writing a proteus.stack.toml

This guide is for an AI agent asked to set up, fix or extend a Proteus stack for a codebase. Proteus runs host services, Docker infra and stateful mocks of third-party APIs from one `proteus.stack.toml`. Read the guide, then work through the workflow. Don't restate the key reference from memory: `proteus schema` prints the JSON Schema for the file, and [docs/reference.md](https://github.com/oneroar/proteus/blob/main/docs/reference.md) has the full reference.

## The stack model

- **Services** are processes on the host: a working directory (`path`), a shell command (`run`), an optional `port`, and `env`. They run from the developer's checkout with their own toolchain.
- **Infra** is Docker containers (Postgres, Redis, ...), started through compose.
- **Mocks** are stateful fakes of third-party HTTP APIs, all served by one Proteus engine container under `/<mock name>`. A mock is built from the provider's OpenAPI spec. Mocks are a preview: a stack with mocks must set `[proteus] image` (the engine is built locally as `proteus-engine:local` until its image is published).
- **`needs`** orders startup: a component starts when everything it needs is ready. Readiness is a TCP connect on `port` unless `ready` is an HTTP URL.
- **Profiles** are named groups of services; infra and mocks follow from `needs`.
- **Setup steps** (`[[services.<name>.setup]]`) prepare a service before it starts: install dependencies, migrate, generate code. They run in order after its `needs` are ready; a step with `inputs` re-runs only when the files they match change.
- **Secrets** live in `.proteus.env` beside the stack file, per developer and never committed: generated (`generate = "hex32"`), fetched once by a `command`, or set by hand (`{}`).
- **Templates** wire things together: `{{port}}`, `{{postgres.url}}`, `{{backend.url}}`, `{{resend.url}}`, `{{secrets.name}}`, `{{env.NAME}}`. Values are filled in when the stack starts, so no port or URL is hard-coded twice.
- Paths are relative to the stack file. Nothing is written into the service repos; environment goes into child processes only.

## Workflow

1. **Inspect the repos.** For each service find how it is started (Makefile, package scripts, README), what it needs first (dependency install, migrations, codegen, private registry logins), which port it binds, and its environment variables (`.env.example`, settings modules). Note the database, cache and other containers it expects, and every third-party API it calls.
2. **Draft the file.** `proteus init` writes a commented starter (with a `#:schema` line for editor completion); or write `proteus.stack.toml` directly, next to the repos or in a stack folder beside them. Wire every service to infra and mocks with `{{...}}` references.
3. **Validate until clean.**

   ```sh
   proteus check --json
   ```

   Exit code 0 means `"ok": true`; exit code 1 lists `problems`, each with a TOML `path` and a `message`. All problems are reported at once. A TOML syntax error is one problem with `path` `""`. Fix them and run it again.

   Only `check` reports stack-file problems as JSON. Any other failure, from any of `check`, `plan` or `status` with `--json`, exits 1 with empty stdout and `error: ...` on stderr (a missing file, a bad selection, a resolve or session error, or, for `plan` and `status`, an invalid stack file: run `check --json` to see why).
4. **Confirm the wiring.**

   ```sh
   proteus plan --json            # default profile; or `plan backend web`, `plan full`
   ```

   Nothing is started. Read the result as a reviewer:
   - `order` is the start order and includes external services, which are waited for, not started; `profile` is `""` when no profile is in use. `states` marks each service `selected`, `external` or `absent`; `infra` and `mocks` list what comes along.
   - `services[].env` is the exact environment each service gets, with secrets masked. Check that every URL points where you meant it to.
   - `services[].command`, `dir`, `port`, `url` and `ready` (every key is always present: `port` and `url` are `null` for services with no port; services given with `--external` are not listed in `services`).
   - `services[].setup` lists each setup step with `action` (`run` or `skip`) and `reason` (`never run`, `inputs changed`, `unchanged`, `no inputs`, or `secret <name> not fetched yet`).
   - `warnings` names selected services that need a service which is absent; resolve each one.
5. **Start it.** `proteus up -d` starts the stack in the background and returns once everything is ready, or fails with the reason. Exit 0 can also mean it is still starting after the wait timeout (it prints `still starting after ...`); confirm with `status --json`. Without `-d` it stays in the foreground, which blocks an agent; avoid it.
6. **Check the state.**

   ```sh
   proteus status --json
   ```

   Each component has `name`, `kind` (service, infra or mock), `state`, `port` and `pid` (`null` when it has none). A stack that is not running prints `{"running": false, "stack": "<name>"}` (no `components`) and exits 0; a running one always has `components`, `[]` when empty. Use `proteus logs <name> -n 50` to see why a component failed, and `proteus restart <service>` after changing something a service reads at start.
7. **Stop it.** `proteus down` stops the stack; `proteus down --volumes` also removes the database volumes. Stop what you started.

To run a service from an IDE instead, `proteus up web --external backend` leaves it to you, and `proteus env backend` prints its environment as `export` lines.

## Judgment calls

These are the things a stack file cannot show you and the repo will not say. Look for them on purpose.

- **Hard-coded base URLs.** A service that calls GitHub, Slack, Stripe or another API with the host written in code cannot reach a mock. Search the code for the provider's host. If it is a constant, the service needs a setting (`GITHUB_API_URL`, ...) read from the environment, defaulting to the real URL. Making that change is a code change in the service repo: propose it, don't hide it. Then set it in the stack: `env.GITHUB_API_URL = "{{github.url}}"` and add the mock to `needs`.
- **Demo or fake modes.** Apps often have a flag that serves canned data instead of calling the integration (`*_ENABLED`, `DEMO_MODE`, `USE_FIXTURES`). While it is on, a mock is never called and the stack looks fine. Turn it off in the stack's `env` when the point is to exercise the mock, and say so.
- **Migrations and first-run setup.** Containers start empty. Find out whether the service migrates on boot. If not, add setup steps: dependency install with the lockfile as `inputs`, then `migrate` with the migration files as `inputs`. Put the migration on one service and have the others that share the database `need` it, so it runs once and before them. If the database has no `volumes`, its data is gone after every run: leave `inputs` off the migrate step so it runs on every start (`proteus check` warns otherwise). Seed data and dev accounts belong in the stack's README, not in a guess.
- **Ports beside other stacks.** Another stack, or the developer's own Postgres, may already hold 5432 or 8000. Pick a host `port` for infra that does not collide and keep `container_port` at the image default. Read what the repo's docs say; use the port it documents.
- **Templates that name an absent service.** A reference to a service that is not in the chosen profile resolves to `""` silently: `{{web.port}}` under the `api` profile makes `WEB_ORIGIN` `http://localhost:`. Check `plan --json` env under each profile you care about.
- **Browser-only flows.** OAuth installs, SSO and payment redirects send a browser to the provider's real site. A mock serves the API, not that page. Look for a dev sign-in or token shortcut the app already has and enable it; otherwise say that this flow cannot be run locally.
- **Webhooks.** Providers call the app, not the other way round. Proteus mocks do not deliver webhooks yet. Note which flows depend on one rather than pretending they work.
- **Secrets and keys.** Use `[secrets]` with `generate = "hex32"` for session and signing keys, not literals. Real credentials, such as a private package registry token, never go in the stack file: declare the secret with a `command` that prints it (`gh auth token`, `op read op://...`) when the developer has such a tool, or as `{}` so each developer sets it in `.proteus.env`. Pass it to the service and its setup steps through `env`. `proteus check` warns about `{}` secrets that are not set yet; tell the developer which ones.
- **Mocks need a spec.** A mock needs the provider's OpenAPI (or Swagger 2) file. If none is available locally, leave the mock out and say what is missing.

## Example: acme

`acme` is a made-up product: a Django API, a background worker and a Next.js app, with Postgres 17, in a repo checked out beside the stack folder.

```toml
[stack]
name = "acme"

[profiles]
full = ["backend", "worker", "web"]
api = ["backend", "worker"]
default = "full"

[secrets]
django_secret_key = { generate = "hex32" }

[services.backend]
path = "../acme/backend"
run = "poetry run python manage.py runserver 127.0.0.1:{{port}}"
port = 8000
ready = "http://127.0.0.1:{{port}}/api/healthz"
needs = ["postgres"]
env.DJANGO_SETTINGS_MODULE = "acme.settings.dev"
env.DJANGO_SECRET_KEY = "{{secrets.django_secret_key}}"
env.DATABASE_URL = "{{postgres.url}}"
env.WEB_ORIGIN = "http://localhost:{{web.port}}"
env.DEV_AUTH_ENABLED = "1"

[[services.backend.setup]]
name = "install"
run = "poetry install"
inputs = ["poetry.lock"]

[[services.backend.setup]]
name = "migrate"
run = "poetry run python manage.py migrate"
inputs = ["**/migrations/*.py"]

[services.worker]
path = "../acme/backend"
run = "poetry run python manage.py run_worker"
needs = ["postgres", "backend"]   # backend first, so migrations have a home
env.DATABASE_URL = "{{postgres.url}}"
env.DJANGO_SETTINGS_MODULE = "acme.settings.dev"
env.DJANGO_SECRET_KEY = "{{secrets.django_secret_key}}"

[services.web]
path = "../acme/web"
run = "npm run dev -- --port {{port}}"
port = 3000
needs = ["backend"]
env.ACME_API_URL = "{{backend.url}}"

[[services.web.setup]]
name = "install"
run = "npm ci"
inputs = ["package-lock.json"]

[infra.postgres]
image = "postgres:17"
port = 5433                       # acme's docs use 5433, beside another stack's 5432
container_port = 5432
env = { POSTGRES_USER = "acme", POSTGRES_PASSWORD = "acme", POSTGRES_DB = "acme" }
volumes = ["pgdata:/var/lib/postgresql/data"]
healthcheck = "pg_isready -U acme"
url = "postgres://acme:acme@127.0.0.1:{{port}}/acme"
```

Why it looks like this:

- The backend is ready when `/api/healthz` answers, not merely when the port opens: Django binds the port before its checks pass.
- The backend installs its dependencies and migrates before it starts; both steps are skipped while `poetry.lock` and the migrations are unchanged. Postgres has a volume, so a skipped migration still finds its tables.
- The worker has no port; it only needs a database that has been migrated. It `needs` the backend, so it starts after the backend's migrate step.
- The web app learns the API address from `{{backend.url}}`, and the backend learns the web origin from `{{web.port}}`, so changing a port in one place is enough.
- Postgres is on host port 5433 because the repo's docs say so and another stack already uses 5432. `container_port` stays 5432.
- `DEV_AUTH_ENABLED = "1"` turns on the app's dev sign-in, because the real login is a browser OAuth flow.

Third-party mocks are not wired in this stack yet, and the reasons are exactly the judgment calls above. Suppose the backend calls GitHub with the base URL written in code. It needs a setting, `GITHUB_API_URL`, read from the environment and defaulting to the real URL. Then the stack sets `env.GITHUB_API_URL = "{{github.url}}"` with a matching `[mocks.github]` entry (with its spec) and `github` in the backend's `needs`. If the app has a demo mode that serves built-in data instead of calling GitHub, it has to be turned off or the mock is never reached. A flow started by a signed webhook from GitHub cannot complete locally yet; say so.

## Reporting back

When you hand the stack to the developer, say what you verified (`check` clean, `plan` reviewed, `up -d` and `status` healthy if you ran it), then list the open items: code changes needed for base URLs, flags to flip, secrets each developer must set in `.proteus.env`, flows that cannot run locally.
