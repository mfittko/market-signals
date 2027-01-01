#!/bin/sh
# Starts one process of a copy. The api, the worker, the console and the heartbeat share one loopback address, as in a pod.
set -eu
db=/app/platform/.dev/ms.db
data=/app/platform/.dev/data # the target of the link /app/data; a new volume does not hold it
# Two uses of one file on the volume of the database. Its lock: shared for an api and for each backup copy, exclusive for
# a restore. Its text: the state of the database before a restore; empty after a complete one.
mark=$db.restore

die() { echo "error: $*" >&2; exit 1; }
state() { echo before; stat -c '%n %i %s %.9Z' "$db" "$db-wal" 2>/dev/null || :; }
# A restore that refused, or that was killed before its first change, leaves the state as it was.
incomplete() { [ -s "$mark" ] && [ "$(cat "$mark")" != "$(state)" ]; }

# use_db: keeps the shared lock until this process and its children end
use_db() {
  mkdir -p "$data"
  exec 9>>"$mark"
  flock -ns 9 || die "a restore of this database is running; wait until it ends, then start this again"
  ! incomplete || die "a restore of this database did not finish; run restore <folder> again until it prints 'restored.'." \
    "The files from before the restore are in $(dirname "$db")/.pre-restore-*"
  : >"$mark"
}

backup() {
  use_db
  # backup.sh would mark an empty folder as a copy without a database, and restore refuses a copy without this table
  [ -f "$db" ] && [ "$(sqlite3 -init /dev/null -batch -noheader -list -cmd '.timeout 60000' "$db" \
    "select count(*) from sqlite_master where type='table' and name='agents'")" = 1 ] ||
    die "$db is missing or not ready, so there is nothing to back up; start the api, then start the backup again"
  /app/platform/scripts/backup.sh "$MS_BACKUP_DIR" || [ $? = 3 ] # 3: the new copy is complete, only old ones could not go
}

restore() {
  mkdir -p "$data"
  exec 9>>"$mark" 8>>"$db.lock" # the second file is the lock of the api itself
  { flock -n 9 && flock -n 8; } ||
    die "an api, a backup copy or another restore uses the database; stop the api, or wait until the copy or the other" \
      "restore ends, then run the restore again; nothing was restored"
  # after a restore that did not finish, the old text must stay until one completes
  if ! incomplete; then
    before="$(state)"
    echo "$before" >"$mark"
  fi
  sync -f "$mark" # the text reaches the disk before the first change
  # The word is the answer to its question. After a refusal without a change, a later change of the file times must not
  # block the api, so the text goes. The text of an earlier restore that did not finish stays.
  echo restore | /app/platform/scripts/backup.sh restore "$1" || {
    code=$?
    incomplete || : >"$mark"
    exit "$code"
  }
  sync -f "$db"
  : >"$mark"
}

case "${1:-}" in
  # the api refuses this address without MS_LOGIN, so an open console never shows data without a login
  api) use_db; cd /app/platform && exec /app/bin/api -addr 0.0.0.0:8080 -db "$db" ;;
  # a fixed name, because the default is the host name and would add one worker with each update
  worker) exec /app/bin/worker -id worker-1 ;;
  # At SIGTERM, Next.js waits for every open request, and an open event stream never ends. The preloaded handler ends
  # the console after 5 seconds, the time that the api also gives to open requests.
  console) cd /app/platform/web && exec node \
    --import 'data:text/javascript,process.on("SIGTERM",()=>setTimeout(()=>process.exit(143),5000))' \
    node_modules/next/dist/bin/next start -p 3000 -H 0.0.0.0 ;;
  # The shell runs a trap only between commands or in wait, so the copy and the sleep run in the background. The shell is
  # the first process of the container, so its end also ends a running copy. A failed copy ends the loop through set -e.
  backup)
    trap 'exit 143' TERM INT
    while :; do
      backup & wait $!
      sleep 86400 & wait $!
    done ;;
  heartbeat) exec node /app/platform/deploy/heartbeat.mjs ;;
  restore) restore "${2:?usage: entry.sh restore <backup folder>}" ;;
  # works beside a running api and without one. Never the argument of a pod, because its log would then hold the code.
  recovery-code)
    name="${2:?usage: entry.sh recovery-code <login name>}"
    # Before use_db, which would create its file on an empty volume. With text in that file, use_db reports the restore.
    [ -s "$db" ] || [ -s "$mark" ] ||
      die "there is no database at $db; start this version once, then create the recovery code again"
    use_db
    exec /app/bin/api -db "$db" -recovery-code "$name" ;;
  *) echo "usage: entry.sh api|worker|console|backup|heartbeat|restore <backup folder>|recovery-code <login name>" >&2; exit 2 ;;
esac
