"""Shared process and stream fixtures for the numbered testscript cases."""

import sys, os, subprocess, time, json, uuid, urllib.request, pathlib, sqlite3, datetime, shutil
from pathlib import Path
from concurrent.futures import ThreadPoolExecutor

casepath = Path(sys.argv[1]).absolute()
base = Path.cwd()
home = base / "h"
root = home / "wireway"
repo = Path(os.environ["ROOT"])
config = home / ".config/wireway"
state = home / ".local/state/wireway"
triggers = config / "triggers"
for p in [root, triggers, state, home / "bin"]:
    p.mkdir(parents=True, exist_ok=True)
os.environ.update(
    HOME=str(home),
    XDG_CONFIG_HOME=str(home / ".config"),
    XDG_STATE_HOME=str(home / ".local/state"),
    PATH=str(home / "bin") + ":" + os.environ["PATH"],
    FOO="daemon-only",
    USER="tester",
    LOGNAME="tester",
)
os.chdir(root)
server = os.environ["URL"]
(state / "token").write_text("local")


def configure(maximum=8, user="alex", shell="/bin/sh"):
    (config / "config.toml").write_text(
        f'path = "{os.environ["PATH"]}"\nmax_runs = {maximum}\nshell = "{shell}"\nserver = "{server}"\n[identities]\ngithub = "{user}"\nlinear = "alex@example.org"\nwebhook = "yes"\n'
    )


configure()


def secret():
    p = config / "secrets.toml"
    p.write_text('API_KEY="required"\nPRIVATE="absent"')
    p.chmod(0o600)


def script(name, body):
    p = home / "bin" / name
    p.write_text("#!/bin/sh\n" + body + "\n")
    p.chmod(0o755)
    return str(p)


def cli(*args, rc=0, input="", timeout=12):
    r = subprocess.run(
        ["wireway", *map(str, args)],
        capture_output=True,
        text=True,
        input=input,
        timeout=timeout,
    )
    if rc is not None:
        assert r.returncode == rc, (args, r.returncode, r.stdout, r.stderr)
    return r.stdout.strip()


def js(*args):
    return json.loads(cli("--json", *args))


def jobs():
    return js("runs")[::-1]


def subs():
    return js("subs")


def events():
    return [json.loads(v) for v in cli("events").splitlines()]


def wait(predicate, seconds=9):
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        value = predicate()
        if value:
            return value
        time.sleep(0.03)
    raise AssertionError(
        (
            "timeout",
            cli("status", rc=None),
            cli("runs", rc=None),
            [x["type"] for x in events()],
        )
    )


proc = None


def start():
    global proc
    proc = subprocess.Popen(["wireway", "daemon"], stdin=subprocess.DEVNULL)
    wait(lambda: proc.poll() is None and "running" in cli("status", rc=None))


def stop(kill=False):
    global proc
    if proc is not None:
        proc.kill() if kill else proc.terminate()
        proc.wait(timeout=15)
        proc = None


def add(on="github.pull_request.opened", cmd="echo yes", extra="", name="test"):
    p = triggers / (name + ".toml")
    p.write_text(
        "on = " + json.dumps(on) + "\nrun = " + json.dumps(cmd) + "\n" + extra + "\n"
    )
    return p


pr = "github.pull_request."
review = pr + "review"
merge = pr + "merged"
closed = pr + "closed"
ci = "github.check.failed"
issue = "github.issue.labeled"


def emit(kind=pr + "opened", self=False, at="", repo_name=None, **data):
    e = json.loads((repo / "event/testdata" / (kind + ".json")).read_text())
    e["id"] = "evt_" + uuid.uuid4().hex[:26].upper()
    e["actor"]["self"] = self
    if at:
        e["at"] = at
    if repo_name:
        e["data"]["repo"] = repo_name
    e["data"].update(data)
    raw = json.dumps(e, separators=(",", ":"))
    urllib.request.urlopen(server, data=raw.encode()).close()
    if proc:
        wait(lambda: any(v["id"] == e["id"] for v in events()))
    return e


def finished(n=1):
    wait(lambda: len(jobs()) >= n and not int(cli("runs", "--active", "--count")))
    return jobs()


def output(j, stream="stdout"):
    p = state / "runs" / j["id"] / stream
    return p.read_text() if p.exists() else ""


def detach(cmd, *args):
    return cli("run", "--detach", *args, "--", "sh", "-c", cmd)


def on(kind=review, *flags, cmd="echo delivered", thread="T", directory=root):
    return cli(
        "on",
        kind,
        "--dir",
        directory,
        "--thread",
        thread,
        *flags,
        "--",
        "sh",
        "-c",
        cmd,
    )


def checkmatch(
    extra="", kind=pr + "opened", pattern=pr + "opened", expect=True, **data
):
    add(pattern, extra=extra)
    start()
    emit(kind, **data)
    assert bool(jobs()) == expect, jobs()


def schedule():
    add("schedule", extra="schedule = { at = 2025-01-01T00:00:00Z }")


def race(maximum):
    configure(maximum)
    start()
    detach("touch a; while ! test -f release; do sleep .05; done", "--thread", "A")
    wait(lambda: Path("a").exists())
    detach("touch b", "--thread", "B")
    if maximum == 1:
        assert jobs()[1]["status"] == "queued"
    else:
        wait(lambda: Path("b").exists())
    Path("release").touch()
    finished(2)


def catch(since=""):
    start()
    detach(
        "touch started; while ! test -f go; do sleep .05; done; wireway on "
        + ci
        + " "
        + since
        + " -- echo caught"
    )
    wait(lambda: Path("started").exists())
    emit(ci)
    Path("go").touch()


def refuse(code):
    j = finished()[0]
    assert (j["status"], j["exit_code"], j["reason"]) == ("refused", 78, code), j


def send_linear(payload, delivery=None, expected=202):
    import hashlib, hmac

    body = json.dumps(
        dict(organizationId="w", webhookId="000042e3-d123-4980-b49f-8e140eef9329", **payload)
    ).encode()
    signature = hmac.new(b"secret", body, hashlib.sha256).hexdigest()
    headers = {"Linear-Signature": signature}
    if delivery:
        headers["Linear-Delivery"] = delivery
    request = urllib.request.Request(server + "/webhooks/linear", body, headers)
    try:
        with urllib.request.urlopen(request) as response:
            assert response.status == expected
    except urllib.error.HTTPError as error:
        assert error.code == expected, error


def received(source):
    marker = cli("hook", "create", "marker")
    with urllib.request.urlopen(marker, data=b"done") as response:
        assert response.status == 202
    wait(lambda: any(e["type"] == "webhook.marker" for e in events()))
    return [e for e in events() if e["source"] == source]


def git(*args, cwd):
    return subprocess.run(
        ["git", *args], cwd=cwd, check=True, text=True, capture_output=True
    ).stdout.strip()


def example_checkout(trigger):
    checkout = home / "code/web"
    remote = home / "remote.git"
    checkout.mkdir(parents=True)
    git("init", "--bare", "-b", "main", remote, cwd=home)
    git("init", "-b", "main", cwd=checkout)
    git("config", "user.name", "Test", cwd=checkout)
    git("config", "user.email", "local@example.org", cwd=checkout)
    git("commit", "--allow-empty", "-m", "Base", cwd=checkout)
    git("remote", "add", "origin", remote, cwd=checkout)
    git("push", "-u", "origin", "main", cwd=checkout)
    (home / "wt/web").mkdir(parents=True)
    cfg = config / "config.toml"
    cfg.write_text('roots=["~/wireway", "~/wt"]\n' + cfg.read_text())
    for name in ["prompts", "bin"]:
        shutil.copytree(repo / "examples" / name, config / name)
    shutil.copy(repo / "examples/triggers" / (trigger + ".toml"), triggers)
    return checkout, remote


try:
    exec(compile(casepath.read_text(), str(casepath), "exec"))
finally:
    stop()
