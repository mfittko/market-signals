#!/usr/bin/env bash
# Back up everything that would be painful to lose:
#   - the console's SQLite file platform/.dev/ms.db: agents, strategies, runs, imported history, advisory positions
#   - the engine's SQLite files (candles, signals) and its settings and notes
#
#   scripts/backup.sh [dest-dir]      copy into <dest-dir>/<timestamp>/ (default: <main checkout>/tmp/backups)
#   (a folder is marked and kept only after its copies verify; a failed run removes its folder)
#   scripts/backup.sh scheduled       copy into the backupDir root named in data/settings.json (the daily launchd job);
#                                     fails without creating anything when settings.json is missing or not valid JSON,
#                                     or backupDir is unset, not absolute, holds a single quote, is inside the checkout,
#                                     missing or not writable, and fails when platform/.dev/ms.db is missing
#   scripts/backup.sh restore <dir>   restore platform/.dev/ms.db (asks first); checks the backup file first, refuses
#                                     a symlinked ms.db and refuses while the api job is loaded or a process holds
#                                     ms.db (stop the api job first), and keeps the old file in a
#                                     new platform/.dev/.pre-restore-<timestamp>.XXXXXX/
#   scripts/backup.sh restore-sqlite <dir>  restore candles.db, signals.db and settings.json (asks first); checks the
#                                     backup files first, stops the engine job during the copy, refuses while another
#                                     process holds the databases, and, once the engine is stopped, keeps the old files
#                                     in data/.pre-restore-<timestamp>/
#   scripts/backup.sh prune <dest-dir> apply the retention rule below without taking a backup
#
# Each destination keeps verified backups up to seven days old (604800 seconds inclusive, by local folder time)
# and always keeps its newest verified nonfuture copy. SQLite copies use the online backup API, so they are
# consistent while the engine runs. Files are mode 600 because settings.json holds API keys.
set -euo pipefail

WT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
. "$(dirname "${BASH_SOURCE[0]}")/main-root.sh"
MAIN="$(main_root "$WT")"
BUSY_TIMEOUT_MS=60000 # how long the copy of one database waits for locks, in total

die() { echo "error: $*" >&2; exit 1; }

# intact <file>: the SQLite file passes its integrity check. -init /dev/null and the output flags keep an owner
# ~/.sqliterc or $XDG_CONFIG_HOME/sqlite3/sqliterc from changing the answer the comparison reads.
intact() { [ "$(sqlite3 -init /dev/null -batch -noheader -list "$1" 'pragma integrity_check')" = ok ]; }

API_JOB=com.market-signals.platform-api
restore() {
  local dir="${1:-}" dev="$MAIN/platform/.dev" pre holders rc kept=0
  local stop="stop the api job with launchctl bootout gui/$(id -u)/$API_JOB, run the restore again, then run MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up"
  [ -f "$dir/$MARKER" ] && [ -f "$dir/ms.db" ] || die "usage: $0 restore <backup-dir containing $MARKER and ms.db>"
  command -v sqlite3 >/dev/null || die "sqlite3 is required"
  command -v lsof >/dev/null || die "lsof is required"
  # SQLite keeps -wal and -shm next to the link target, so the rollback copy and their removal would miss them
  [ ! -L "$dev/ms.db" ] || die "$dev/ms.db is a symlink; replace it with the file it points to and run the restore again; nothing was restored"
  intact "$dir/ms.db" || die "the backup file failed its integrity check: $dir/ms.db; nothing was restored"
  # an empty file passes the integrity check
  [ "$(sqlite3 -init /dev/null -batch -noheader -list "$dir/ms.db" "select count(*) from sqlite_master where type='table' and name='agents'")" = 1 ] ||
    die "the backup file is empty or holds no agents table: $dir/ms.db; nothing was restored"
  echo "This replaces $dev/ms.db with the copy in $dir."
  read -r -p "Type 'restore' to continue: " a; [ "$a" = restore ] || die "cancelled"
  # a KeepAlive job that crash-loops can hold no file at the lsof check and restart before the copy
  if launchctl print "gui/$(id -u)/$API_JOB" >/dev/null 2>&1; then die "the api job $API_JOB is loaded; $stop; nothing was restored"; fi
  if [ -f "$dev/ms.db" ]; then
    # only an empty holder list (exit 1, no output) means free; an lsof error counts as held
    holders="$(lsof -w -t -- "$dev/ms.db" 2>&1)" && rc=0 || rc=$?
    if [ "$rc" != 1 ] || [ -n "$holders" ]; then die "a process still holds $dev/ms.db, or lsof could not check it (${holders:-exit $rc}); $stop; nothing was restored"; fi
  fi
  # the scheduled prune can remove the folder while the prompt waits
  [ -f "$dir/ms.db" ] || die "the backup folder changed after the check ($dir/ms.db is gone); nothing was restored"
  mkdir -p "$dev"
  # a new folder per restore, so a second restore in the same second never shares or replaces an earlier copy
  pre="$(mktemp -d "$dev/.pre-restore-$(date +%Y%m%d-%H%M%S).XXXXXX")" || die "could not create a pre-restore folder in $dev; nothing was restored"
  # no process holds the file, so the file and its WAL are the whole current state; a plain copy also keeps a file
  # that an earlier failed restore left damaged, which sqlite3 could not read
  for f in ms.db ms.db-wal; do
    [ -f "$dev/$f" ] || continue
    command cp -p "$dev/$f" "$pre/$f" || { command rm -rf -- "$pre"; die "the rollback copy failed: $dev/$f; nothing changed"; }
    kept=1
  done
  [ "$kept" = 0 ] || echo "the current file is kept in $pre"
  command rm -f "$dev/ms.db-wal" "$dev/ms.db-shm"
  command cp -p "$dir/ms.db" "$dev/ms.db" || die "the copy failed: $dir/ms.db; restore incomplete (old file in $pre)"
  intact "$dev/ms.db" || die "the restored file failed its integrity check: $dev/ms.db (old file in $pre)"
  echo "restored."
}

# Only folders this script wrote are pruned: the exact timestamp name AND the marker file inside.
# A destination that also holds the user's own folders (2023-03-taxes, 20240101-000000 copies) keeps them.
STAMP='[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9][0-9][0-9]'
MARKER=.ms-backup
verified_folder() {
  [[ ! -L $1 && -d $1 && ! -L $1/$MARKER && -f $1/$MARKER ]]
}

prune() {
  local root="${1:-}"; [ -d "$root" ] || die "usage: $0 prune <dest-dir>"
  local now d stamp parsed epoch newest='' newest_epoch old old_epoch
  now=$(date +%s) || return 0
  [[ $now =~ ^(0|[1-9][0-9]{0,11})$ ]] || return 0
  for d in "$root"/$STAMP; do
    verified_folder "$d" || continue
    stamp=${d##*/}
    # Round-trip local time so normalized dates and missing hours during spring forward are skipped.
    if [[ $OSTYPE == darwin* ]]; then
      parsed=$(date -j -f '%Y%m%d-%H%M%S' "$stamp" '+%s %Y%m%d-%H%M%S' 2>/dev/null) || continue
    else
      parsed=$(date -d "${stamp:0:8} ${stamp:9:2}:${stamp:11:2}:${stamp:13:2}" '+%s %Y%m%d-%H%M%S' 2>/dev/null) || continue
    fi
    epoch=${parsed%% *}
    [[ $epoch =~ ^-?[0-9]+$ && $parsed == "$epoch $stamp" && $epoch -le $now ]] || continue

    # Only the older of two eligible copies can be removed, regardless of scan order.
    if [[ -z $newest || $epoch -gt $newest_epoch ]]; then
      old=$newest old_epoch=${newest_epoch:-0}
      newest=$d newest_epoch=$epoch
    else
      old=$d old_epoch=$epoch
    fi
    if [[ -n $old && $old_epoch -lt $((now - 604800)) ]]; then
      # A sync client may have moved or replaced either folder during the scan.
      verified_folder "$newest" && verified_folder "$old" || return 0
      rm -rf -- "$old"
    fi
  done
}

backup() {
  command -v sqlite3 >/dev/null || die "sqlite3 is required"
  local root="$1" out; out="$root/$(date +%Y%m%d-%H%M%S)"
  # plain mkdir: a second run in the same second fails here instead of sharing (and on failure deleting) this folder,
  # and a root that vanished after the scheduled checks (an unmounted disk) is not created on the main disk
  mkdir "$out" || die "could not create the backup folder (it already exists, or its root is missing): $out"
  chmod 700 "$out"
  # a failed run leaves no folder behind; the path is expanded now because bash 3.2 (/bin/bash) drops locals before EXIT
  trap "rm -rf -- $(printf '%q' "$out")" EXIT
  # platform/.dev/ms.db is the console's SQLite file; a checkout whose live stack never ran has none
  for src in "$MAIN/data/candles.db" "$MAIN/data/signals.db" "$MAIN/platform/.dev/ms.db"; do
    [ -f "$src" ] || continue
    sqlite3 -cmd ".timeout $BUSY_TIMEOUT_MS" "$src" ".backup '$out/$(basename "$src")'" || die "the SQLite copy failed: $src"
  done
  for f in settings.json notes.md; do [ -f "$MAIN/data/$f" ] && command cp -p "$MAIN/data/$f" "$out/$f"; done
  # an empty folder (no source file at all) has nothing to chmod
  for f in "$out"/*; do [ -e "$f" ] && chmod 600 "$f"; done
  for f in candles.db signals.db ms.db; do
    [ -f "$out/$f" ] || continue
    intact "$out/$f" || die "the SQLite copy failed its integrity check: $out/$f"
  done
  : > "$out/$MARKER" # only a verified backup is marked, so prune and restore never see a broken one
  trap - EXIT
  prune "$root"
  echo "backup written to $out ($(du -sh "$out" | cut -f1))"
}

# The scheduled job must never write to the main disk by accident, so it never creates its root.
scheduled() {
  local root main settings="$MAIN/data/settings.json"
  command -v jq >/dev/null || die "jq is required"
  [ -f "$settings" ] || die "scheduled backup: $settings is missing"
  root="$(jq -r '.backupDir // empty' "$settings")" || die "scheduled backup: $settings could not be read as JSON"
  [ -n "$root" ] || die "scheduled backup: backupDir is not set in $settings"
  case "$root" in /*) ;; *) die "scheduled backup: backupDir must be an absolute path: $root" ;; esac
  # backup() passes the path to sqlite3 inside '...', which a single quote would end early
  case "$root" in *"'"*) die "scheduled backup: backupDir must not contain a single quote: $root" ;; esac
  [ -d "$root" ] || die "scheduled backup: backupDir does not exist: $root"
  # /bin/pwd returns the on-disk case; the builtin keeps the typed case, which a case-insensitive disk would let past
  main="$(cd "$MAIN" && /bin/pwd -P)"
  case "$(cd "$root" && /bin/pwd -P)/" in "$main"/*) die "scheduled backup: backupDir is inside the checkout $MAIN: $root" ;; esac
  [ -w "$root" ] || die "scheduled backup: backupDir is not writable: $root"
  # the live stack always has its console file; a scheduled backup without it would look healthy and miss the console data
  [ -f "$MAIN/platform/.dev/ms.db" ] || die "scheduled backup: the console file $MAIN/platform/.dev/ms.db is missing"
  echo "$(date '+%Y-%m-%d %H:%M:%S') scheduled backup into $root"
  backup "$root"
}

SRV=com.market-signals.signal-server
start_engine() {
  local n=0
  # launchd refuses a bootstrap while a slow bootout still has the job loaded, so wait up to 60 s for it to go
  while launchctl print "gui/$(id -u)/$SRV" >/dev/null 2>&1 && [ "$n" -lt 120 ]; do n=$((n + 1)); sleep 0.5; done
  launchctl bootstrap "gui/$(id -u)" "$HOME/Library/LaunchAgents/$SRV.plist" ||
    echo "warning: could not start $SRV; run: launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/$SRV.plist" >&2
}

restore_sqlite() {
  local dir="${1:-}" data="$MAIN/data" pre f n=0 stopped=0 want=""
  [ -f "$dir/$MARKER" ] || die "usage: $0 restore-sqlite <backup-dir containing $MARKER>"
  command -v sqlite3 >/dev/null || die "sqlite3 is required"
  command -v lsof >/dev/null || die "lsof is required"
  for f in candles.db signals.db settings.json; do if [ -f "$dir/$f" ]; then want="$want $f"; fi; done
  # a damaged backup file is refused before anything stops or changes
  for f in candles.db signals.db; do
    [ -f "$dir/$f" ] || continue
    intact "$dir/$f" || die "the backup file failed its integrity check: $dir/$f; nothing was restored"
  done
  echo "This replaces candles.db, signals.db and settings.json in $data with the copies in $dir."
  read -r -p "Type 'restore' to continue: " a; [ "$a" = restore ] || die "cancelled"
  if launchctl print "gui/$(id -u)/$SRV" >/dev/null 2>&1; then
    launchctl bootout "gui/$(id -u)/$SRV" 2>/dev/null || true
    # armed before the wait: a job that unloads only after the wait gives up still starts again
    stopped=1
    trap start_engine EXIT # the engine job this run stopped starts again on a failure too
    while launchctl print "gui/$(id -u)/$SRV" >/dev/null 2>&1; do
      n=$((n + 1)); [ "$n" -gt 20 ] && die "$SRV was asked to stop but did not stop within 10 s; nothing was restored"
      sleep 0.5
    done
  fi
  # an engine started outside launchd (node scripts/signal-server.mjs) still holds the files
  for f in candles.db signals.db; do
    if [ -f "$data/$f" ] && lsof -t -- "$data/$f" >/dev/null 2>&1; then
      die "a process still holds $data/$f (an engine running outside launchd?); stop it first; nothing was restored"
    fi
  done
  # the scheduled prune can remove the folder while the prompt waits; a vanished file must not end as "restored."
  for f in "$MARKER" $want; do
    [ -f "$dir/$f" ] || die "the backup folder changed after the check ($dir/$f is gone); nothing was restored"
  done
  # the rollback copy is taken only now, so no engine write lands between it and the restore
  pre="$data/.pre-restore-$(date +%Y%m%d-%H%M%S)"
  mkdir -p "$pre" && chmod 700 "$pre"
  for f in candles.db signals.db; do
    [ -f "$data/$f" ] || continue
    sqlite3 -cmd ".timeout $BUSY_TIMEOUT_MS" "$data/$f" ".backup '$pre/$f'" || die "the rollback copy failed: $data/$f; nothing was restored"
  done
  if [ -f "$data/settings.json" ]; then command cp -p "$data/settings.json" "$pre/settings.json"; fi
  echo "the current files are kept in $pre"
  # the rollback copy above can take seconds, so a prune can still remove the folder before this copy
  for f in $want; do
    [ -f "$dir/$f" ] || die "the backup folder changed during the restore ($dir/$f is gone); restore incomplete (old files in $pre)"
    [ "$f" = settings.json ] && { command cp -p "$dir/$f" "$data/$f"; continue; }
    command rm -f "$data/$f-wal" "$data/$f-shm"
    command cp -p "$dir/$f" "$data/$f"
    intact "$data/$f" || die "the restored file failed its integrity check: $data/$f (old files in $pre)"
  done
  trap - EXIT
  if [ "$stopped" = 1 ]; then start_engine; fi
  echo "restored."
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
case "${1:-}" in
  restore) restore "${2:-}" ;;
  restore-sqlite) restore_sqlite "${2:-}" ;;
  scheduled) scheduled ;;
  prune) prune "${2:-}" ;;
  # only a manual run creates its root; the scheduled job never does
  *) root="${1:-$MAIN/tmp/backups}"; mkdir -p "$root"; backup "$root" ;;
esac
fi
