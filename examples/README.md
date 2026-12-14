# Using the examples

Read the trigger and every command it invokes before installing it. Adapt `acme/web`, the local checkout, upstream branch, permissions, prompts and package manager to your environment. The examples assume the default configuration directory and a host PATH containing the required tools.

1. Put the provided executable scripts in `~/.config/wireway/bin` and prompts in `~/.config/wireway/prompts`. Review existing files before copying over them.
2. Add `~/wt` to the host roots, create `~/wt/web`, and check that `~/code/web` has a current `origin/main`. The examples use real branches and pushes.
3. Configure the event server, sign in, and connect the appropriate sources. Commands use a minimal environment. Authenticate command-line tools through their normal local credential stores or declare individual secrets in `requires`.
4. Run `wireway check --static examples/triggers`. Add only the desired triggers with `wireway add`. Run `wireway check` and inspect `wireway triggers`.
5. Use `wireway triggers test implement-github --event event/testdata/github.issue.labeled.json` to inspect a dry run. The dry run starts no command.

The GitHub issue variant uses the repository and issue number as its stable thread key and requires `"actor.name" = { is = "me" }` so only you adding the `agent` label can start an agent on a shared repository. To restrict PR review reactions to specific teammates, list one GitHub handle per line in `~/.config/wireway/reviewers` (used by `follow-pr`). The Linear variant uses the issue identifier. Both use `create-worktree` when the directory is absent. If the original branch is still checked out in the trash, the helper appends the new run ID to the branch name and starts from `origin/main`. It leaves the old commits and checkout intact. Both recipes then call `agent-turn` and `follow-pr`. A turn that creates a PR registers two ongoing subscriptions for reviews and CI plus two mutually expiring, one-shot subscriptions for merge or closure. Registration runs even when the command fails. To retry registration, run `wireway run --dir ~/wt/web/issue-7 --thread 'acme/web#7' -- ~/.config/wireway/bin/follow-pr`.

After a merge or closure, `follow-pr` passes the PR's final `{head.sha}` to `remove-worktree-if-safe`. Cleanup requires an exact match with the worktree's `HEAD`. This works for squash merges and closed PRs even when the branch tracks `origin/main`. A missing SHA or a newer local commit keeps the worktree in place. When invoked without a SHA argument, cleanup checks that the upstream branch contains `HEAD`, falling back to `origin/main` when no upstream is configured.

Cleanup moves a clean, idle worktree to `~/.local/share/wireway/trash`. Another run can still start between the activity check and the move. Restore a moved checkout using `git worktree move` from the original repository. Inspect it before removing anything.

When upgrading, copy the new `create-worktree` helper and update `follow-pr` and `remove-worktree-if-safe` together. Keep them executable. Merge changes from `implement.toml`, `implement-github.toml` and `review-prs.toml` into any customized copies you use. Run `wireway check` afterwards.

Existing subscriptions keep their original arguments. If an open PR's merge subscription passes only `{dir}`, find it with `wireway subs`, remove that one subscription with `wireway subs rm ID`, then rerun `follow-pr` in the same directory and thread as shown above. A merge subscription that already passes `{head.sha}` needs no change.

The failure notification example requires `jq`, `curl` and a `SLACK_WEBHOOK_URL` secret. It is an ordinary shell command. A failing notification can itself generate failure events up to the depth limit.

The review trigger skips fork PRs and drafts. It creates a detached worktree per PR number and full head SHA. Each review checks that the checkout is clean and at the requested commit. If a check fails, inspect the checkout before retrying. Review worktrees stay under `~/wt/web` until you remove them. Use `git -C ~/code/web worktree list` to find old revisions.

To run the isolated lifecycle locally, use `make integration` with the test database configured as described in the root README.
