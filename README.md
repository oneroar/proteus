# proteus

`proteus` is a CLI that orchestrates a local development stack of host-process services and Docker infrastructure, described by one `proteus.stack.toml`. Optionally, it adds stateful mocks of third-party APIs served by the [Proteus engine](https://github.com/oneroar/proteus-engine) (preview, see [Mocks](#mocks-preview)). It injects each service's environment so the pieces find each other, streams prefixed logs, and tears everything down on Ctrl-C.

macOS and Linux. Docker is only needed when the selected stack has infra or mocks.

## Install

```sh
brew install oneroar/tap/proteus
go install github.com/oneroar/proteus/cmd/proteus@latest   # or build from source with Go
```

Archives for macOS and Linux (amd64 and arm64) are attached to every [release](https://github.com/oneroar/proteus/releases). The binaries are not signed yet; the Homebrew cask clears macOS's quarantine flag for you.

Try the example from a checkout of this repo (needs Go and Docker): a client and an API on the host, and Postgres in a container.

```sh
proteus up --stack examples/basic/proteus.stack.toml
curl http://127.0.0.1:18082/check     # {"db":"ok"}
```

## Stack file

`proteus.stack.toml` is found by walking up from the working directory; `--stack <path>` overrides. Paths are relative to the stack file and `~` expands. `proteus check` and every `up` report all problems at once, one per line, as `<toml path>: <message>`.

```toml
[stack]
name = "demo"                   # state-dir key; containers run in compose project "proteus-demo"

[profiles]
full = ["backend", "web"]       # named groups; infra and mocks follow from `needs`
default = "full"

[secrets]
jwt_key = { generate = "hex32" }           # generated once, saved to .proteus.env
npm_token = { command = "gh auth token" }  # fetched once, saved to .proteus.env
pypi_token = {}                            # each developer sets it in .proteus.env

[services.backend]
path = "../backend"             # working directory
run = "python manage.py runserver 127.0.0.1:{{port}}"   # run via `sh -c`
port = 8000                     # optional; also the default readiness check
needs = ["postgres", "resend"]  # infra, mocks, services
ready = "http://127.0.0.1:{{port}}/health/"   # optional; default: TCP connect on port
ready_timeout = "60s"           # default 60s
env.DATABASE_URL = "{{postgres.url}}"
env.RESEND_BASE_URL = "{{resend.url}}"
env.JWT_KEY = "{{secrets.jwt_key}}"

[[services.backend.setup]]       # run in order before the service starts
name = "install"
run = "pip install -r requirements.txt"
inputs = ["requirements.txt"]   # re-run only when these files change

[[services.backend.setup]]
name = "migrate"
run = "python manage.py migrate"
inputs = ["**/migrations/*.py"]

[infra.postgres]
image = "postgres:17"
port = 5432                     # host port; optional (no port mapping without it)
container_port = 5432           # defaults to port
env = { POSTGRES_USER = "app", POSTGRES_PASSWORD = "app", POSTGRES_DB = "app" }
volumes = ["pgdata:/var/lib/postgresql/data"]
healthcheck = "pg_isready -U app"
url = "postgres://app:app@127.0.0.1:{{port}}/app"

[proteus]
image = "proteus-engine:local"         # required with mocks while the engine is unpublished
port = 8080

[mocks.resend]
backend = "local"               # default; "hosted" is reserved (see below)
spec = "../specs/resend.yaml"
overlay = "../catalog/resend/overlay.yaml"   # optional
seed = "../catalog/resend/seed.json"         # optional
handlers = "../catalog/resend/handlers.py"   # optional: Python handlers the overlay names
seed_random = 1                 # optional, passed to the engine
strict = true                   # optional, passed to the engine
```

### Setup steps

`[[services.<name>.setup]]` entries prepare a service before it starts: installing dependencies, running migrations, generating code. They run in order, in the service's `path` with its environment, after everything it `needs` is ready, so a migration finds its database. They run at `up`, when a running stack grows, and on every restart; services run with `--external` skip them.

| Key | Meaning |
| --- | --- |
| `name` | required; unique within the service, and labels its output (`backend | setup:migrate | Applying 0042…`) |
| `run` | required; run via `sh -c`, with templates as in the service's `run` |
| `inputs` | optional globs relative to `path`; `**` matches any depth but skips hidden directories and `node_modules` unless the glob names them |

A step with `inputs` is fingerprinted: its command, the service's environment and the contents of every file its inputs match. When nothing changed since it last succeeded, it is skipped (`setup: install (unchanged)`). A step without `inputs` runs on every start. The fingerprint is taken after the step, so one that rewrites its own inputs (`npm install` and `package-lock.json`) settles. `proteus up --setup` and `proteus restart <service> --setup` run every step regardless, and `proteus plan` shows which would run and why.

While its steps run, a service is `setting up`. A failing step fails the start as a failed readiness check does, and setup time does not count against `ready_timeout`. Fingerprints live in `.proteus/<stack.name>/setup/`; `proteus down --volumes` deletes them, since a migration recorded against a database that is gone must run again. A fingerprint cannot see that a container without a volume starts empty every time, so `proteus check` warns about steps with `inputs` on services that need such infra.

### Secrets

Secrets are per developer and live in `.proteus.env` beside the stack file (`name=value` lines, mode 0600; `proteus init` adds it to `.gitignore`). A secret's value comes from, first match wins:

1. the shell's environment variable of the same name;
2. `.proteus.env`;
3. its source: `generate = "hex32"` makes one, `command` runs once via `sh -c` in the stack directory and uses its trimmed output. The value is saved to `.proteus.env`.

A secret declared as `{}` has no source: each developer sets it in `.proteus.env`, and `proteus check` warns while it is missing. Sources run only for secrets the components being started reference, so `up web` never runs a command only `backend` needs. `.proteus.env` is read again on every start and restart, so edit it and restart the service. To fetch a value again (a rotated token), delete its line. Secrets generated by older versions in `.proteus/<stack.name>/secrets.json` move to `.proteus.env` on the next `up` with their values.

### Templates

`{{ ref }}` (whitespace optional) is expanded in `run`, `ready`, `url` and `env` values. `$VAR` in `run` is left to the shell.

| Reference | Value |
| --- | --- |
| `{{port}}`, `{{url}}` | the current block's own port and url |
| `{{<name>.port}}`, `{{<name>.url}}` | another service, infra entry or mock |
| `{{secrets.<name>}}` | a stack secret |
| `{{env.<NAME>}}` | the invoking shell's environment |

A service's `url` defaults to `http://127.0.0.1:<port>`; an infra entry's is whatever it declares; a mock's is `http://127.0.0.1:<proteus.port>/<mock name>`.

### Defaults

| Setting | Default |
| --- | --- |
| `ready_timeout` | 60s |
| stop grace | 10s: SIGTERM to the process group, then SIGKILL |
| `[proteus] image` / `port` | none, required with mocks (preview) / `8080` |
| infra `container_port` | the infra `port` |
| mock `backend` | `local` |

## Commands

```sh
proteus init                       # write a commented starter proteus.stack.toml
proteus check                      # validate the stack file
proteus plan web                   # selection, start order, absent deps, resolved env; starts nothing
proteus up                         # default profile (or all services)
proteus up full                    # a profile
proteus up web worker              # specific services; their infra and mocks follow
proteus up web                     # from another terminal: start web in the running stack
proteus up --no-tui                # plain prefixed logs even on a terminal
proteus up --setup                 # run every setup step, even unchanged ones
proteus up -d api                  # start in the background; returns once it is up
proteus status                     # state, port and PID or container of every component
proteus logs backend -f            # follow one component; omit the name for all (-n sets the line count)
proteus restart backend            # restart one host service of the running stack
proteus restart backend --setup    # ... running its setup steps even if unchanged
proteus env backend                # print `export` lines for running a service yourself
proteus down                       # stop the stack, or clean up after an `up` that died
proteus down --volumes             # ... and remove the compose volumes and setup fingerprints
proteus version
```

`up` stays in the foreground unless [detached](#detached-up) with `-d`. On a terminal it shows the [split-screen UI](#interactive-up); otherwise (or with `--no-tui`) it prefixes and colours each component's logs (`--no-color` disables colour). On Ctrl-C, SIGTERM or a closed terminal (SIGHUP) stops the host processes and then runs `docker compose down` (volumes kept). A second Ctrl-C during that teardown kills the host processes at once and exits, leaving any containers for `proteus down`.

## Interactive up

On a terminal, `proteus up` shows a split-screen UI: services, infra and mocks on the left, logs on the right.

```
┌ acme ─ services ─────────────────┐┌ logs: backend ─────────────────────────────┐
│› ● backend   ready     8000  4242││GET /api/v1/orgs 200                        │
│  ○ web       absent    8080      ││GET / 200                                   │
│  ◌ worker    starting            ││…                                           │
│  ● postgres  healthy   5432      ││                                            │
│  ● proteus   healthy   8090      ││                                            │
└──────────────────────────────────┘└────────────────────────────────────────────┘
 ↑/↓ select · enter logs · a all logs · s start · x stop · r/R restart/+setup · pgup/pgdn scroll · G follow · q quit
```

Services come first, sorted by name, then infra, sorted, then the Proteus engine as one `proteus` row for every mock. Each row shows the state, the port and, for a running service, its PID. `●` is ready or healthy, `◌` setting up, starting or stopping, `○` absent, stopped or down, `◆` external and `✕` failed or exited. The pane scrolls to keep the selected row in view.

| Key | Action |
| --- | --- |
| `↑` / `↓` (`k` / `j`) | select a component |
| `enter` | show the selected component's logs |
| `a` | show every component's logs, prefixed as in plain mode |
| `s` | start the selected service, with its missing needs |
| `x` | stop the selected service; its dependants keep running |
| `r` | restart the selected service |
| `R` | restart the selected service, running its setup steps even if unchanged |
| `PgUp` / `PgDn` | scroll the logs |
| `G` / `End` | follow new output again |
| `q`, Ctrl-C | stop the whole stack |

The log pane follows new output until you scroll up. The UI keeps the last 5000 lines per component; the files in `logs/` are unchanged. The bottom bar shows the last notice, such as a failed start. Infra and mocks are read-only rows and are never stopped while the stack runs. After `q` or Ctrl-C the UI shows the teardown, and a second Ctrl-C force-kills as in plain mode.

A service is `absent` (not selected), `setting up`, `starting`, `ready`, `stopped` (stopped by you with `x`), `exited (code N)` or `external`; infra and the Proteus engine are `starting`, `healthy` or `failed`. During teardown every component shows `stopping`, then `stopped` for a service or `down` for infra and the engine. A stopped service stays part of the stack: its URL still resolves for others, and `s` starts it again. When every service has exited or been stopped the UI stays up so you can fix the problem and start again; plain mode still tears down once every service has exited.

### Plain mode

`--no-tui`, or stdout that is not a terminal (a pipe, CI), prints prefixed logs exactly as before, plus `! <notice>` lines for starts and stops requested while the stack runs.

### Growing a running stack

Start more services without restarting anything by running `proteus up` from another terminal:

```sh
proteus up web
```

It asks the running `up` to start the services that are not running, with the infra, mocks and services they need, and prints one line per service and exits:

```
started web
backend was already running
worker started as a dependency of web
failed to start web: port 8080 is in use
```

It exits 1 only if a start failed, and the stack keeps running either way. A start requested while the initial startup is still running waits for it to finish. `--external` and `--keep-going` apply at startup only and are an error against a running stack; `--no-tui` is ignored.

Things to know when a stack grows:

- A running service keeps the environment it started with. If it references a service started later (`{{web.url}}` resolved to `""`), a notice says so: `backend references web; restart it to pick up web's URL`.
- `r`, `proteus restart` and the control socket's restart resolve the environment again against the current stack, so a restart picks up the URLs of services started since.
- Adding a mock that was not running recreates the Proteus engine container to load its config, which resets the state of every mock. The notice reads `proteus restarted to add mock <m>; mock state was reset`.

## Detached up

`proteus up -d [profile|service...]` starts the stack in the background, like `docker compose up -d`. It re-executes itself as a supervisor in a new session, detached from the terminal, which runs the plain-mode session until `proteus down` stops it; it never tears down on its own. `--external` and `--keep-going` pass through as usual.

The command waits until startup finishes, then prints the `proteus status` table and exits 0. If startup fails, the supervisor tears down as usual, and the command prints `up failed; last lines:` with the last 20 lines of the supervisor's output and exits 1. If startup is still running after every selected service's `ready_timeout` plus 120s for compose (time spent setting up is not counted), it prints `still starting after <d>; see 'proteus status'` and exits 0, leaving the stack running.

The supervisor's own output (the plain prefixed stream) is appended to `.proteus/<stack.name>/logs/up.log`; the per-component logs are unchanged. Follow the stack with `proteus logs -f` (or `proteus logs up -f` for the supervisor's stream, which `proteus logs` leaves out when no name is given). `up.log` and the component logs are append-only; to clear them, run `proteus down` and delete `.proteus/<stack.name>/logs`. `status`, `restart`, `up <more>` and `down` work against a detached stack as against a foreground one. `-d` against a stack that is already up starts the missing services, as `proteus up <more>` does.

## Selected, external and absent

Every component is in one of three states for a run:

- **Selected**: started by `proteus` (named, or pulled in by a profile or `needs`). Infra and mocks that selected services need are started too.
- **External**: you run it yourself (`--external <service>`). `proteus` does not start it, but its `port` and `url` resolve for dependants, which wait for its readiness check.
- **Absent**: a service nobody selected. Dependants still start, with a warning for each unmet dependency, and references to it resolve to `""`.

## Failures

Startup is fail-fast: if an infra healthcheck, the Proteus health check or a service's readiness check fails or times out, or a service exits before it is ready, `up` stops everything it started, prints the failing component's last log lines and exits non-zero. `--keep-going` instead reports the failed component as absent in `status` and carries on, printing `! <dependant> needs <component>, which failed to start` for each dependant; the dependant's environment keeps the failed component's URL. A service that exits later is reported with its exit code; the others keep running. There are no automatic restarts, but `proteus restart <service>` also starts a service that exited or failed to start.

If `up` was killed hard, the next `up` (or `proteus down`) finds the stale run record, kills the recorded process groups and runs `docker compose down`. Process groups recorded before the machine last booted are not touched, since their ids may now belong to unrelated processes.

`proteus down` against a live `up` interrupts it and waits up to 90s for its teardown to finish.

### Startup and readiness

Services start one at a time in dependency order, each once the previous is ready (a v1 simplification: independent services do not start in parallel). The default readiness check is a TCP connect to `127.0.0.1:<port>`, so bind dev servers to `127.0.0.1` or all interfaces, not only to `::1` or a LAN address. Python buffers output when it is not writing to a terminal; set `env.PYTHONUNBUFFERED = "1"` on Django and other Python services so their prints appear promptly.

## State and logs

Everything generated lives in `<stack file dir>/.proteus/<stack.name>/`: `compose.yaml`, `proteus/proteus.toml` (mounted at `/config/proteus.toml`), setup fingerprints, the run record, the control socket, `logs/<component>.log` and, for a detached `up`, `logs/up.log`. Secrets live beside the stack file in `.proteus.env`. Add `.proteus/` and `.proteus.env` to `.gitignore` (`proteus init` does when a `.gitignore` exists). Nothing is ever written into a service's repo; environment is injected into child processes only.

## Run one service from your IDE

Start the rest of the stack with the service marked external, then run the service from your debugger with the environment `proteus` would have given it:

```sh
proteus up web --external backend     # waits for backend on its port
eval "$(proteus env backend)"         # in the shell or run configuration of your IDE
python manage.py runserver 127.0.0.1:8000
```

## A complete example

Stack files usually live in their own folder or repo beside the code they run. A stack for a made-up product, `acme`, with a Django API, a Next.js app, Postgres and a mocked email API:

```toml
[stack]
name = "acme"

[profiles]
full = ["backend", "worker", "web"]
web-only = ["web"]
default = "full"

[services.backend]
path = "../acme/backend"
run = "poetry run python manage.py runserver 127.0.0.1:{{port}}"
port = 8000
needs = ["postgres", "resend"]
env.DATABASE_URL = "{{postgres.url}}"
env.RESEND_BASE_URL = "{{resend.url}}"
env.PYTHONUNBUFFERED = "1"      # prints appear in the log stream at once

[services.web]
path = "../acme/web"
run = "npm run dev -- --port {{port}}"
port = 3000
needs = ["backend"]
env.NEXT_PUBLIC_API_URL = "{{backend.url}}"

[infra.postgres]
image = "postgres:17"
port = 5432
env = { POSTGRES_USER = "acme", POSTGRES_PASSWORD = "acme", POSTGRES_DB = "acme" }
healthcheck = "pg_isready -U acme"
url = "postgres://acme:acme@127.0.0.1:{{port}}/acme"

[proteus]
image = "proteus-engine:local"  # the published engine image is not available yet

[mocks.resend]
spec = "../specs/resend.yaml"
```

## Mocks (preview)

Mocks are a preview: the Proteus engine image (`ghcr.io/oneroar/proteus-engine`) is not published yet, so a stack that declares mocks must set `[proteus] image`. Build the engine locally as `proteus-engine:local` (`make -C ../proteus-engine docker-build`) and point `[proteus] image` at it. Without it, `proteus check` reports `proteus.image: required with mocks while the Proteus engine image is unpublished; ...`. Stacks without mocks need neither Docker for the engine nor the image.

`examples/mocks` is the basic example plus a mocked Greeter API, built from `examples/mocks/specs/greeter.yaml`:

```sh
proteus up --stack examples/mocks/proteus.stack.toml
curl http://127.0.0.1:18082/check     # {"db":"ok","greeting":{"id":"...","name":"demo",...}}
```

## For AI agents

An agent can write and verify a stack file without guessing:

- `proteus agent-guide` prints the workflow and judgment calls ([docs/agents.md](docs/agents.md)); [skills/proteus-stack](skills/README.md) is the same guide as a Claude Code skill.
- `proteus schema` prints the JSON Schema for `proteus.stack.toml`; files from `proteus init` carry a `#:schema` line so editors validate them.
- `proteus check --json`, `proteus plan --json` and `proteus status --json` print machine-readable results.

## Free and hosted

Mocks run on the free, self-hosted Proteus engine: in-memory, single-developer state. `backend = "hosted"` is reserved for a future hosted tier (persistence, team sharing, webhook delivery, request history) and is rejected for now with `mocks.<name>.backend: "hosted" is not available yet; use "local"`. The environment wiring will be identical for both.

## Development

```sh
make build        # bin/proteus
make lint test    # gofmt, go vet, unit tests
make test-docker  # end-to-end acceptance tests against examples/basic and examples/mocks
```

`make test-docker` needs Docker. The `examples/mocks` test also needs an engine image tagged `proteus-engine:local` (`make -C ../proteus-engine docker-build`) and is skipped without it, as it is in CI until the engine image is published.

### Releasing

Every push to `main` that passes CI is released. [versioner](https://github.com/DragosDumitrache/versioner) picks the version from the last `v*` tag: new commits bump the patch number. To release a new minor or major version, raise `minor` or `major` in `version.json` in the pull request (for example `"minor": "2"` releases `v0.2.0`). The `release` job then tags the commit and GoReleaser publishes the archives, the GitHub release and the Homebrew cask.

Licensed under MIT. Commits are signed off (DCO).
