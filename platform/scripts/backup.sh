#!/usr/bin/env bash
# Back up everything that would be painful to lose:
#   - the console's SQLite file platform/.dev/ms.db: agents, strategies, runs, imported history, advisory positions
#   - data/notes.md, the trader notes of the alert filter, and data/pb1.jsonl, the journal of the pullback forward test;
#     a journal at another path is not copied
#   - data/settings.json of the retired Node engine, which holds backupDir; its archive data/candles.db and
#     data/signals.db are not copied
#
#   scripts/backup.sh [dest-dir]      copy into <dest-dir>/<timestamp>/ (default: <main checkout>/tmp/backups)
#   (a folder is marked and kept only after its copies verify; a failed run removes its folder)
#   scripts/backup.sh scheduled       copy into the backupDir root named in data/settings.json (the daily launchd job);
#                                     fails without creating anything when settings.json is missing or not valid JSON,
#                                     or backupDir is unset, not absolute, holds a single quote, is inside the checkout,
#                                     missing or not writable, and fails when platform/.dev/ms.db is missing
#   scripts/backup.sh restore <dir>   restore platform/.dev/ms.db (asks first), and the notes and the journal when the
#                                     backup holds them; checks the backup file first, refuses
#                                     a symlinked ms.db and refuses while the api job is loaded or a process holds
#                                     ms.db (stop the api job first), and keeps the replaced files in a
#                                     new platform/.dev/.pre-restore-<timestamp>.XXXXXX/
#   scripts/backup.sh prune <dest-dir> apply the retention rule below without taking a backup
#
# Each destination keeps verified backups up to seven days old (604800 seconds inclusive, by local folder time)
# and always keeps its newest verified nonfuture copy. SQLite copies use the online backup API, so they are
# consistent while the api runs. Files are mode 600 because settings.json holds API keys.
#
# Exit status: 0 on success; 3 when old copies could not be deleted, for example because the folder cannot be listed (a
# new copy of the same run is complete and stays); 1 for every other error.
set -euo pipefail

WT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
. "$(dirname "${BASH_SOURCE[0]}")/main-root.sh"
MAIN="$(main_root "$WT")"
BUSY_TIMEOUT_MS=60000 # how long the copy of one database waits for locks, in total
DATA_FILES='notes.md pb1.jsonl' # the files in data/ that a restore brings back

die() { echo "error: $*" >&2; exit 1; }

# intact <file>: the SQLite file passes its integrity check. -init /dev/null and the output flags keep an owner
# ~/.sqliterc or $XDG_CONFIG_HOME/sqlite3/sqliterc from changing the answer the comparison reads.
intact() { [ "$(sqlite3 -init /dev/null -batch -noheader -list "$1" 'pragma integrity_check')" = ok ]; }

API_JOB=com.market-signals.platform-api
restore() {
  local dir="${1:-}" dev="$MAIN/platform/.dev" data="$MAIN/data" pre holders rc kept=0 f files='' old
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
  for f in $DATA_FILES; do [ ! -f "$dir/$f" ] || files="$files $f"; done
  echo "This replaces $dev/ms.db with the copy in $dir."
  [ -z "$files" ] || echo "This also replaces$files in $data."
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
  [ -z "$files" ] || mkdir -p "$data"
  # a new folder per restore, so a second restore in the same second never shares or replaces an earlier copy
  pre="$(mktemp -d "$dev/.pre-restore-$(date +%Y%m%d-%H%M%S).XXXXXX")" || die "could not create a pre-restore folder in $dev; nothing was restored"
  # no process holds the file, so the file and its WAL are the whole current state; a plain copy also keeps a file
  # that an earlier failed restore left damaged, which sqlite3 could not read
  for f in ms.db ms.db-wal $files; do
    case "$f" in ms.db*) old="$dev/$f" ;; *) old="$data/$f" ;; esac
    [ -f "$old" ] || continue
    command cp -p "$old" "$pre/$f" || { command rm -rf -- "$pre"; die "the rollback copy failed: $old; nothing changed"; }
    kept=1
  done
  [ "$kept" = 0 ] || echo "the current file is kept in $pre"
  command rm -f "$dev/ms.db-wal" "$dev/ms.db-shm"
  command cp -p "$dir/ms.db" "$dev/ms.db" || die "the copy failed: $dir/ms.db; restore incomplete (old file in $pre)"
  intact "$dev/ms.db" || die "the restored file failed its integrity check: $dev/ms.db (old file in $pre)"
  for f in $files; do
    command cp -p "$dir/$f" "$data/$f" || die "the copy failed: $dir/$f; restore incomplete (old file in $pre)"
  done
  echo "restored."
}

# Only folders this script wrote are pruned: the exact timestamp name AND the marker file inside.
# A destination that also holds the user's own folders (2023-03-taxes, 20240101-000000 copies) keeps them.
STAMP='[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9][0-9][0-9]'
MARKER=.ms-backup
verified_folder() {
  [[ ! -L $1 && -d $1 && ! -L $1/$MARKER && -f $1/$MARKER ]]
}

prune_failed() { echo "error: $*" >&2; exit 3; }

prune() {
  local root="${1:-}"; [ -d "$root" ] || die "usage: $0 prune <dest-dir>"
  # a real listing, because macOS can refuse a launchd job the listing of a folder that [ -r ] calls readable, and the
  # pattern below then matches nothing
  ls -- "$root" >/dev/null 2>&1 ||
    prune_failed "cannot list the backup folder $root, so no old copy was deleted; give this job the right to read the folder, or delete old copies by hand"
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
      rm -rf -- "$old" || prune_failed "could not delete the old copy $old; correct the cause, or delete old copies by hand"
    fi
  done
}

backup() {
  command -v sqlite3 >/dev/null || die "sqlite3 is required"
  local root="$1" db="$MAIN/platform/.dev/ms.db" out; out="$root/$(date +%Y%m%d-%H%M%S)"
  # plain mkdir: a second run in the same second fails here instead of sharing (and on failure deleting) this folder,
  # and a root that vanished after the scheduled checks (an unmounted disk) is not created on the main disk
  mkdir "$out" || die "could not create the backup folder (it already exists, or its root is missing): $out"
  chmod 700 "$out"
  # a failed run leaves no folder behind; the path is expanded now because bash 3.2 (/bin/bash) drops locals before EXIT
  trap "rm -rf -- $(printf '%q' "$out")" EXIT
  # platform/.dev/ms.db is the console's SQLite file; a checkout whose live stack never ran has none
  if [ -f "$db" ]; then
    sqlite3 -cmd ".timeout $BUSY_TIMEOUT_MS" "$db" ".backup '$out/ms.db'" || die "the SQLite copy failed: $db"
    intact "$out/ms.db" || die "the SQLite copy failed its integrity check: $out/ms.db"
  fi
  for f in settings.json $DATA_FILES; do [ -f "$MAIN/data/$f" ] && command cp -p "$MAIN/data/$f" "$out/$f"; done
  # an empty folder (no source file at all) has nothing to chmod
  for f in "$out"/*; do [ -e "$f" ] && chmod 600 "$f"; done
  : > "$out/$MARKER" # only a verified backup is marked, so prune and restore never see a broken one
  trap - EXIT
  echo "backup written to $out ($(du -sh "$out" | cut -f1))"
  prune "$root" # last, because it ends the run when it fails
}

# The scheduled job must never write to the main disk by accident, so it never creates its root.
scheduled() {
  local root main real settings="$MAIN/data/settings.json"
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
  # macOS can refuse a launchd job the real path of this folder; the builtin then gives the written path without its ..,
  # but keeps exactly two leading slashes
  real="$(cd "$root" 2>/dev/null && { /bin/pwd -P 2>/dev/null || pwd; })" || real="$root"
  case "$real/" in "$main"/* | "$MAIN"/* | /"$main"/* | /"$MAIN"/*) die "scheduled backup: backupDir is inside the checkout $MAIN: $root" ;; esac
  [ -w "$root" ] || die "scheduled backup: backupDir is not writable: $root"
  # the live stack always has its console file; a scheduled backup without it would look healthy and miss the console data
  [ -f "$MAIN/platform/.dev/ms.db" ] || die "scheduled backup: the console file $MAIN/platform/.dev/ms.db is missing"
  echo "$(date '+%Y-%m-%d %H:%M:%S') scheduled backup into $root"
  backup "$root"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
case "${1:-}" in
  restore) restore "${2:-}" ;;
  # without this case the removed command would be taken as a destination and create a folder of that name
  restore-sqlite) die "restore-sqlite is removed, because the Node engine is retired; use restore <backup-dir> for platform/.dev/ms.db" ;;
  scheduled) scheduled ;;
  prune) prune "${2:-}" ;;
  # only a manual run creates its root; the scheduled job never does
  *) root="${1:-$MAIN/tmp/backups}"; mkdir -p "$root"; backup "$root" ;;
esac
fi
