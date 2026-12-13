# Move from Spool to Wireway

Wireway uses new names for commands, services, host directories, environment variables and local events. The database formats and thread UUIDs are unchanged. Fresh installs can start with the [quickstart](../README.md#run-locally-in-two-terminals).

## Before starting Wireway

1. Check `spool status`, `spool runs --active` and `spool --json subs`. Let queued and active jobs finish. Save the definitions of subscriptions that use `spool.*`, invoke the old CLI or reference old helper paths. Those commands are stored literally.
2. Stop the old daemon. If installed as a user service, run `spool daemon uninstall` with the old binary. It keeps your data. Back up the config and state directories. Keep the old service stopped throughout the move to avoid duplicate deliveries.
3. Run this in a terminal with the same home and XDG settings as the old daemon. This copies the configuration, run logs, credentials and SQLite database. It keeps the copied token inactive until you finish reviewing the setup. It stops if a destination already exists. If you already started Wireway, inspect and back up both installations before choosing which data to keep.

```sh
(
  set -eu
  umask 077
  config=${XDG_CONFIG_HOME:-"$HOME/.config"}
  state=${XDG_STATE_HOME:-"$HOME/.local/state"}
  for path in "$config/wireway" "$state/wireway"; do
    if [ -e "$path" ] || [ -L "$path" ]; then
      echo "Destination already exists at $path" >&2
      exit 1
    fi
  done
  test -f "$state/spool/spool.db"
  if [ -d "$config/spool" ]; then
    cp -Rp "$config/spool/." "$config/wireway"
  else
    mkdir -p "$config/wireway"
  fi
  mkdir "$state/wireway"
  for suffix in '' -wal -shm -journal; do
    source_file="$state/spool/spool.db$suffix"
    if [ -f "$source_file" ]; then
      cp -p "$source_file" "$state/wireway/wireway.db$suffix"
    fi
  done
  if [ -d "$state/spool/runs" ]; then
    cp -Rp "$state/spool/runs" "$state/wireway/runs"
  fi
  if [ -f "$state/spool/token" ]; then
    cp -p "$state/spool/token" "$state/wireway/token.pending"
  fi
)
```

## Update the copied settings

| Previous name | Wireway name |
| --- | --- |
| `spool` and `spool-server` | `wireway` and `wireway-server` |
| `SPOOL_*` | `WIREWAY_*` |
| `spool.run.finished`, `spool.run.failed`, `spool.trigger.red` | `wireway.run.finished`, `wireway.run.failed`, `wireway.trigger.red` |
| `~/.config/spool` | `~/.config/wireway` |
| `~/.local/state/spool/spool.sock` | `~/.local/state/wireway/wireway.sock` |
| `~/spool` | `~/wireway` for new installations |

Edit or create `config.toml` in the new configuration directory. Review each trigger, script and wrapper, including any symlinks to the old configuration. Put the directory containing `wireway` on the configured `path`. Keep existing work directories in `roots` so stored subscriptions still point at their original locations. For the old default, explicitly set `roots = ["~/spool"]` if you had no `roots` entry. The copy leaves checkouts and archived worktrees in place. Merge any local customizations into the updated [example helpers](../examples/README.md).

If you host the event server, update the executable and its `WIREWAY_PUBLIC_URL` and `WIREWAY_LISTEN` settings. Keep `DATABASE_URL`, provider credentials, webhook URLs and the public server origin unchanged. Finish or restart any sign-in flow during the switch.

## Verify the move

Run `wireway check --static` followed by `wireway check`. An offline daemon warning is expected. Local triggers and schedules can run at startup, so review them first. Start `wireway daemon` or use `wireway daemon install` to register the new service. Check `wireway status`, `wireway triggers`, `wireway runs` and `wireway subs`.

External event subscriptions with unchanged commands and valid directories can continue as they are. Use `wireway subs rm ID` to remove obsolete registrations from the copy. Recreate subscriptions that use renamed commands, local event types or helper paths with the same thread and directory. For an open PR, see [the recipe guide](../examples/README.md). Historical events and run output keep their original names.

When you are ready to reconnect, run this in a second terminal with the same XDG settings. Wireway picks up the token automatically. If you used Wireway to sign in again, keep the new token.

```sh
state=${XDG_STATE_HOME:-"$HOME/.local/state"}/wireway
if [ -f "$state/token.pending" ] && [ ! -e "$state/token" ]; then
  mv "$state/token.pending" "$state/token"
fi
```
