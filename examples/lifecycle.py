"""Run via the server testscript fixture. Never contacts an external provider."""

import hashlib, hmac, signal

checkout, remote = example_checkout("implement-github")
script(
    "gh",
    r"""
set -eu
case "$1 $2" in
 "pr create") touch "$HOME/open" ;;
 *) exit 2 ;;
esac""",
)
script(
    "claude",
    r"""
set -eu
session="$HOME/.claude/projects/demo/$3.jsonl"
mkdir -p "$(dirname "$session")"
case "$2" in
 --session-id) test ! -e "$session" ;;
 --resume) test -s "$session" ;;
 *) exit 2 ;;
esac
cat >> "$session"
echo >> "$session"
echo "$2 $3 $WIREWAY_THREAD_TURN" >> "$HOME/turns"
echo "$WIREWAY_THREAD_TURN" >> changes
git add changes
git commit -m "Turn $WIREWAY_THREAD_TURN"
git push origin HEAD
if [ "$2" = --session-id ]; then gh pr create; fi
if [ "$WIREWAY_THREAD_TURN" = 2 ]; then exit 3; fi
""",
)


def deliver(kind, action, number=130, actor="alex", head_sha="", branch="ww-7", **extra):
    data = dict(
        action=action,
        installation={"id": 42},
        repository={"id": 1, "full_name": "acme/web"},
        sender={"login": actor},
        pull_request={
            "number": number,
            "merged": True,
            "head": {"ref": branch, "sha": head_sha, "repo": {"id": 1}},
        },
        issue={"number": 7, "title": "Fix retries", "labels": [{"name": "agent"}]},
        label={"name": "agent"},
        check_suite={
            "conclusion": "failure",
            "head_branch": branch,
            "head_sha": "abc",
            "pull_requests": [{"number": number}],
        },
        review={"id": 5, "state": "changes_requested", "user": {"login": "alex"}},
    )
    data.update(extra)
    raw = json.dumps(data).encode()
    sig = hmac.new(b"secret", raw, hashlib.sha256).hexdigest()
    req = urllib.request.Request(
        server + "/webhooks/github",
        raw,
        {
            "X-Hub-Signature-256": "sha256=" + sig,
            "X-GitHub-Delivery": str(uuid.uuid4()),
            "X-GitHub-Event": kind,
        },
    )
    assert urllib.request.urlopen(req).status == 202


def deliver_while_daemon_paused():
    os.kill(proc.pid, signal.SIGSTOP)
    try:
        deliver("check_suite", "completed")
        time.sleep(0.4)
    finally:
        os.kill(proc.pid, signal.SIGCONT)


def external():
    return [v for v in events() if v["source"] == "github"]


start()
deliver("issues", "labeled")
first = finished(1)[0]
assert first["status"] == "done", (first, output(first, "stderr"))
directory = home / "wt/web/ww-7"
assert directory.exists() and (home / "open").exists()
assert not subs()
deliver("pull_request", "closed", number=131, branch="other-branch")
deliver("check_suite", "completed", actor="app[bot]")
wait(lambda: len(external()) == 3)
assert len(jobs()) == 1 and not subs()
deliver_while_daemon_paused()
second = finished(2)[1]
assert second["exit_code"] == 3 and not subs(), (second, output(second, "stderr"))
stop(True)
deliver("pull_request_review", "submitted")
start()
third = finished(3)[2]
assert third["status"] == "done" and not subs(), (third, output(third, "stderr"))
session = first["thread"]
history = (home / "turns").read_text().splitlines()
assert history == [
    f"--session-id {session} 1",
    f"--resume {session} 2",
    f"--resume {session} 3",
], history
assert git("show", "ww-7:changes", cwd=remote) == "1\n2\n3"
assert len(external()[-1]["data"]["review"]["comments"]) == 10
pr_head = git("rev-parse", "ww-7", cwd=remote)
assert git("rev-parse", "HEAD", cwd=directory) == pr_head
assert git("rev-parse", "--abbrev-ref", "@{upstream}", cwd=directory) == "origin/main"
git("merge", "--squash", "ww-7", cwd=checkout)
git("commit", "-m", "Squash issue 7", cwd=checkout)
git("push", "origin", "main", cwd=checkout)
assert git("rev-parse", "origin/main", cwd=checkout) != pr_head
assert git("diff", "--exit-code", "origin/main", "ww-7", cwd=checkout) == ""

deliver("pull_request", "closed", head_sha=pr_head)
last = finished(4)[3]
assert last["status"] == "done", (last, output(last, "stderr"))
assert last["thread"] == session and last["dir"] == str(directory), last
assert not subs() and len(jobs()) == 4
assert not directory.exists() and list(
    (home / ".local/share/wireway/trash").glob("ww-7-*/changes")
), (last, output(last), output(last, "stderr"))
assert git("rev-parse", "ww-7", cwd=checkout) == git(
    "rev-parse", "ww-7", cwd=remote
)
