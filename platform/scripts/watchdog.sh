#!/usr/bin/env bash
# Watch the live stack from outside it. `switch-launchd.sh up` installs a launchd job that runs this every 5 minutes.
# It uses only bash, git, curl, jq, sqlite3, find and osascript, so it still runs while the API is down.
#
#   backup: fails when the newest backup is older than 26 hours, or backupDir (data/settings.json) is unset or missing;
#           it notifies at once. The age is backup.ageSeconds of the health answer, because macOS can refuse a launchd
#           job the listing of backupDir. No health answer leaves the state unchanged.
#   backup-age: fails when the health answer holds no such age; it notifies at once and leaves the backup state unchanged
#   health: fails when http://127.0.0.1:8080/api/v1/health does not answer 2xx; it notifies once the failure
#           has lasted 10 minutes in a row (a passing run resets the clock, and so does a gap of more than
#           15 minutes since the last run, such as a Mac sleep or a stopped job, because no run saw that time)
#   pipeline: when the health check answers 2xx, each condition in its "degraded" list is its own check, state file
#           cond-<name>, with the same 10-minute rule; it notifies "Pipeline degraded: <name> (<detail>)", and
#           "Pipeline recovered: <name>" once the condition is gone. A health answer without a usable "degraded"
#           list, or no answer, leaves every cond-* state unchanged.
#
# Each failure notifies once, and the first passing run after that notification notifies the recovery once.
# The notification is a desktop notification, plus a Pushover push when PUSHOVER_ENABLED, PUSHOVER_TOKEN and
# PUSHOVER_USER are set in the Go store (platform/.dev/ms.db), where the console saves them. When the store cannot be
# read, the watchdog logs a warning and sends the desktop notification only.
# State lives in platform/.dev/watchdog/, one file per check.
set -euo pipefail

WT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
. "$(dirname "${BASH_SOURCE[0]}")/main-root.sh"
MAIN="$(main_root "$WT")"
SETTINGS="$MAIN/data/settings.json"
DB="$MAIN/platform/.dev/ms.db"
STATE="$WT/platform/.dev/watchdog"
HEALTH_URL=http://127.0.0.1:8080/api/v1/health
BACKUP_MAX_S=$((26 * 3600)) # the daily job runs at 03:30, so 26 hours allows one late run
HEALTH_GRACE_S=600

now() { date +%s; }

# Prints the three PUSHOVER_ values of the Go store as one JSON object, and nothing when the store cannot be read.
# Without -readonly: a read-only open of a WAL store can fail while the api is stopped. A value that is not JSON fails
# the query. The sqlite3 error stays hidden, because it could quote a value.
pushover_values() {
  local v
  if [ -f "$DB" ] && v="$(sqlite3 -init /dev/null -batch -noheader -list -cmd '.timeout 2000' -cmd 'PRAGMA query_only=1' "$DB" \
    "SELECT json_group_object(key, json(value)) FROM settings WHERE key IN ('PUSHOVER_ENABLED', 'PUSHOVER_TOKEN', 'PUSHOVER_USER')" 2>/dev/null)"; then
    printf '%s\n' "$v"
    return 0
  fi
  echo "warning: could not read the Pushover values from the Go store; no Pushover push is sent" >&2
}

notify() { # message
  local push
  echo "$(date '+%F %T') $1"
  # the message goes in as an argument, so no text can break the AppleScript
  osascript -e 'on run argv' -e 'display notification (item 1 of argv) with title "market-signals watchdog"' -e 'end run' "$1" >/dev/null 2>&1 || true
  # the token and user key go to jq and curl on stdin, never on argv, which any ps snapshot shows; printf is a builtin,
  # and a here-string would write them to a temp file
  push="$(pushover_values)"
  printf '%s\n' "$push" |
    jq -e '(.PUSHOVER_ENABLED | . == "1" or . == true or . == 1) and (.PUSHOVER_TOKEN // "") != "" and (.PUSHOVER_USER // "") != ""' \
      >/dev/null 2>&1 || return 0
  printf '%s\n' "$push" |
    jq -r --arg m "$1" '{token: .PUSHOVER_TOKEN, user: .PUSHOVER_USER, title: "market-signals", message: $m}
      | to_entries | map("\(.key)=\(.value | @uri)") | join("&")' |
    curl -fsS -m 5 -d @- https://api.pushover.net/1/messages.json >/dev/null || echo "warning: the Pushover push failed" >&2
}

# The state file holds "<failing since, epoch seconds> <alert sent, 0 or 1>"; a passing run removes it.
# A missing, empty or malformed state file counts as a failure that starts now. Every failing run rewrites the
# file, so a file older than 15 minutes means runs were missed: the failure restarts now and keeps its alert flag.
track() { # name failed(0|1) grace-seconds failure-message recovery-message
  local f="$STATE/$1" since="" alerted=""
  if [ -f "$f" ]; then read -r since alerted <"$f" || true; fi
  # a leading zero would make bash arithmetic read the value as octal and abort the run, and more than 12 digits
  # would overflow the comparison and the arithmetic below
  [[ "$since" =~ ^[1-9][0-9]{0,11}$ && "$alerted" =~ ^[01]$ ]] || { since="$(now)"; alerted=0; }
  if [ -f "$f" ] && [ -n "$(find "$f" -mmin +15)" ]; then since="$(now)"; fi
  # a since in the future (the clock moved back) would hold the alert back until the clock passes it
  if [ "$since" -gt "$(now)" ]; then since="$(now)"; fi
  if [ "$2" = 0 ]; then
    if [ "$alerted" = 1 ]; then notify "$5"; fi
    command rm -f "$f"
    return 0
  fi
  if [ "$alerted" = 0 ] && [ $(($(now) - since)) -ge "$3" ]; then notify "$4"; alerted=1; fi
  echo "$since $alerted" >"$f.tmp"
  command mv -f "$f.tmp" "$f"
}

backup() { # health-failed(0|1) health-body
  local root age old=0
  root="$(jq -r '.backupDir // empty' "$SETTINGS" 2>/dev/null || true)"
  if [ -z "$root" ] || [ ! -d "$root" ]; then
    old=1
  else
    [ "$1" = 0 ] || return 0
    age="$(jq -r '.backup.ageSeconds' <<<"$2" 2>/dev/null)" || age=""
    if [[ ! "$age" =~ ^(0|[1-9][0-9]{0,11})$ ]]; then
      track backup-age 1 0 "The age of the newest backup is not known, because the health answer of the platform API does not hold it. Look into the folder backupDir. After a change of backupDir, run MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up again." ""
      return 0
    fi
    track backup-age 0 0 "" "The age of the newest backup is known again."
    if [ "$age" -gt "$BACKUP_MAX_S" ]; then old=1; fi
  fi
  track backup "$old" 0 "No backup newer than 26 hours in backupDir, or backupDir is unset or missing. After a change of backupDir, run MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up again." "Backups are current again."
}

# A condition name becomes a state file name, so only [a-z_]{1,40} is accepted. The launchd job runs /bin/bash 3.2:
# no mapfile and no associative arrays, so the active set is a newline string.
pipeline() { # health-body
  local lines name detail f active=""
  # an empty list is a valid answer that clears every condition; anything that is not an array changes nothing
  lines="$(jq -r '.degraded | if type == "array" then .[] | "\(.name // "")\u001f\(.detail)" else error("no degraded array") end' <<<"$1" 2>/dev/null)" || return 0
  # fd 3, so notify's osascript and curl cannot read the remaining lines from stdin; the unit separator is not IFS
  # whitespace, so an empty name stays an empty field
  while IFS=$'\037' read -r name detail <&3; do
    [[ "$name" =~ ^[a-z_]{1,40}$ ]] || continue
    active="$active$name"$'\n'
    track "cond-$name" 1 "$HEALTH_GRACE_S" "Pipeline degraded: $name ($detail)" "Pipeline recovered: $name"
  done 3<<<"$lines"
  for f in "$STATE"/cond-*; do
    name="${f##*/cond-}"
    [[ "$name" =~ ^[a-z_]{1,40}$ ]] || continue # skips *.tmp files and the unmatched glob
    if ! grep -qxF -- "$name" <<<"$active"; then track "cond-$name" 0 0 "" "Pipeline recovered: $name"; fi
  done
}

run() {
  local h=0 body
  mkdir -p "$STATE"
  body="$(curl -fsS -m 5 "$HEALTH_URL" 2>/dev/null)" || h=1
  backup "$h" "$body"
  track health "$h" "$HEALTH_GRACE_S" "The platform API health check has failed for 10 minutes." "The platform API health check passes again."
  if [ "$h" = 0 ]; then pipeline "$body"; fi
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then run; fi
