# Troubleshooting

Each entry starts with what you see. When a start fails, `proteus` prints the failing component's last log lines; `proteus logs <name> -n 100` shows more, and the full logs are in `.proteus/<stack name>/logs/`.

## A service is never ready

`backend failed to start: 127.0.0.1:8000 not ready after 1m0s`

Proteus considers a service ready when something accepts a TCP connection on `127.0.0.1:<port>`, or when its `ready` URL answers.

- **It listens somewhere else.** Many dev servers bind to `localhost`, which can resolve to IPv6 `::1` only, or to a LAN address. Pass the address explicitly in `run`: `runserver 127.0.0.1:{{port}}`, `--host 127.0.0.1`, or `0.0.0.0`.
- **It ignores the port.** `{{port}}` only helps if `run` passes it on. Check the command in `proteus plan`, and check the port the service's own log says it chose.
- **It is just slow.** The first start after a dependency change can take a while. Raise `ready_timeout` (default `60s`) on that service; time spent in setup steps does not count against it.
- **The `ready` URL is wrong.** It must answer with a 2xx or 3xx status. Try it with `curl` while the service runs.

## A service's logs are empty or arrive late

Python buffers its output when it is not writing to a terminal, so prints show up in bursts or only at exit. Set `env.PYTHONUNBUFFERED = "1"` on Python services. Other runtimes with the same behaviour usually have a similar flag.

## Port in use

`port 5432 for postgres is in use by pid 812`

Something already holds that host port: a database you installed yourself, another Proteus stack, or a run of this one that didn't stop cleanly. Stop it, or give the component a different `port`. For infra, change `port` and keep `container_port` at the image's default; everything that uses `{{postgres.url}}` follows automatically.

## The last run was killed

After a crash, a closed laptop or `kill -9`, processes or containers can be left behind. The next `proteus up` finds the leftover run and cleans it up first; `proteus down` does the same without starting anything.

## The database is empty, but setup says `unchanged`

`setup: migrate (unchanged)`, and the app fails on missing tables.

A step with `inputs` is skipped when its files haven't changed since it last succeeded. It can't tell that the database was emptied underneath it, for example when the volume was removed with `docker volume rm` or the infra entry has no `volumes`.

- Run every step once: `proteus up --setup`, or `proteus restart backend --setup` (`R` in the UI) for one service.
- Start from scratch: `proteus down --volumes` removes the volumes and the remembered setup state together.
- If the database has no volume on purpose, remove `inputs` from the migrate step so it runs on every start. `proteus check` warns about this case.

## A setup step fails

`setup step "install" failed: exit status 1`

The step's output is in the service's log, prefixed `setup:install`. Steps run in the service's `path` with the service's `env`, in `sh -c`, not your interactive shell. A tool your shell profile puts on `PATH` (via `nvm`, `pyenv`, `asdf` and the like) may be missing. Use the tool's full path, or make sure the stack is started from a shell where the tool works.

## A secret has no value

`secrets.stripe_test_key: not set; add stripe_test_key=… to .proteus.env`

The secret is declared as `{}`, so each developer provides it. Add the line to `.proteus.env` beside the stack file, or export a shell variable of the same name. `proteus check` lists every such secret that is still missing.

`secrets.npm_token: command "gh auth token" failed: …`

The secret's `command` failed, and its last lines of error output follow. Run the command yourself in the stack folder. It runs without a terminal, so it can't prompt for a password or a login. Sign in to the tool first (`gh auth login`), then start again.

## A token was rotated

Proteus fetches a `command` secret once and keeps the value in `.proteus.env`. Delete its line and restart the service; the command runs again.

## `.proteus.env` holds your secrets but git does not ignore it

Add `.proteus.env` (and `.proteus/`) to the `.gitignore` of the repo that holds the stack file. If it was committed already, remove it with `git rm --cached .proteus.env` and rotate whatever it contained.

## A service gets an empty URL

`WEB_ORIGIN=http://localhost:` in `proteus plan`, or this notice while the stack runs: `backend references web; restart it to pick up web's URL`.

A reference to a service that isn't running resolves to an empty string. Either start that service too, or restart the dependant after starting it (`r` in the UI, or `proteus restart backend`), so it reads the environment again.

## `unknown key` for something the docs describe

`services.web.setup: unknown key`

Your `proteus` is older than these docs. Check `proteus version`, upgrade (`brew upgrade proteus`), and make sure the binary on your `PATH` is the one you upgraded (`which -a proteus`).

## macOS refuses to open the binary

Binaries downloaded from the releases page are not signed yet. Install with Homebrew, which clears the quarantine flag, or clear it yourself: `xattr -d com.apple.quarantine ./proteus`.
