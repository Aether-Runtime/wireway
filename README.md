# Wireway

Wireway runs local commands and resumable agent threads when GitHub, Linear, schedule, or webhook events happen. Each thread runs one turn at a time in its own working directory, with zero servers, tunnels, or repo admin permissions required.

## Quick start (works on a work laptop)

Requires [`gh`](https://cli.github.com/) logged in (`gh auth status`) and your agent CLI (e.g. `claude`) on `PATH`.

```sh
brew install Aether-Runtime/tap/wireway
```

(The Homebrew formula also installs the `ww` symlink.)

### 1. Enable local polling and start the daemon

Save `~/.config/wireway/config.toml` and install the background service (`launchd` on macOS, `systemd` on Linux — which also records your `PATH`):

```toml
# ~/.config/wireway/config.toml
server = "local"
roots = ["~/wireway", "~/wt"]

[identities]
github = "you"
```

```sh
wireway daemon install
```

Add a repo-scoped query to `~/.config/wireway/serve.toml` (see [examples/serve.toml](examples/serve.toml); Linear polling works the same way with `LINEAR_API_KEY` or a `chmod 600` `api_key_file` and a `[linear]` block using Linear's native GraphQL `IssueFilter`):

```toml
# ~/.config/wireway/serve.toml
[github]
# api_url = "https://github.corp.com/api/v3"  # optional GitHub Enterprise Server
interval = "30s"
queries = [
  "repo:you/web is:pr author:@me",
  "repo:you/web is:issue label:agent",
]

# Optional: poll Linear in the same daemon (set LINEAR_API_KEY or a chmod 600 api_key_file)
# [linear]
# mode = "poll"
# api_key_file = "~/.config/wireway/linear-key"
# interval = "30s"
# [linear.filter]
# team = { key = { eq = "ENG" } }
# labels = { name = { eq = "agent" } }
```

### 2. Add your first trigger: resumable PR review bot (zero scripts)

No helper scripts or worktrees needed. Save `~/.config/wireway/triggers/review.toml` and open a PR:

```toml
# ~/.config/wireway/triggers/review.toml
[defaults]
match = { repo = "you/web", draft = false, "head.fork" = false }
thread = "{repo}:review-{number}"

[[trigger]]
name = "review"
on = ["github.pull_request.opened", "github.pull_request.ready"]
run = 'claude -p --session-id {thread} "Review PR #{number} in {repo} with gh pr diff and post inline findings with gh api."'

[[trigger]]
name = "re-review"
on = "github.pull_request.updated"
run = 'claude -p --resume {thread} "New push to PR #{number}. Re-check with gh pr diff if prior findings were fixed and post a follow-up review."'
```

Verify everything is wired up (including that your poll queries cover your triggers):

```sh
wireway check
wireway status
```

Existing open issues and PRs are baselined on the first poll without firing, and deterministic delivery IDs prevent duplicate runs across restarts and laptop sleep. (See [examples/triggers/review-prs.toml](examples/triggers/review-prs.toml) if you also want an isolated git worktree to run tests locally.)

### 3. Full coding lifecycle: issue → PR → CI/review fixes → cleanup

For a stateful coding agent that works in its own git worktree, copy the bundled helper scripts and prompts into `~/.config/wireway/` (wireway adds `~/.config/wireway/bin` to `PATH` automatically; Homebrew installs `examples/` under `$(brew --prefix wireway)/share/wireway/examples`):

```sh
ex="$(brew --prefix wireway)/share/wireway/examples"
cp -R "$ex/bin" "$ex/prompts" ~/.config/wireway/
mkdir -p ~/wt/web
```

Save `~/.config/wireway/triggers/implement-github.toml`:

```toml
# ~/.config/wireway/triggers/implement-github.toml
[defaults]
match = { repo = "you/web" }
limits = { time = "3h" }

[[trigger]]
name = "implement-github"
on = "github.issue.labeled"
match = { label = "agent", "actor.name" = { is = "me" } }
dir = "~/wt/web/ww-{number}"
ensure = "create-worktree ~/code/web ww-{number} {dir}"
thread = "{repo}:ww-{number}"
run = 'claude-thread {thread} "$(cat ~/.config/wireway/prompts/implement.md)"'
requires = [{ cli = "claude" }, { cli = "gh" }]

[[trigger]]
name = "follow-up"
on = ["github.check.failed", "github.pull_request.review"]
match = { branch = { glob = "ww-*" } }
dir = "~/wt/web/{branch}"
thread = "{repo}:{branch}"
run = "claude-thread {thread}"
requires = [{ cli = "claude" }, { cli = "gh" }]

[[trigger]]
name = "cleanup"
on = ["github.pull_request.merged", "github.pull_request.closed"]
match = { branch = { glob = "ww-*" } }
dir = "~/wt/web/{branch}"
thread = "{repo}:{branch}"
run = "remove-worktree-if-safe {dir} {head.sha}"
```

1. **Label an issue `agent`** → `implement-github` creates worktree `~/wt/web/ww-{number}`, starts a thread keyed by `{repo}:ww-{number}`, implements the change, and opens a PR on branch `ww-{number}`.
2. **CI fails or a review lands** → `follow-up` resumes the same thread in `~/wt/web/{branch}` and pushes a fix.
3. **PR merges or closes** → `cleanup` waits behind any active turn on the same thread, verifies `HEAD` matches `{head.sha}`, and moves the worktree to `~/.local/share/wireway/trash`.

> **Unattended agent permissions:** `claude -p` blocks file edits and shell commands unless permitted in your project's `.claude/settings.json` or via CLI flags (e.g. `--allowedTools`, or `--dangerously-skip-permissions` in an isolated environment). See [examples/README.md](examples/README.md).

## Trust model

**Trust every installed trigger and every checkout it executes.** Commands run as your user with access to your files, network, and daemon socket. Event bodies (issues, PR descriptions, review comments) can contain untrusted text and prompt injection. On shared repositories, keep `"actor.name" = { is = "me" }` on triggers so only your own actions start an agent, and use an isolated host for untrusted projects.

## Faster delivery (webhooks & hosted relay)

Poll mode works for both GitHub and Linear with zero open ports and no workspace/repository admin access. When you want sub-second webhook delivery or generic HTTP hooks, switch `server` to either a self-hosted `wireway serve` instance or the hosted relay — triggers and commands stay identical.

### Self-hosted webhooks (same binary, SQLite)

`wireway serve` runs a single-tenant SQLite event server from the same binary. It generates and persists its own auth token and webhook secrets on first start (under `~/.local/state/wireway/server.db`).

**On an always-on box** (behind an HTTPS reverse proxy that forwards WebSockets):

```sh
wireway serve --listen 127.0.0.1:8090 --public-url https://hooks.example.com
```

**On a laptop** using a tunnel (`cloudflared`, `ngrok`, or Tailscale Funnel):

```sh
cloudflared tunnel --url http://127.0.0.1:8090
# Or: ngrok http 8090
wireway serve --listen 127.0.0.1:8090 --public-url https://<your-tunnel-host>
```

`wireway serve` prints newly generated secrets once to an interactive terminal (never to service logs). Run `wireway serve credentials` at any time to display them. Listening off loopback without `--no-auth` requires `--public-url`. Connect your host and register the repo webhook in two commands:

```sh
wireway login --server https://hooks.example.com --token <token>
wireway hook github owner/repo
```

`wireway hook github` uses `gh api` to create the repository webhook with your server's URL, secret, and required events (`issues`, `pull_request`, `pull_request_review`, `issue_comment`, `check_suite`). To fetch inline PR review comments, `wireway serve` uses `GITHUB_TOKEN` when set and otherwise falls back to `gh auth token` (passing `--hostname` automatically when `api_url` points to GitHub Enterprise Server).

For localhost or Tailscale setups where the network handles access control, pass `--no-auth` to `wireway serve` (allowed only on loopback or Tailscale addresses, refused with `--public-url`) and run `wireway login --server http://127.0.0.1:8090`.

Create generic HTTP hooks on the same server:

```sh
wireway hook create deploy
wireway events --on webhook.deploy --follow
```

```toml
on = "webhook.deploy"
match = { "body.stage" = "staging" }
thread = "{body.service}"
run = "printf '%s\n' {body.service}"
```

### Hosted relay

A multi-tenant hosted relay (zero tunnels, GitHub App + Aether sign-in, waitlist opening soon) uses the exact same CLI and protocol (`GET /v1/info` auto-detects static token, no-auth, or hosted device flow). The event server serves event payloads for at most 30 days and never receives your triggers, commands, run logs, working directories, or host secrets. For self-hosting the multi-tenant PostgreSQL server, see [server operations](server/README.md).

## Build from source

Linux and macOS hosts need Go 1.26 or later. The CLI uses pure Go SQLite; the separate server module uses PostgreSQL.

```sh
go install github.com/Aether-Runtime/wireway/cmd/wireway@latest
```

Or clone and build both binaries locally:

```sh
make build
export PATH="$PWD/bin:$PATH"
wireway check --static examples/triggers/
```

## Run offline & schedules

Local runs, schedules, subscriptions, and run-completion events work offline with no server (`--dir` must be inside a configured `roots` directory, default `~/wireway`):

```sh
wireway run --dir ~/wireway --thread ticket-7 -- sh -c 'echo "$WIREWAY_THREAD $WIREWAY_THREAD_TURN"'
wireway run --dir ~/wireway --thread ticket-7 -- sh -c 'echo "$WIREWAY_THREAD $WIREWAY_THREAD_TURN"'
wireway runs
wireway events --on wireway.run.finished
```

Scheduled trigger example (`report.toml`):

```toml
on = "schedule"
schedule = { cron = "0 9 * * 1-5", tz = "America/Los_Angeles" }
run = "date -u >> mornings.txt"
limits = { time = "30s" }
```

```sh
wireway add report.toml
wireway triggers
```

## Operating the queue

- `wireway help` lists commands. Use `--json` before the command separator. Event listings are JSON lines.
- `wireway triggers test NAME --event FILE_OR_ID` prints the match, directory, and rendered commands without executing them. `wireway events schema TYPE` prints example fields and an envelope.
- `wireway run --detach -- COMMAND` prints a run ID. Use `wireway runs wait ID`, `wireway runs log ID`, or `wireway runs cancel ID`. Exit statuses: `0` success, `1` command failure, `64` usage, `75` lost run or daemon unavailable, `78` refused, `124` time limit.
- `wireway on TYPE --match key=value --until OTHER_TYPE -- COMMAND` creates a runtime subscription bound to a thread and directory (useful when targets are only known at runtime).
- `wireway status` shows stream status, queued work, red triggers, and skipped schedules.
- Config and triggers live under `$XDG_CONFIG_HOME/wireway` (`~/.config/wireway`). Keep `secrets.toml` mode `0600`. State, SQLite DB, socket, and run logs live under `$XDG_STATE_HOME/wireway` (`~/.local/state/wireway`).

## Verify the build

```sh
export WIREWAY_TEST_DATABASE_URL='postgres://user:password@localhost:5432/wireway_test?sslmode=disable'
make verify
```

See [the lifecycle test](examples/lifecycle.py), [recipe setup](examples/README.md), [implementation notes](docs/architecture.md), and [the spec](docs/spec.md). Licensed under Apache 2.0.
