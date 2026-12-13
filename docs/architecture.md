# Runtime notes

## Host

A host has one daemon and one SQLite journal. The daemon takes a file lock before it creates its private Unix socket. It serializes queue decisions under a mutex. Process execution happens outside that lock.

A stream delivery stores the exact envelope, matches triggers and subscriptions, records job snapshots and advances the cursor in the same transaction. SQLite uniqueness on event IDs suppresses repeat deliveries. The cursor is tied to the server and token. Schedule and run events enter the same matching code locally. Self events are retained and skipped before matching.

The half-second timer handles schedules and watches configuration, token, secret and trigger files for edits. `wireway add` waits for a running daemon to load the file. Offline installs take effect at startup.

## Dependency checks

Wireway checks required tools at startup, on configuration changes and when you request `wireway check` or `wireway triggers`. During idle time it does no tool discovery or version checks. `wireway status` reports the last result.

When an event matches a trigger's filters, the daemon rechecks that trigger, even if it was previously red. Missing or incompatible tools keep the event available for replay. The daemon emits `wireway.trigger.red` once per transition into the red state. A later event can run as soon as dependencies are available.

A job that starts immediately reuses the result from its event. If it waited in the queue, the daemon rechecks its saved requirements before `ensure`. A change to an older job's dependencies cannot overwrite the health of a new trigger with different requirements. File checks and command checks run inside the prepared directory.

A schedule with a static error never starts its clock. A valid schedule whose command lacks a host dependency still records the event for replay. The event timestamp `{at}` is present for both kinds of schedule. The payload contains `{data.at}` for a one-time schedule or `{cron}` for a recurring one.

## Queue and subscriptions

External event order comes from the journal's monotonic sequence. Manual work sorts after the most recent event. Catch-up references the original sequence, allowing multiple subscriptions registered during one turn to deliver in arrival order. Subscription identities include the thread, canonical directory, type, effective filters, command, `--once` flag and set of `--until` types. Repeating or reordering those types has no effect. A delivery receipt prevents a repeated catch-up from redelivering the same event. Encountering a receipt consumes a matching one-shot subscription even if no new job is needed.

During an upgrade, the daemon migrates active subscriptions and receipts in one transaction, preserving subscription IDs. For expired subscriptions, the old receipt lacks a directory and expiry policy. The first new registration with the same old identity inherits those receipts. A registration that an older version silently combined with another must be added again if both are wanted.

The dispatcher marks jobs running and commits an incremented thread turn before it starts a process. A waiting parent lends its slot to a required thread, preserving queue order within that thread. Unrelated jobs need a free slot of their own. Synchronous calls in the same thread start immediately. A detached child queues behind its parent. An explicit wait for that queued child returns `wait_cycle` (exit 78). Cycle detection follows every outstanding wait and the owners of occupied threads. The daemon uses a separate per-directory barrier for creation. Normal execution can overlap in the same directory.

The runner validates canonical paths before creation and before execution. Shell syntax determines how placeholders are quoted. Manual arguments are individually rendered and quoted. A separate process group permits time limits and cancellation to reach child processes. Run output lives in per-run files. Treat destructive directory operations and untrusted commands as unsafe even with these checks. The daemon is a scheduler, not an isolation boundary.

## Socket

The CLI connects to `WIREWAY_SOCKET` or the XDG state socket. Each connection carries one newline-delimited JSON request followed by the caller's raw stdin for an attached manual run. The client half-closes its write side on EOF. Response frames are JSON lines containing started IDs, byte chunks, result values or errors. A final frame has `done=true` and the CLI exit code. Cancel uses a separate connection. Forwarding a socket gives access to the host's commands and installation tokens. Never expose it over an unauthenticated network.

## Test layout

Numbered testscript files correspond to the draft's 79 cases. Named cases cover regressions and upgrades. The host suite builds a real CLI, starts fresh daemon processes and uses a local replayable WebSocket fixture. A Python standard-library harness handles process control and filesystem assertions. The server suite uses PostgreSQL, real HTTP handlers and WebSockets, and loopback provider endpoints. The combined lifecycle test runs real local pushes against a temporary bare repository. The provider and agent behavior are fixtures. A stopped and resumed daemon simulates sleep, and a killed daemon exercises restart recovery. No external issue or pull request is created.
