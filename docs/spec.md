# Wireway

Run commands when things happen

Dec 11, 2026 · @Pranav · Draft spec

This copy uses the current Wireway names for the project, commands, paths, environment variables and events. See [runtime notes](architecture.md) for implementation details.

## Implementation brief

Build Wireway, an open-source command-line tool and daemon that runs a command in a directory when something happens, plus a hosted event server that feeds it events. Everything below is normative unless marked as a recipe.

**Wireway knows nothing about agents, git, worktrees or mainframe.** It knows events, directories and commands. Agents, git worktrees and cloud machines plug in through the commands users give it; the Recipes section shows how.

**In scope:** trigger files and `wireway check`; the daemon (event stream, schedules, matching, runs, subscriptions, the store); the CLI; the event server with the GitHub source. Phase 2, right after v1: Linear and generic webhook sources, and one-time schedules (at). Their formats are specified now so events don't change later.

**Out of scope:** Slack, Sentry and Jira sources (names reserved), team features, any UI.

**Stack:** Go, two modules in one repo. Dependencies: `pelletier/go-toml/v2`, `mvdan.cc/sh/v3`, `robfig/cron/v3`, `modernc.org/sqlite` (pure Go, never CGO), `coder/websocket`; on the server also `jackc/pgx/v5`, `golang.org/x/oauth2`, `bradleyfalzon/ghinstallation`. Tests: `rogpeppe/go-internal/testscript`. No YAML library.

**Done means**

1. Every conformance case passes under `go test ./...` in both modules in CI.
2. `wireway check --static examples/triggers/` exits 0 in CI.
3. The full lifecycle runs end to end on a real GitHub repo through a deployed event server: a github.issue.labeled version of the implement recipe implements the issue, opens a PR, subscribes and exits; a CI failure and a review each resume the same conversation, which pushes fixes; on merge, the subscriptions end and the cleanup recipe removes the worktree. It must pass with a daemon restart, a laptop sleep, and a failed run along the way.
4. No code in the repo refers to git, worktrees or any agent by name, outside `examples/` and docs.

## Overview

Wireway runs a command in a directory when something happens: a GitHub PR opens, a Linear issue gets a label, a schedule fires, a webhook arrives, or another run finishes. It is cron plus webhooks plus a queue per thread.

**What that enables.** An agent picks up an issue, implements it and opens a PR, subscribes to reviews and CI, then exits completely. Whenever something happens, the same conversation resumes and pushes fixes; when the PR merges, it cleans up. No agent process stays running and no workflow is hard-coded. That lifecycle is the product.

| Concept | Definition |
| --- | --- |
| Host | The machine running wireway: a laptop, a server or a mainframe hub |
| Daemon | `wireway daemon`, the background process that receives events and runs commands |
| Trigger | A TOML file on the host: an event filter, a directory, an optional `ensure` command, and the command to run |
| Event | A normalized JSON record, such as `github.pull_request.opened` |
| Run | One execution of a command, with an id, a cause, output and an exit code |
| Thread | A chain of runs continuing one piece of work. Runs in a thread happen one at a time; different threads run in parallel, even in one directory. Its id is a UUID, so tools that take a session id can use it |
| Subscription | A temporary trigger created from inside a run, scoped to its directory and thread |
| Event server | The hosted, open-source service that turns webhooks into events and streams them to hosts |

**Positioning: Unix for agent automations.** Cyrus, Cursor Automations and OpenHands are products with automations inside them. Wireway is the small, general piece underneath: it runs whatever command you give it, in whatever directory you name, when something happens. Agents are just commands, and a thread id plus a subscription gives an agent a conversation that waits for reviews or CI, with as many conversations per directory as you like.

**Trust model.** Wireway is not a sandbox. Commands run as the host user, with that user's files, network and the daemon's socket. Wireway assumes the host trusts every trigger it has added and every repository those triggers run code from. Untrusted code, such as pull requests from forks, belongs on isolated machines, for example a mainframe hub; recipes skip fork PRs by default.

## Layout

### The wireway repo

```
wireway/
├── go.mod                  # module 1: CLI, daemon, event contract
├── cmd/wireway/              # CLI and daemon; script_test.go + testdata/script/*.txtar
├── event/                  # PUBLIC: envelope, catalog, Go types; testdata/ has one event per type
├── schema/                 # JSON Schemas for triggers and events; schema.go exports an embed.FS
├── internal/
│   ├── trigger/            # parse and validate trigger files
│   ├── check/              # wireway check
│   ├── match/              # on and match
│   ├── render/             # placeholders and directories
│   ├── run/                # runs one command; no storage
│   ├── daemon/             # stream client, cron, queues, socket API and client
│   ├── store/              # SQLite
│   └── cli/
├── server/                 # module 2: go.mod with replace wireway => ../
│   ├── cmd/wireway-server/
│   └── internal/           # source/{github,linear,webhook}, stream/, auth/, db/
├── examples/triggers/      # every recipe's trigger; CI runs wireway check --static
├── examples/bin/           # recipe scripts
└── docs/spec.md
```

- `event/` is the only public package; a test checks every file in `event/testdata/` against `schema/event.json`.
- `run` never touches storage; callers record runs before and after.
- CI runs `go vet` and `go test ./...` in `.` and `./server`. `go.work` is local only.

### Files on a host

| Path | Holds |
| --- | --- |
| `~/.config/wireway/config.toml` | Host config |
| `~/.config/wireway/triggers/<name>.toml` | Triggers. The only place wireway reads them from |
| `~/.config/wireway/secrets.toml` | Secrets, mode 0600; refused if readable by others |
| `~/.local/state/wireway/wireway.db` | The store |
| `~/.local/state/wireway/wireway.sock` | The daemon's socket |
| `~/.local/state/wireway/runs/<run>/` | Each run's output |

`XDG_CONFIG_HOME` and `XDG_STATE_HOME`, when set, replace `~/.config` and `~/.local/state`.

Triggers never come from a repo. A repo can ship example triggers; `wireway add <file>` copies one into the triggers folder, and copying it is consent to run it.

Each host runs its own triggers against the events it receives. The same trigger added on two hosts runs twice for one event, by design; add each shared trigger to exactly one host.

## Spec: trigger files

A trigger is `~/.config/wireway/triggers/<name>.toml`. Its name is the file name without `.toml` and matches `^[a-z0-9][a-z0-9-]{0,62}$`. Unknown keys are errors.

```toml
on = ["github.pull_request.opened", "github.pull_request.ready"]
match = { repo = "acme/web", draft = false, "head.fork" = false }
dir = "~/wt/web/review-{number}"
ensure = "git -C ~/code/web worktree add -b review-{number} {dir} origin/main"
run = "claude -p \"$(cat ~/prompts/review.md)\""
limits = { time = "45m" }
```

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `on` | string or array | yes | Event types or patterns, or `"schedule"` (see Spec: matching) |
| `match` | table | no | Conditions on the event (see Spec: matching) |
| `schedule` | table | when `on = "schedule"` | `cron` (five fields) with optional `tz` (IANA, default the host's), or `at` (TOML datetime with offset; fires once) |
| `dir` | string | no | Where the command runs. Default `<first root>/<trigger name>` (see Spec: placeholders and directories) |
| `ensure` | string | no | Runs when `dir` doesn't exist, to create it |
| `run` | string | yes | The command. The event's JSON is on its stdin |
| `requires` | array | no | Checked before every run (below) |
| `limits` | table | no | `time`, such as `"90s"`, `"30m"`, `"2h"` |
| thread | string | no | A key template such as {identifier}. Runs with the same rendered key share one thread. Default: each run starts a new thread |

**Requirements.** Each entry is a table with one key:

| Form | Holds when |
| --- | --- |
| `{ cli = "jq" }`, `{ cli = "pnpm@>=9" }` | The command is on the run's `PATH`; with a version, the first semver in its `--version` output satisfies the range |
| `{ file = "<path>" }` | The path, relative to `dir`, exists |
| `{ secret = "<NAME>" }` | The secret is in `secrets.toml`. It is then passed to the run as an env var |
| `{ check = "<command>" }` | The command exits 0 in `dir` |

Secret names match `^[A-Z][A-Z0-9_]*$` and must not start with `WIREWAY_`.

## Spec: host config

```toml
# ~/.config/wireway/config.toml
shell = "/bin/sh"
path = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"   # written by wireway daemon install
roots = ["~/wireway", "~/wt"]
max_runs = 8
server = "https://events.wireway.example"

[identities]                 # filled in by wireway connect
github = "pranav"
linear = "pranav@acme.com"
```

| Key | Default | Meaning |
| --- | --- | --- |
| `shell` | `/bin/sh` | The POSIX shell every command runs through; `WIREWAY_SHELL` overrides it |
| `path` | none | `PATH` for every run. `wireway daemon install` writes the current terminal's; re-running refreshes it |
| `roots` | `["~/wireway"]` | Every `dir` must resolve inside one of these |
| `max_runs` | `8` | Runs in progress at once across all directories |
| `server` | the hosted server | Event server URL; change it to self-host |
| `identities` | empty | The host owner's user name in each source; `{ is = "me" }` reads it |

`secrets.toml` is a flat table of `NAME = "value"`.

### The shell contract

For every command (`ensure`, `run`, `check` requirements, subscription commands) wireway runs `<shell> -c <rendered command>` with the working directory set (to `dir`, or to the containing root for `ensure`), the run environment, and stdin, stdout and stderr connected. The shell must:

1. Interpret the command with POSIX shell semantics, verbatim.
2. Forward SIGTERM and SIGINT to what it runs.
3. Exit with the command's exit code.

A wrapper that runs commands on another machine is valid if it keeps these rules and makes `$WIREWAY_SOCKET` reachable there.

## Spec: events

### Envelope

| Field | Type | Rule |
| --- | --- | --- |
| `id` | string | `evt_` + a ULID. A source delivery seen twice keeps one id |
| `type` | string | Lowercase, dot-separated, two or more segments, starting with the source |
| `source` | string | `github`, `linear`, `webhook`, `schedule` or `wireway` |
| `at` | string | RFC 3339, UTC |
| `actor` | table | `name`, and `self` (true when the actor is wireway's own app identity in that source) |
| `subject` | string | What the event is about (below) |
| `repo` | string or absent | `owner/name`, when the source says so |
| `data` | object | The type's fields; omitted fields are absent, never null |

`schedule.fired` and `wireway.*` events always have `actor.self: false`. A `wireway.*` event copies `repo` from the event that caused its run, if any.

| Source | Subject |
| --- | --- |
| GitHub PR or issue | `github:<owner>/<repo>#<number>` |
| GitHub check | `github:<owner>/<repo>@<sha>` |
| Linear | `linear:<identifier>` |
| Webhook | `webhook:<hook name>` |
| Schedule | `schedule:<trigger name>` |
| Wireway run events | `wireway:<run id>` |
| `wireway.trigger.red` | `wireway:<trigger name>` |

### Catalog

Every GitHub PR and issue type carries `url`; `labels` is a list of names.

| Type | From | `data` |
| --- | --- | --- |
| `github.pull_request.opened` | `pull_request` / `opened` | `number`, `title`, `body`, `draft`, `base`, `head.ref`, `head.sha`, head.fork, `author`, `labels` |
| `github.pull_request.ready` | `pull_request` / `ready_for_review` | as above |
| `github.pull_request.updated` | `pull_request` / `synchronize` | as above |
| `github.pull_request.merged` | `pull_request` / `closed`, merged | as above |
| `github.pull_request.closed` | `pull_request` / `closed`, not merged | as above |
| `github.pull_request.review` | `pull_request_review` / `submitted` | PR fields, `review.state`, `review.body`, `review.author`, `review.comments` (each `path`, `line`, `body`) |
| `github.pull_request.comment` | `issue_comment` / `created` on a PR | PR fields, `comment.body`, `comment.author` |
| `github.check.failed` | `check_suite` / `completed`, failure | `name`, `branch`, `sha`, `pr` (absent when none) |
| `github.issue.opened` | `issues` / `opened` | `number`, `title`, `body`, `author`, `labels` |
| `github.issue.labeled` | `issues` / `labeled` | as above, plus `label` |
| `linear.issue.created` | Issue create | `identifier`, `title`, `description`, `team`, `labels`, `assignee` |
| `linear.issue.labeled` | Issue update adding a label; one event per label | as above, plus `label` |
| `linear.issue.assigned` | Issue update changing the assignee | as above |
| `linear.issue.closed` | Issue moved to a completed or canceled state | as above |
| `linear.comment.created` | Comment create | `issue.identifier`, `issue.title`, `comment.body`, `comment.author` |
| `webhook.<name>` | POST to that hook's URL | `headers` (lowercase names), `body` (parsed JSON, or a string) |
| `schedule.fired` | the daemon's clock | `trigger`, and `cron` or `at` |
| `wireway.run.finished` | a run that exited 0 | `run`, `trigger`, `dir`, `status`, `exit_code`, `cause`, `depth`, thread, `output_tail` (last 4 KiB of stdout) |
| `wireway.run.failed` | any other end | as above, plus `reason` |
| `wireway.trigger.red` | a trigger failing a host check | `trigger`, `reason` |

`slack.*`, `sentry.*` and `jira.*` are reserved.

On `wireway.run.failed`, `reason` is always set: `exit_nonzero`, `limited`, `lost`, or the refusal reason. `trigger` is present only for trigger runs; deliveries carry `subscription` instead, and manual runs carry neither.

`wireway.run.finished` and `wireway.run.failed` also carry `thread`.

## Spec: the event server

The event server receives webhooks, turns them into events and streams each account's events to its hosts. It is open source, in `server/`, and self-hostable.

**Accounts and connections**

- `wireway login`: device-code sign-in; the token is stored at `~/.local/state/wireway/token`, mode 0600.
- `wireway connect github` opens the wireway GitHub App's install page; `wireway connect linear` runs Linear's OAuth flow. Both fill in `[identities]`.
- `wireway hook create <name>` creates a generic webhook and prints `<server>/hooks/<hook id>/<secret>`.
- `wireway token github [--repo owner/name]` prints a short-lived installation token. Commands that act with it act as the wireway app, so the events they cause have `actor.self: true`.

**Pipeline**

1. Receive on `POST /webhooks/github`, `POST /webhooks/linear` or `POST /hooks/<id>/<secret>`.
2. Verify the signature (`X-Hub-Signature-256`, `Linear-Signature`, or the URL secret). Failure: 401, nothing stored.
3. Normalize to envelopes using the catalog. Unmapped deliveries: 202, dropped.
4. Deduplicate on the delivery id (`X-GitHub-Delivery`, Linear's `webhookId`).
5. Route to every account connected to that installation, workspace or hook.
6. Append to each account's log with an increasing sequence number.

**GitHub reviews.** The `pull_request_review` delivery has no inline comments. On `submitted`, the server fetches them from the GitHub API and fills `review.comments`, emitting one event per review. `pull_request_review_comment` deliveries are ignored.

**Stream.** A host opens a WebSocket to `GET /v1/stream?after=<seq>`. The server sends `{"seq": n, "event": {...}}` in order. The host stores each event, then records its `seq`, and reconnects with the last one, so nothing is lost while a laptop sleeps. Events are kept 30 days; if `after` is older, the server first sends `{"gap": true}` and `wireway status` shows a warning.

**Privacy.** The server holds event payloads for at most 30 days and nothing else. The README says so first.

## Spec: matching

**Names.** A name in `match` or a placeholder is a dotted path, resolved against the envelope (`id`, `type`, `source`, `at`, `actor`, `subject`, `repo`), then `data`. `number` and `data.number` are the same field.

**Before matching.** Events with `actor.self: true` are stored but never matched.

**`on`** is an exact type or a pattern: `*` stands for one segment and a final `*` for one or more, so `github.*` matches every GitHub event. An array matches when any entry does. `"schedule"` matches only this trigger's own `schedule.fired` events.

**`match`.** Every key must hold.

| Value | Holds when |
| --- | --- |
| A scalar | The field equals it, with the same type: `123` never equals `"123"` |
| An array | Any element holds |
| `{ glob = "feat/*" }` | The field is a string matching the glob |
| `{ not = <condition> }` | The inner condition does not hold |
| `{ is = "me" }` | The field equals the host's identity for the event's source; never holds when there is none |

When the field is an array (such as `labels`), a scalar or glob holds if any element does. A missing field never holds, except under `not`. On the command line, `key=value` parses `value` as TOML, falling back to a string.

## Spec: placeholders and directories

### Placeholders

A placeholder is exactly `{` + a lowercase dotted path + `}`, matching `\{[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*\}`. Every other brace is literal, so `${HOME}`, `awk '{print $1}'` and JSON need no escaping. `{dir}` is the run's resolved directory; all other names come from the event.

`{dir}` is reserved: it always means the current run's resolved directory, in `ensure`, `run`, `check` requirements and subscription commands. To read the `dir` field of a `wireway.run.*` event, write `{data.dir}`.

`{thread}` is reserved the same way: the current run's thread id. A `wireway.run.*` event's thread is `{data.thread}`.

Values render as: strings as they are; numbers and booleans as JSON; arrays and tables as compact JSON. A placeholder whose field is missing refuses the run (`missing_field`).

In `ensure`, `run`, `check` requirements, wireway parses the command with `mvdan.cc/sh/v3/syntax` and substitutes by quoting context:

| Where it sits | Substituted as |
| --- | --- |
| Outside quotes | The value single-quoted, with `'` written as `'\''` |
| Inside double quotes | `${WIREWAY_P_<n>}`, with the value in that env var |
| Inside single quotes, a heredoc or a comment | Not allowed: `wireway check` error; at run time refused (`placeholder_in_single_quotes`) |

### Directories

1. **Render.** Each placeholder in `dir` is made path-safe: lowercased, every character outside `a-z0-9._-` becomes `-`, runs of `-` collapse, and `-` and `.` are trimmed from the ends. A value that ends up empty is refused (`bad_dir`). So event text can never add `/` or `..`. `{dir}` itself is not allowed in `dir`.
2. **Resolve.** Expand a leading `~`, make the path absolute and clean, and resolve symlinks in the parts that exist. It must be inside one of `roots`, else refused (`bad_dir`).
3. **Create.** If the directory exists, use it. If not: with `ensure`, run it from the containing root; it must exit 0 **and** the directory must then exist, else refused (`ensure_failed`). With no `ensure`, a `dir` the trigger set is refused (`dir_missing`); the default `<root>/<trigger name>` is created with `mkdir -p`.

Keep `ensure` to creating the directory. Setup such as installing dependencies belongs at the start of `run`, which executes inside the directory, so a wrapper shell that routes by directory runs it in the right place.

## Spec: runs

A run starts from a trigger match, a subscription delivery, or `wireway run` by hand. Every run has an id, `run_` + a ULID.

### Lifecycle

1. **Cause.** Record what started it: an event id, a run id (from `$WIREWAY_RUN`), or `manual`. `depth` is 0 for external events and manual runs, else the causing run's depth plus 1. Over 8: refused (`chain_too_deep`).
2. **Thread.** A delivery or `wireway run --thread` joins that thread. A trigger with `thread` joins the thread for its rendered key: the id is a UUIDv5 of the key in the fixed namespace 0d8a6c5e-7b1f-4c3a-9e2d-5f4b3a2c1d0e, so the same key always gives the same thread. Otherwise the run starts a new thread with a random UUIDv4.
3. **Resolve the directory.** Render `dir` and resolve it against `roots` now, before queueing (see Spec: placeholders and directories, steps 1 and 2), so `bad_dir` is refused at once.
4. **Queue.** Record the run as `queued` in its thread's queue. Runs in one thread go one at a time, in the order they were queued. For event-caused runs that is the order the daemon received the events (the stream's sequence); the event's `at` is information only. Different threads run in parallel, even in the same directory, at most `max_runs` at once.
5. **Create the directory** when its turn comes, if it doesn't exist (step 3 of directories). Two runs creating the same directory at once share one `ensure`.
6. **Check** `requires`. Any failure: refused (`requirement_failed`), naming each one.
7. **Start** `<shell> -c <rendered run>` in the directory, marking the run `running`. Stdin is the event JSON for trigger runs and deliveries, and the caller's stdin for `wireway run`.
8. **Finish.** Store stdout and stderr, record the result, and emit `wireway.run.finished` or `wireway.run.failed`.

**At most once.** Each pair of event and trigger produces at most one run. `wireway events replay <id>` is the only way to match an event again. When the daemon starts, every run still `running` becomes `lost` and is never restarted; `queued` runs simply run, since they never began.

**Missed schedules.** If occurrences passed while the daemon wasn't running, it fires once on start, never a backlog; `wireway status` lists what was skipped.

**Limits.** `time` is wall-clock. At the limit the process group gets SIGTERM, then SIGKILL after 10 seconds, and the run ends `limited`.

**Red triggers.** A trigger failing a host check (see checks) doesn't run. Its matching events are stored with `skipped = "trigger_red"` for later replay, and `wireway.trigger.red` is emitted when it turns red.

**Retention.** Events and runs are kept 30 days.

### `wireway run [--dir D] [--ensure CMD] [--thread T] [--detach] -- <command>`

Runs a command by hand through the same queue, with `{dir}` and {thread} as its placeholders. Without `--dir`, the directory is the current one, which must be inside a root. It streams the command's output and exits as below. `--detach` prints the run id once queued; `wireway runs wait <id>` waits for it.

`--thread` takes a thread id or a key; a key maps to the same UUID a trigger's `thread` would. Without it, `wireway run` starts a new thread. A `wireway run` started inside a run for that run's own thread skips the queue and runs immediately as part of its parent's turn, so a run can never wait on itself.

**Waiting frees the slot.** While a run waits on a child run it started (`wireway run` without `--detach`, or `wireway runs wait`), its `max_runs` slot passes to that child, so nested runs can never deadlock, whatever their thread.

**Wait cycles.** Wireway keeps a graph of which runs wait on which. If a child could only start after a run that is itself waiting, directly or through others, on the caller (thread A waits on thread B while B waits on A), the child is refused with `wait_cycle` (exit 78) instead of deadlocking.

**Command arguments.** For `wireway run` and `wireway on`, every argument after `--` is single-quoted for the shell and the results joined with spaces, so the command runs exactly as typed, with no second round of shell parsing. To use pipes or `&&`, pass the whole thing as one argument to `sh -c`. Placeholders (`{dir}`, `{thread}`, and event fields for `wireway on`) are replaced inside each argument before quoting. `--ensure` takes one shell command string, like a trigger's `ensure`.

### Statuses and exit codes

| Code | Status | Meaning |
| --- | --- | --- |
| 0 | `done` | The command exited 0 |
| 1 | `failed` | The command exited non-zero; its own code is in `wireway runs log` |
| 64 |  | Usage error |
| 75 | `lost` | The daemon stopped mid-run or couldn't be reached; the command may or may not have run |
| 78 | `refused` | Nothing started: `requirement_failed`, `missing_field`, `chain_too_deep`, `bad_dir`, `dir_missing`, `ensure_failed`, `placeholder_in_single_quotes` or `trigger_red` |
| 124 | `limited` | The time limit was reached |

## Spec: the run environment

The daemon starts every command, including `wireway run`, and builds its environment from scratch. Nothing else is inherited.

| Variable | Value |
| --- | --- |
| `PATH` | The host config's `path` |
| `HOME`, `USER`, `LOGNAME` | The host user's |
| `SHELL` | The host config's `shell` |
| `LANG`, `LC_ALL`, `TZ`, `TMPDIR` | The daemon's, when set |
| `TERM` | Only when attached to a terminal |
| Required secrets | Each `{ secret = "NAME" }` as `NAME`. Secrets not required are absent |
| `WIREWAY_RUN` | This run's id; nested `wireway` commands use it as their cause |
| `WIREWAY_DEPTH` | This run's depth |
| `WIREWAY_THREAD` | The run's thread id, a UUID; usable as a session id |
| `WIREWAY_THREAD_TURN` | 1 for the first run in the thread to start, 2 for the next, and so on |
| `WIREWAY_SOCKET` | The daemon's socket |
| `WIREWAY_DIR` | The run's directory |
| `WIREWAY_TRIGGER` | The trigger's name, for trigger runs |
| `WIREWAY_SUB` | The subscription's id, for deliveries |
| `WIREWAY_EVENT_ID`, `WIREWAY_SUBJECT` | For runs an event caused |
| `WIREWAY_P_<n>` | Placeholder values inside double quotes |

**The socket is the contract.** Every `wireway` command used inside a run (`wireway on`, `wireway run`, `wireway runs wait`) talks to the daemon over `$WIREWAY_SOCKET` and needs no files on the host. The socket API streams stdin, stdout and stderr both ways with cancellation, over pipes, never a PTY. A wrapper shell that runs commands elsewhere forwards every variable above except `PATH`, `HOME`, `SHELL` and `TMPDIR`, and makes the socket reachable there.

## Spec: subscriptions

`wireway on <type> [filters] [--once] [--until <type>] [--dir D] -- <command>`

Creates a temporary trigger and prints its id, `sub_` + a ULID. Inside a run it is scoped to `$WIREWAY_DIR`; outside one, `--dir` is required. If the run was caused by an event with a `repo`, the subscription also requires that `repo`.

Outside a run, `--thread T` (an id or a key) sets the subscription's thread; without it the subscription gets a new thread.

| Flag | Adds |
| --- | --- |
| `--match key=value` | Any condition; repeatable |
| `--pr <n>` | `number = n`, or pr = n on check events |
| `--branch <b>` | `head.ref = b` on PR events, `branch = b` on others |
| `--issue <id>` | `identifier = id`, or `issue.identifier` on comment events |
| `--once` | Delete after the first delivery |
| `--until <type>` | Repeatable. Delete when an event of any listed type matches the same filters, translated for that type |

**Delivery.** A subscription created inside a run belongs to that run's thread. A matching event becomes a run in that thread's queue, with the event on stdin, the event as its cause, and `$WIREWAY_THREAD` set. Because a thread runs one command at a time, a delivery waits until the thread's current run (often the agent that subscribed) has finished, while other threads in the same directory keep running. A failed delivery is recorded and not retried.

**Catch-up.** A subscription created inside a run also matches stored events that arrived after that run started, and delivers them before switching to live events, so a CI failure that lands before the agent subscribes is not missed. `--since <time or run id>` moves that start; `--since now` turns catch-up off. Each event is delivered at most once per subscription.

**Ordering and duplicates.** All deliveries for one thread, from any of its subscriptions and from catch-up, go in the order the daemon received the events. Creating a subscription identical to an existing one in the same thread (same type, filters and command) returns the existing id instead of adding another.

**Secrets and limits.** A subscription created inside a run inherits that run's required secrets and its `time` limit, and its deliveries run with them. `--secret NAME` (repeatable) and `--time D` add to or override them. Outside a run, those flags are the only way to set them, and `--dir` must resolve inside a root.

**Lifetime.** A subscription is deleted by `--once`, by `--until`, by `wireway subs rm <id>`, or when its directory no longer exists at delivery time.

## Spec: checks and CLI

### `wireway check`

Prints one line per problem as `<file>:<line>: <error|warning>: <message>`, and exits 1 if there is any error, else 0.

| Check | `--static <paths>` | host (default) |
| --- | --- | --- |
| Schema, names, unknown keys | error | error |
| `on` types exist in the catalog; `schedule` rules | error | error |
| Every placeholder exists for every `on` type (`webhook.*` allows any `body.*` or `headers.*`) | error | error |
| No placeholder inside single quotes, a heredoc or a comment | error | error |
| `shell` exists and is executable |  | error |
| `path` is set, and every root exists |  | error |
| Triggers on `github`, `linear` or `webhook` events have their source connected and the host signed in |  | error |
| Required secrets exist |  | error |
| Required `cli` commands are on `path`, at the right version |  | error |
| `path` differs from the current terminal's `PATH` |  | warning |
| The daemon isn't running |  | warning |

A trigger with any host error is red. The daemon re-checks when the config, secrets, connections or trigger files change.

### Commands

Every command accepts `--json`.

| Command | Does |
| --- | --- |
| `wireway add <file>` | Copy a trigger file into the triggers folder, after a static check |
| `wireway triggers` | List triggers: red or green, last run |
| `wireway triggers test <name> --event <id or file>` | Dry run: the directory and commands it would run; runs nothing |
| `wireway run [--dir D] [--ensure C] [--thread T] [--detach] -- <cmd>` | Run a command by hand through the queue |
| `wireway runs [--trigger T] [--since D] [--dir D] [--active] [--count]` | List runs |
| `wireway runs log <id>` / `wait <id>` / `cancel <id>` | Output and exit code; wait for the end; stop it |
| `wireway on <type> [filters] -- <cmd>` | Subscribe |
| `wireway subs` / `wireway subs rm <id>` | List or remove subscriptions |
| `wireway events [--on T] [--follow]` | Stored events as JSON lines |
| `wireway events replay <id>` / `schema <type>` | Match again; show a type's fields and an example |
| `wireway check [--static] [paths...]` | Check |
| `wireway status` | Daemon, connections, queues, red triggers, skipped schedules, stream gaps |
| `wireway daemon` / `daemon install` / `daemon uninstall` | Run in the foreground; install as a launchd or systemd user service, recording `PATH` |
| `wireway login` / `connect github` / `connect linear` | Event server sign-in and sources |
| `wireway hook create <name>` | Create a generic webhook |
| `wireway token github [--repo R]` | A short-lived token for acting as the wireway app |

## Recipes

Recipes show how agents, git worktrees and mainframe plug in through plain commands. Wireway knows none of them. Every trigger below lives in `examples/triggers/` and must pass `wireway check --static`.

The scripts in `examples/bin/` are tested in CI too, with `testscript`: a real git repo and worktrees, fake `gh` and `claude` on `PATH`, and a real `wireway` daemon fed recorded events. Each test checks the subscriptions a script registers, including their filters, and what happens when matching and unrelated events arrive.

### Review every PR in its own git worktree

```toml
# examples/triggers/review-prs.toml
on = ["github.pull_request.opened", "github.pull_request.ready"]
match = { repo = "acme/web", draft = false, "head.fork" = false }
dir = "~/wt/web/review-{number}"
ensure = "git -C ~/code/web fetch origin && git -C ~/code/web worktree add {dir} origin/{head.ref}"
run = "claude -p \"Review the PR described on stdin. Run the tests. Post findings with gh.\""
requires = [{ cli = "claude" }, { cli = "gh" }]
limits = { time = "45m" }
```

### Linear issue to PR, then keep working on reviews and CI

```toml
# examples/triggers/implement.toml
on = "linear.issue.labeled"
match = { label = "agent", assignee = { is = "me" } }
dir = "~/wt/web/{identifier}"
ensure = "git -C ~/code/web worktree add -b {identifier} {dir} origin/main"
thread = "{identifier}"
run = "pnpm install && ~/.config/wireway/bin/agent-turn {thread} \"$(cat ~/.config/wireway/prompts/implement.md)\""
requires = [{ cli = "claude" }, { cli = "gh" }]
limits = { time = "3h" }
```

```sh
#!/bin/sh
# examples/bin/claude-thread <thread> <args...>: continue this thread's Claude
# conversation if it exists, otherwise start it. A failed first turn that never
# reached Claude leaves no conversation, so the next turn starts one.
thread="$1"; shift
if ls "$HOME"/.claude/projects/*/"$thread".jsonl >/dev/null 2>&1; then
  exec claude -p --resume "$thread" "$@"
else
  exec claude -p --session-id "$thread" "$@"
fi
```

```sh
#!/bin/sh
# examples/bin/agent-turn <thread> <args...>: one turn of the thread's agent,
# then make sure the thread follows the branch's PR. Every turn, first or
# resumed, goes through here. If following fails, the run fails, so it shows
# in `wireway runs` instead of looking healthy.
bin="$HOME/.config/wireway/bin"
"$bin/claude-thread" "$@"; rc=$?
if ! "$bin/follow-pr"; then
  echo "agent-turn: follow-pr failed; this thread is not following its PR" >&2
  [ "$rc" -eq 0 ] && rc=1
fi
exit "$rc"
```

The agent never manages its own lifecycle. After every turn, a deterministic script finds the PR for the branch and makes sure the thread follows it. Subscriptions are idempotent, so running it every time is safe, and a forgetful or crashed agent can't break the automation:

```sh
#!/bin/sh
# examples/bin/follow-pr: make this thread follow the branch's PR.
# Exits 0 when there is no PR yet; exits non-zero if anything fails,
# so a GitHub outage is never mistaken for "no PR".
set -eu
branch=$(git branch --show-current)
[ -n "$branch" ] || exit 0
open=yes
pr=$(gh pr list --head "$branch" --state open --json number -q '.[].number')
if [ -z "$pr" ]; then
  # Recovery: the PR may have merged or closed since a failed registration.
  # Only trust a PR whose head is exactly this checkout, so an old PR on a
  # reused branch name never matches.
  head=$(git rev-parse HEAD)
  pr=$(gh pr list --head "$branch" --state all --json number,headRefOid \
    -q "[.[] | select(.headRefOid == \"$head\")][0].number // empty")
  open=no
fi
[ -n "$pr" ] || exit 0
repo=$(gh repo view --json nameWithOwner -q .nameWithOwner)
# Catch up from the PR's creation, so a retry still gets what arrived in
# between. Re-running is a no-op for subscriptions that already exist.
since=$(gh pr view "$pr" --json createdAt -q .createdAt)
# Filters go before the caller's args, which end with "-- command".
sub() {
  t=$1; shift
  wireway on "$t" --pr "$pr" --match repo="$repo" --since "$since" "$@"
}
cleanup=~/.config/wireway/bin/remove-worktree-if-safe
if [ "$open" = yes ]; then
  for t in github.pull_request.review github.check.failed; do
    sub "$t" --until github.pull_request.merged --until github.pull_request.closed \
      -- ~/.config/wireway/bin/agent-turn {thread}
  done
fi
# Cleanup fires on whichever ending comes first; each subscription expires on
# the other, so none is left behind. For a PR that already ended, catch-up
# delivers its ending after this run, so cleanup still happens.
sub github.pull_request.merged --once --until github.pull_request.closed -- "$cleanup" '{dir}' '{head.sha}'
sub github.pull_request.closed --once --until github.pull_request.merged -- "$cleanup" '{dir}' '{head.sha}'
```

Deliveries run `agent-turn` too. It passes the event to `claude-thread` on stdin, so the same conversation reads the review or CI failure as its next prompt, and every resumed turn re-checks the PR just like the first one. If `follow-pr` fails, the run fails and shows in `wireway runs`. The next turn retries it, or you can retry it now without running the agent: `wireway run --dir ~/wt/web/lin-45 --thread LIN-45 -- ~/.config/wireway/bin/follow-pr`.

### Weekday triage

```toml
# examples/triggers/triage.toml
on = "schedule"
schedule = { cron = "0 9 * * 1-5", tz = "America/Los_Angeles" }
run = "claude -p \"$(cat ~/.config/wireway/prompts/triage.md)\""
```

### Tell me when something fails

```toml
# examples/triggers/notify-failures.toml
on = "wireway.run.failed"
requires = [{ secret = "SLACK_WEBHOOK_URL" }]
run = "~/.config/wireway/bin/notify-slack {run} {reason}"
```

### Clean up merged worktrees safely

Cleanup comes from `follow-pr` above: a `--once` subscription in the agent's own thread, so it queues behind that agent and `{dir}` is the agent's real directory. Other threads may share the directory, so the script also checks that no other run is active there, and skips with a message if one is.

The review recipe can run `follow-pr` at the end of its `run` the same way. The script keeps anything with unsaved work or other activity:

```sh
#!/bin/sh
# examples/bin/remove-worktree-if-safe: retire a finished worktree.
# Skips anything busy, dirty, unpushed or unverifiable, and never deletes:
# `git worktree move` moves it, ignored files included, into a trash folder with
# its git metadata intact, so `git worktree move` can bring it back. Its branch
# stays checked out there until you remove it with `git worktree remove`.
set -eu

dir=$1

skip() {
  printf '%s: %s\n' "$1" "$dir"
  exit 0
}

[ -d "$dir" ] || exit 0
active=$(wireway runs --dir "$dir" --active --count) || skip "unverifiable"
[ "$active" = 0 ] || skip "busy"

cd "$dir"
status=$(git status --porcelain) || skip "unverifiable"
[ -z "$status" ] || skip "dirty"

if [ "$#" -gt 1 ]; then
  pr_head=$2
  [ -n "$pr_head" ] || skip "missing PR head"
  local_head=$(git rev-parse --verify HEAD) || skip "unverifiable"
  [ "$local_head" = "$pr_head" ] || skip "HEAD differs from PR"
else
  upstream=$(git rev-parse --abbrev-ref '@{upstream}' 2>/dev/null || echo origin/main)
  git merge-base --is-ancestor HEAD "$upstream" 2>/dev/null || skip "unpushed or unverifiable"
fi

common=$(git rev-parse --path-format=absolute --git-common-dir)
trash="$HOME/.local/share/wireway/trash"
destination="$trash/$(basename "$dir")-$(date +%Y%m%d%H%M%S)-${WIREWAY_RUN:-$$}"
cd /
mkdir -p "$trash"
git --git-dir="$common" worktree move "$dir" "$destination"
```

### By hand

```bash
# Send a correction into the LIN-45 conversation
wireway run --dir ~/wt/web/lin-45 --thread LIN-45 -- claude -p --resume {thread} "Keep the old retry behavior"

# Three agents in parallel, then wait for all of them
for t in auth billing search; do
  wireway run --detach --dir ~/wt/web/mig-$t \
    --ensure "git -C ~/code/web worktree add -b mig-$t ~/wt/web/mig-$t origin/main" \
    -- claude -p --session-id {thread} "Migrate the $t service to the new client"
done | xargs -n1 wireway runs wait
```

### On a mainframe hub

Nothing changes. The `ensure` commands above create git worktrees, which mainframe turns into machines, and setting `shell` to mainframe's routing shell runs every command on its worktree's machine.

## Conformance cases

Each case is one testscript file in `cmd/wireway/testdata/script/`, named by its number. Cases marked **server** live in `server/`.

| # | Given | Expect |
| --- | --- | --- |
| 1 | Trigger with an unknown key | `check --static` error at that line, exit 1 |
| 2 | `on = "github.*"`, event `github.pull_request.opened` | Matches |
| 3 | `on = "github.pull_request.*"`, event `github.check.failed` | No match |
| 4 | `match = { labels = "agent" }`, event `labels = ["bug", "agent"]` | Matches |
| 5 | `match = { draft = { not = true } }`, event without `draft` | Matches |
| 6 | `match = { number = 123 }`, event `number = "123"` | No match |
| 7 | `{ is = "me" }` with `[identities] github = "pranav"`, author `pranav` | Matches; with no identity set, never matches |
| 8 | Event with `actor.self = true` | Stored, never matched |
| 9 | `wireway.run.failed` and `schedule.fired` events | `actor.self` false; they match normally |
| 10 | **server** Same GitHub delivery twice | One event id; the host sees it once |
| 11 | Trigger run for event E | One run; `wireway events replay E` gives exactly one more |
| 12 | Title `$(touch /tmp/x)` in an unquoted placeholder | Literal text; `/tmp/x` not created |
| 13 | Same title inside double quotes | Passed via `WIREWAY_P_1`; `/tmp/x` not created |
| 14 | Placeholder inside single quotes | `check` error; at run time refused 78, `placeholder_in_single_quotes` |
| 15 | `run = "awk '{print $1}'"` | No placeholders found; runs unchanged |
| 16 | `{missing.field}` in `run` | Refused 78, `missing_field`; nothing started |
| 17 | `dir = "~/wt/{identifier}"`, identifier `LIN-45` | Directory `~/wt/lin-45` |
| 18 | Placeholder value `../../etc` in `dir` | Rendered as `etc`, inside the root |
| 19 | `dir` resolving outside every root, including through a symlink | Refused 78, `bad_dir`, before queueing |
| 20 | `dir` missing, no `ensure` | Refused 78, `dir_missing`; event stored |
| 21 | `dir` missing, `ensure` creates it | `ensure` runs once from the root, then `run` in the directory |
| 22 | `ensure` exits 0 but the directory doesn't exist | Refused 78, `ensure_failed` |
| 23 | No `dir` | Runs in `<first root>/<trigger name>`, created if missing |
| 24 | Two runs in one thread | The second starts after the first ends |
| 25 | Runs in two threads, `max_runs = 1` | One at a time; with 2, both at once |
| 26 | A run calls `wireway run --thread "$WIREWAY_THREAD"` for its own thread | Runs immediately, no deadlock |
| 27 | Event JSON | Arrives on the trigger command's stdin, byte for byte |
| 28 | Command exits 3 | `wireway run` exits 1; `runs log` shows 3 |
| 29 | `time = "1m"`, command sleeps 2m | SIGTERM at 1m, SIGKILL 10s later if alive, exit 124 |
| 30 | A run with depth 8 starts another | Refused 78, `chain_too_deep` |
| 31 | Trigger on `wireway.run.finished` whose command finishes | The chain stops at depth 8 |
| 32 | Run environment | Exactly the base, required secrets and `WIREWAY_*`; a daemon variable `FOO` is absent |
| 33 | Secret not required by the trigger | Absent from the environment |
| 34 | `shell` set to a logging wrapper | `ensure`, `run`, `check` and deliveries all go through it |
| 35 | `wireway on` inside a run | Scoped to `$WIREWAY_DIR`; joins the run's thread; inherits the cause event's `repo` |
| 36 | `wireway on` outside a run, no `--dir` | Exit 64 |
| 37 | Event for a subscription while its thread has a run active | Delivered after that run ends |
| 38 | Three matching events arrive with `at` t3, t1, t2 | Delivered in arrival order (t3, t1, t2), one at a time |
| 39 | `--once` | Deleted after the first delivery |
| 40 | `--branch feat --until github.pull_request.merged` | Deleted when a PR with `head.ref = feat` merges |
| 41 | Subscription whose directory was removed | Deleted at delivery time; event stored |
| 42 | Daemon killed mid-run, restarted | Run becomes `lost`, exit 75; queued runs then run |
| 43 | Daemon off across three schedule occurrences | Exactly one fire on start |
| 44 | Trigger needs a missing secret | Red; `wireway.trigger.red` emitted; matching event stored as `trigger_red` |
| 45 | Trigger on `schedule` with the host never signed in | Not red; fires |
| 46 | `wireway add` of a file failing the static check | Refused; nothing copied |
| 47 | `check --static examples/triggers/` | Exit 0 |
| 48 | **server** Host reconnects with `after` = its last seq | Exactly the events after it, in order |
| 49 | **server** `after` older than 30 days | `{"gap": true}` first |
| 50 | **server** Bad `X-Hub-Signature-256` | 401; nothing stored |
| 51 | **server** Review with 10 inline comments plus 10 comment deliveries | One `github.pull_request.review` event carrying 10 comments |
| 52 | Two triggers with `dir` `~/wt/x`, one through a symlink | Both resolve to the same `WIREWAY_DIR` and share one `ensure`; a `dir` outside every root is refused before queueing |
| 53 | `ensure` creates the directory, then exits 1 | Refused 78, `ensure_failed`; `run` never starts |
| 54 | `wireway on` inside a run that requires secret `API_KEY` and `time = "10m"` | Deliveries have `API_KEY` and are limited at 10m |
| 55 | Manual `wireway run` exits 2 | `wireway.run.failed` with `reason = "exit_nonzero"` and no `trigger` |
| 56 | `{dir}` inside `dir`; `{data.dir}` in `run` of a `wireway.run.finished` trigger | The first is a check error; the second renders the finished run's directory |
| 57 | Two threads in the same directory | Run at the same time |
| 58 | Trigger with `thread = "{identifier}"`, two events for `LIN-45` | Same `WIREWAY_THREAD` for both; the second waits for the first; `wireway run --thread LIN-45` joins it |
| 59 | `wireway on` inside a run, then a matching event | The delivery's `WIREWAY_THREAD` equals the subscribing run's |
| 60 | Two runs in different threads need the same missing directory | `ensure` runs once; both then run |
| 61 | `wireway run -- printf '<%s>\n' "a b" '$HOME'` | Prints `<a b> then <$HOME>`: two arguments, no expansion |
| 62 | `wireway run -- claude -p --resume {thread}` | `{thread}` replaced by the run's UUID |
| 63 | `wireway on` outside a run with `--thread LIN-45`, and without | Joins the `LIN-45` thread; without, a new thread |
| 64 | Three runs in one thread | `WIREWAY_THREAD_TURN` is 1, 2, 3 |
| 65 | Key `LIN-45` on two different hosts and builds | The same thread UUID |
| 66 | A CI failure arrives during a run, before that run calls wireway on for it | Delivered by catch-up after the run ends; exactly once |
| 67 | Same, with --since now | Not delivered |
| 68 | max\_runs = 1; a run synchronously wireway runs a command in another thread | The child runs and both finish; no deadlock |
| 69 | PR opened from a fork | Event has head.fork = true; the review recipe does not match |
| 70 | The same wireway on called twice in one thread | Same subscription id; one delivery per event |
| 71 | Run in thread A waits on a child in thread B, whose active run waits on a child in A | The second child is refused 78, wait\_cycle; nothing hangs |
| 72 | PR merges while the thread's agent run is still active | The cleanup delivery starts only after that run ends |
| 73 | Two subscriptions in one thread catch up on events that arrived as E2, E1 | Delivered E2 then E1, regardless of which subscription matched |
| 74 | Subscription with --until merged and --until closed; the PR is closed unmerged | Deleted |
| 75 | wireway on github.check.failed --pr 130 | Matches a check.failed event whose pr is 130 |
| 76 | wireway runs --dir D --active --count, called from a run in D while another thread runs in D | Prints 1: the caller's own run is not counted |
| 77 | wireway on github.pull\_request.merged --pr 130 --once -- cmd, then a merged event for PR 131 in the same repo | Not delivered; the subscription stays active |
| 78 | wireway on github.pull\_request.merged -- cmd --pr 130 | --pr 130 is an argument to cmd, not a filter; wireway subscribes to every merge (flags after -- are never parsed) |
| 79 | GitHub pull\_request webhook with action closed and merged true | One event, github.pull\_request.merged; no github.pull\_request.closed |

## Decisions and open questions

### Decided

- Wireway runs commands in directories when events happen. It knows nothing about agents, git, worktrees or mainframe; those plug in through commands.
- Triggers live only on the host. Repos ship examples; `wireway add` copies one, and copying is consent.
- `dir` plus an optional `ensure` replaces worktree management. Placeholder values in `dir` are made path-safe and must stay inside a root.
- Threads, not directories, are the unit of ordering: one run at a time per thread, any number of threads per directory. A thread id is a UUID that tools can use as a session id, and subscriptions continue their creator's thread.
- Events come from a hosted, open-source event server, streamed with a cursor; schedules and `wireway.*` events are local.
- TOML only. Placeholders are lowercase dotted paths, substituted by shell quoting context.
- Run environments are built from scratch; secrets only when required; everything a run needs from wireway goes over the socket.
- At most one run per event and trigger; chains stop at depth 8; sysexits-style exit codes.
- Go, two modules in one repo.

### Open

- [ ] The final name.
- [ ] Slack, Sentry and Jira sources.
- [ ] Whether to deliver several queued subscription events as one run.
- [ ] A lock-file convention so wireway can see someone working in a directory by hand.
- [ ] An exclusive directory lock for destructive commands, leaving normal runs concurrent. Today `remove-worktree-if-safe` can race a run that starts in the same directory between its check and the move. Because the script moves the directory to the trash instead of deleting it, nothing is lost; the new run just fails. Add the lock if dogfooding shows the race, and only then consider deleting outright.
- [ ] Team features: a shared host, and seeing what other people's triggers did.
