# Using the examples

Read the trigger and every command it invokes before installing it. Adapt `acme/web`, the local checkout, upstream branch, permissions, prompts and package manager to your environment. The examples assume the default configuration directory and a host PATH containing the required tools.

1. Put the provided executable scripts in `~/.config/wireway/bin` and prompts in `~/.config/wireway/prompts`. Review existing files before copying over them.
2. Add `~/wt` to the host roots, create `~/wt/web`, and check that `~/code/web` has a current `origin/main`. The examples use real branches and pushes.
3. Configure the event server (or local GitHub polling with `server = "local"`), sign in, and connect the appropriate sources. Commands use a minimal environment. Authenticate command-line tools through their normal local credential stores or declare individual secrets in `requires`.
4. Run `wireway check --static examples/triggers`. Add only the desired triggers with `wireway add`. Run `wireway check` and inspect `wireway triggers`.
5. Use `wireway triggers test implement-github --event event/testdata/github.issue.labeled.json` to inspect a dry run. The dry run starts no command.

The GitHub issue recipe (`implement-github.toml`) defines three `[[trigger]]` blocks in one file, keyed by a wireway-specific branch prefix (`ww-{number}`):

- `implement-github` fires on `github.issue.labeled` (requiring `"actor.name" = { is = "me" }` so only you adding the `agent` label starts an agent on a shared repository), creates worktree `~/wt/web/ww-{number}` via `create-worktree`, and runs `claude-thread` on thread `{repo}:ww-{number}`.
- `follow-up` fires on `github.check.failed` and `github.pull_request.review` for `branch = { glob = "ww-*" }`, resuming the same thread in `~/wt/web/{branch}`. It intentionally omits `ensure` so a late CI failure after cleanup fails visibly with `dir_missing` in `wireway runs` instead of recreating a retired worktree.
- `cleanup` fires on `github.pull_request.merged` and `github.pull_request.closed` in the same thread and directory, so cleanup waits behind any running follow-up turn before calling `remove-worktree-if-safe {dir} {head.sha}`.

Because the branch name ties the three triggers together, `prompts/implement.md` tells the agent to stay on the current branch and never rename it or open the PR from a different branch.

`claude-thread` invokes `claude -p` non-interactively. Configure the tools you want the agent to use in `.claude/settings.json` (or pass `--allowedTools ...`, or `--dangerously-skip-permissions` only in an isolated environment) so it can edit files, run tests, commit, push, and call `gh pr create`.

The Linear variant (`implement.toml`) uses the issue identifier as its thread key and still uses `agent-turn` and `follow-pr` to register runtime subscriptions for reviews, CI, merge, and closure (restricting review reactions via `~/.config/wireway/reviewers` when present). Both recipes use `create-worktree` when the directory is absent: if the original branch is still checked out in the trash, the helper appends the new run ID to the branch name and starts from `origin/main`, leaving the old commits and checkout intact.

After a merge or closure, `remove-worktree-if-safe` receives the PR's final `{head.sha}` and requires an exact match with the worktree's `HEAD`. This works for squash merges and closed PRs even when the branch tracks `origin/main`. A missing SHA or a newer local commit keeps the worktree in place. When invoked without a SHA argument, cleanup checks that the upstream branch contains `HEAD`, falling back to `origin/main` when no upstream is configured.

Cleanup moves a clean, idle worktree to `~/.local/share/wireway/trash`. Another run can still start between the activity check and the move. Restore a moved checkout using `git worktree move` from the original repository. Inspect it before removing anything.

When upgrading, copy the updated scripts and prompts, keep scripts executable, merge changes from `implement.toml`, `implement-github.toml` and `review-prs.toml` into any customized copies you use, and run `wireway check` afterwards.

The failure notification example requires `jq`, `curl` and a `SLACK_WEBHOOK_URL` secret. It is an ordinary shell command. A failing notification can itself generate failure events up to the depth limit.

The review trigger skips fork PRs and drafts. It creates a detached worktree per PR number and full head SHA. Each review checks that the checkout is clean and at the requested commit. If a check fails, inspect the checkout before retrying. Review worktrees stay under `~/wt/web` until you remove them. Use `git -C ~/code/web worktree list` to find old revisions.

To run the isolated lifecycle locally, use `make integration` with the test database configured as described in the root README.
