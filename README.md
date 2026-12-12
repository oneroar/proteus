# proteus

`proteus` runs your local development stack from one file. Your services run on the host from your own checkouts, with your toolchain, hot reload and debugger. Databases and other infrastructure run in Docker. Proteus starts everything in dependency order, waits until each piece is ready, prepares each service before it starts (dependency installs, migrations), hands every service the URLs and secrets it needs, and stops it all on Ctrl-C.

```sh
proteus up          # the whole stack, with a split-screen UI of states and logs
proteus up web      # just web and what it needs; from another terminal, adds it to the running stack
proteus down
```

macOS and Linux. Docker is only needed for stacks with infra.

## Why Proteus

- **Docker Compose** runs everything in containers. That suits databases, but the code you are editing is better run from your checkout, where reload and breakpoints just work. Proteus keeps Compose for the infra and runs your services natively, wired to it.
- **Procfile runners** (`foreman`, `overmind`, `honcho`) start processes side by side. They don't know that the API needs Postgres to be healthy and migrated first, which port each service got, or that a dependency install is due because the lockfile changed.
- **Tilt** and similar tools centre on building images and deploying them, usually to Kubernetes, configured in a programming language. Proteus needs no cluster, and no image builds for your own code: one TOML file that a person can read and an AI agent can write and check.

## Install

```sh
brew install oneroar/tap/proteus
go install github.com/oneroar/proteus/cmd/proteus@latest   # or with Go
```

Archives for macOS and Linux (amd64 and arm64) are attached to every [release](https://github.com/oneroar/proteus/releases). The binaries are not signed yet; the Homebrew cask clears macOS's quarantine flag for you.

## Quick start

You need Proteus, Docker and `python3`. In an empty directory, save this as `proteus.stack.toml`:

```toml
[stack]
name = "hello"

[services.web]
path = "."
run = "python3 -m http.server {{port}} --bind 127.0.0.1"
port = 18080
needs = ["postgres"]
env.DATABASE_URL = "{{postgres.url}}"

[[services.web.setup]]
name = "page"
run = "echo \"web reaches postgres at $DATABASE_URL\" > index.html"

[infra.postgres]
image = "postgres:17"
port = 15432
container_port = 5432
env = { POSTGRES_PASSWORD = "dev" }
healthcheck = "pg_isready -U postgres"
url = "postgres://postgres:dev@127.0.0.1:{{port}}/postgres"
```

Then:

```sh
proteus plan      # what would start, in which order, with which environment
proteus up        # Postgres, then the setup step, then web; q or Ctrl-C stops it all
```

From another terminal, `curl http://127.0.0.1:18080` prints `web reaches postgres at postgres://postgres:dev@127.0.0.1:15432/postgres`. Proteus started Postgres, waited for its healthcheck, ran the setup step with the service's environment, started `web` and waited for its port. Run `proteus up -d` to do the same in the background, and `proteus down` to stop it.

## Next

- [Getting started](docs/getting-started.md): put your own project on Proteus, step by step, with the decisions a stack file cannot make for you.
- [Reference](docs/reference.md): every key, command, state and default.
- [Troubleshooting](docs/troubleshooting.md): symptoms and fixes.
- [For AI agents](docs/agents.md): `proteus agent-guide` prints this guide, and [skills/proteus-stack](skills/README.md) is the same guide as a Claude Code skill.

Mocks of third-party APIs, served by the [Proteus engine](https://github.com/oneroar/proteus-engine), are a preview; see [Mocks](docs/reference.md#mocks-preview).

## Development

```sh
make build        # bin/proteus
make lint test    # gofmt, go vet, unit tests
make test-docker  # end-to-end acceptance tests against examples/basic and examples/mocks
```

`make test-docker` needs Docker. The `examples/mocks` test also needs an engine image tagged `proteus-engine:local` (`make -C ../proteus-engine docker-build`) and is skipped without it, as it is in CI until the engine image is published. `examples/basic` (needs Go) is a client and an API on the host with Postgres in a container: `proteus up --stack examples/basic/proteus.stack.toml`.

### Releasing

Every push to `main` that passes CI is released, unless nothing but `README.md` and `docs/` changed since the last release. [versioner](https://github.com/DragosDumitrache/versioner) picks the version from the last `v*` tag: new commits bump the patch number. To release a new minor or major version, raise `minor` or `major` in `version.json` in the pull request (for example `"minor": "2"` releases `v0.2.0`). The `release` job then tags the commit and GoReleaser publishes the archives, the GitHub release and the Homebrew cask.

Licensed under MIT. Commits are signed off (DCO).
