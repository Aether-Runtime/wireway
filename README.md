# Wireway

The event server serves event payloads for at most 30 days. It never receives your triggers, commands, run logs, working directories or host secrets. It stores account identifiers, hashed credentials, source links, hook names, delivery IDs and sequence numbers to authenticate hosts and route events. See [server operations](server/README.md) for retention and backup details.

Wireway runs a command in a directory when an event matches a TOML trigger. Each thread runs one turn at a time. Different threads can share a directory and run concurrently. A command can subscribe to future events and exit. The next matching event starts another command with the same thread ID.

**Trust every installed trigger and every checkout it executes.** Commands run as your user with access to your files, network, and daemon socket. Use an isolated host for untrusted projects. Review example files before installing them. Event bodies can contain untrusted text and sensitive data.

## Build

Linux and macOS hosts need Go 1.26 or later to build from source. The CLI uses pure Go SQLite. The separate server module uses PostgreSQL.

```sh
make build
export PATH="$PWD/bin:$PATH"
wireway check --static examples/triggers/
```

For a prebuilt release, add the extracted binary directory for your operating system to PATH instead. Keep the binary there if installing it as a service.

## Upgrade

Coming from the previous name? Follow the [migration guide](docs/upgrade.md) before starting Wireway. It shows how to keep your run history, thread IDs, subscriptions and credentials. Wireway uses its own configuration and state directories.

## Run locally in two terminals

Local runs, schedules and run-completion events work offline. On a new host, prepare the configuration in the first terminal. This example keeps an existing config intact.

```sh
cfg="${XDG_CONFIG_HOME:-$HOME/.config}/wireway"
mkdir -p "$cfg/triggers" "$HOME/wireway"
if [ ! -f "$cfg/config.toml" ]; then
  printf 'path = "%s"\n' "$PATH" > "$cfg/config.toml"
fi
wireway daemon
```

In the second terminal, put the same binary directory on PATH and run the following.

```sh
cd "$HOME/wireway"
wireway check
printf 'hello\n' | wireway run -- cat
wireway run --thread ticket-7 -- sh -c 'echo "$WIREWAY_THREAD $WIREWAY_THREAD_TURN"'
wireway run --thread ticket-7 -- sh -c 'echo "$WIREWAY_THREAD $WIREWAY_THREAD_TURN"'
wireway runs
wireway events --on wireway.run.finished
```

The two commands print the same UUID and turns 1 and 2. A command passed after `--` is an argument vector. For a shell pipeline, explicitly pass `sh -c '...'`. A command string inside a trigger is already interpreted by the configured shell.

Try a subscription that reacts once to a failed run. The deliberate failure returns 1 to the terminal and records the command's exit code of 3.

```sh
wireway on wireway.run.failed --once --dir "$PWD" -- echo 'Caught {reason} for {run}'
wireway run -- sh -c 'exit 3'
wireway runs
# Use the delivery ID from the list
wireway runs log RUN_ID
```

For a persistent service, stop the foreground daemon first. Run `wireway daemon install` in a terminal whose PATH includes Wireway and the commands you want to invoke. This creates a systemd user service on Linux or a launchd user service on macOS. Reinstall to refresh PATH. `wireway daemon uninstall` removes the service definition and keeps your data.

## Add a trigger

Save this as `report.toml`. The default directory is the first root followed by the trigger name. Wireway creates it on demand.

```toml
on = "schedule"
schedule = { cron = "0 9 * * 1-5", tz = "America/Los_Angeles" }
run = "date -u >> mornings.txt"
limits = { time = "30s" }
```

```sh
wireway check --static report.toml
wireway add report.toml
wireway triggers
wireway status
```

When the daemon is running, `wireway add` waits for it to load the file. With the daemon stopped, the file loads on the next start.

Wireway checks the tools a trigger needs when it loads the trigger and when an event matches. Installing a missing tool lets the next matching event run immediately. Use `wireway check` or `wireway triggers` to refresh all installed triggers on demand. `wireway status` shows the last result. To retry an earlier skipped event, run `wireway events replay ID`.

To run once, replace the schedule table with `schedule = { at = 2030-01-01T09:00:00-08:00 }`. Use an unquoted TOML offset datetime. A late daemon runs a missed schedule once and reports skipped occurrences.

## Connect GitHub (no tunnel, no server, no repo admin)

Wireway can poll GitHub outbound directly inside `wireway daemon` using your existing `gh` login — one background process, zero open ports, zero tunnels, and zero repository admin permissions (works on corporate laptops):

```sh
wireway daemon install
```

On a fresh host with `gh` authenticated, `wireway daemon install` sets `server = "local"` and populates `[identities] github` automatically. It polls GitHub's `/notifications` API (respecting `X-Poll-Interval` and `If-Modified-Since`), your open PRs (reviews + inline comments, Check Runs + Commit Statuses, merge/close), and assigned issues.

To customize what gets polled (or point at GitHub Enterprise Server), add an optional `~/.config/wireway/serve.toml` using GitHub's own search qualifiers and event names:

```toml
[github]
# api_url = "https://github.corp.com/api/v3"  # optional GitHub Enterprise Server
interval = "30s"
events = ["issues", "pull_request", "pull_request_review", "issue_comment", "check_suite"]
queries = [
  "repo:owner/name is:pr author:@me",
  "repo:owner/name is:issue label:agent",
]
```

Existing items are baselined on the first poll without firing, and deterministic delivery IDs prevent duplicates across restarts and laptop sleep.

## Self-host webhooks (instant delivery & generic hooks)

When you want sub-second webhook delivery, Linear webhooks, or generic HTTP hooks, run the built-in SQLite event server from the same `wireway` binary. It generates and persists its own auth token and webhook secrets on first start (under `~/.local/state/wireway/server.db`) and requires no accounts or external database.

**On an always-on box** (behind an HTTPS reverse proxy that forwards WebSockets):

```sh
wireway serve --listen 127.0.0.1:8090 --public-url https://hooks.example.com
```

**On a laptop** using a quick tunnel (`cloudflared`, `ngrok`, or Tailscale Funnel):

```sh
cloudflared tunnel --url http://127.0.0.1:8090
# Or: ngrok http 8090
# Use the printed HTTPS address:
wireway serve --listen 127.0.0.1:8090 --public-url https://<your-tunnel-host>
```

`wireway serve` prints newly generated secrets only once to an interactive terminal (never to service logs). Run `wireway serve credentials` at any time to display the token and webhook secrets. Listening on any non-loopback address without `--no-auth` requires `--public-url`. Point your host at the server and wire up a GitHub repository in two commands:

```sh
wireway login --server https://hooks.example.com --token <token>
wireway hook github owner/repo
```

`wireway hook github` uses `gh api` to create the repository webhook with your server's URL, secret and required events (`issues`, `pull_request`, `pull_request_review`, `issue_comment`, `check_suite`). To enrich inline PR review comments and PR comment metadata, `wireway serve` uses `GITHUB_TOKEN` when set and otherwise falls back to `gh auth token`.

For localhost or Tailscale setups where the network handles access control, pass `--no-auth` to `wireway serve` (only allowed on loopback or Tailscale listen addresses, and refused when `--public-url` is set) and run `wireway login --server http://127.0.0.1:8090` (or set `server` directly in `config.toml` with no token).

```toml
shell = "/bin/sh"
path = "/usr/local/bin:/usr/bin:/bin"
roots = ["~/wireway", "~/wt"]
max_runs = 8
server = "local" # or "https://hooks.example.com" for webhooks

# Optional: needed for triggers using `{ is = "me" }`.
[identities]
github = "your-handle"
linear = "you@example.com"
```

Create generic webhooks on the same server:

```sh
wireway hook create deploy
wireway events --on webhook.deploy --follow
```

The hook URL contains a secret. Send JSON or plain text by POST and optionally provide an `Idempotency-Key`. Hook data includes request headers, so avoid sending other credentials. Example trigger for that hook follows.

```toml
on = "webhook.deploy"
match = { "body.stage" = "staging" }
thread = "{body.service}"
run = "printf '%s\n' {body.service}"
```

For multi-tenant PostgreSQL deployments, see [server operations](server/README.md). `wireway login` automatically detects whether a server uses static token auth, no auth, or the hosted device flow via `GET /v1/info`.

The host stores its config and triggers under `$XDG_CONFIG_HOME/wireway`, defaulting to `~/.config/wireway`. Keep `secrets.toml` a regular file with mode 0600. Declare the required names in each trigger. The token, socket, SQLite database and run output live under `$XDG_STATE_HOME/wireway`, defaulting to `~/.local/state/wireway`. Protect the state directory. Output can contain secrets. Run-completion events include a 4 KiB stdout tail and remain local.

## Operating the queue

- `wireway help` lists commands. Use `--json` before the argument separator. Streamed output frames contain base64-encoded bytes in `stdout` or `stderr`. Event listings are JSON lines.
- `wireway triggers test NAME --event FILE_OR_ID` prints the match, directory, and rendered commands without executing them. `wireway events schema TYPE` prints example fields and an envelope.
- `wireway run --detach -- COMMAND` prints a run ID. Use `wireway runs wait ID`, `wireway runs log ID` or `wireway runs cancel ID`. Exit statuses are 0 for success, 1 for command failure, 64 for usage, 75 for lost runs or daemon unavailability, 78 for refusal and 124 for time limits.
- `wireway on TYPE --match key=value --until OTHER_TYPE -- COMMAND` inside a run joins the caller's directory and thread. Subscriptions can inherit the repository, required secrets and time limit. Catch-up begins at the run's start unless changed with `--since`. Outside a run, supply `--dir`.
- `wireway status` shows stream gaps, queued work, red triggers and skipped schedules. A stream gap means the server can no longer supply part of your history. Check the source for missed activity.
- On restart, interrupted runs become lost and queued jobs continue. Review side effects before retrying any lost run. A disconnected live stdin pipe cannot be reconstructed.

## Verify the build

Use Python 3 and Git for the test fixtures. Point `WIREWAY_TEST_DATABASE_URL` at an isolated PostgreSQL database where the test user can create schemas. Each server test uses its own temporary schema. All provider fixtures run on loopback.

```sh
export WIREWAY_TEST_DATABASE_URL='postgres://user:password@localhost:5432/wireway_test?sslmode=disable'
make verify
```

This runs both modules' vet and test commands plus the static recipe check. The timeout test takes about 70 seconds. For just the server integration suite use `make integration`. Without the database variable, plain `go test ./...` in `server/` skips database-dependent cases. CI supplies PostgreSQL 17.

See [the lifecycle test](examples/lifecycle.py), [recipe setup](examples/README.md), [implementation notes](docs/architecture.md), and [the draft with updated naming](docs/spec.md). The Apache 2.0 license covers this implementation.
