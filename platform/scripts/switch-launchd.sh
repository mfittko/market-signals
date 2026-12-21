#!/usr/bin/env bash
# Install the live Market Signals setup under launchd: the engine from this checkout, and the console stack
# (control plane, worker, web) as three KeepAlive jobs, plus a daily backup job, a daily log rotation job and a five-minute watchdog job. Also retires the old five-minute watcher, which duplicates
# the server's own watcher cycle. Every step is idempotent: run `up` again after a pull to rebuild and reload.
#
#   scripts/switch-launchd.sh status     show what launchd runs and from where (read-only)
#   MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up   install or update the live setup; main checkout only (asks first; -y skips the question)
#   scripts/switch-launchd.sh rollback [--with-watcher]   remove the console jobs, the daily jobs, the watchdog job and consoleUrl, restore the original server plist and the main checkout;
#                                        the old five-minute watcher stays off unless you add --with-watcher
#
# The engine reads and writes data/ (settings, candles, portfolio) in the main checkout, so no state is copied or lost.
# Original plists are kept in ~/Library/LaunchAgents/.ms-backup.
#
# `up` repoints the live KeepAlive server, which the spike itself must never do. It refuses to run
# unless MS_ALLOW_LIVE_SWITCH=1 is set, so only an explicit operator decision can move the live engine.
#
# Both commands read jobOwner.alerts from platform/.dev/ms.db in the main checkout before they change anything. While
# Go owns alerts, `up` deploys the api, the worker and the console, updates the engine plist and leaves the engine
# stopped, and `rollback` refuses until docs/job-owners.md#alert-rollback sets the flag to node. A store that exists
# and cannot be read stops both commands.
set -euo pipefail

WT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"                  # worktree root, physical like MAIN
. "$(dirname "${BASH_SOURCE[0]}")/main-root.sh"
MAIN="$(main_root "$WT")"  # main checkout
LA="$HOME/Library/LaunchAgents"
BK="$LA/.ms-backup"
UID_="$(id -u)"
SRV=com.market-signals.signal-server
WATCH=com.market-signals.supertrend
API=http://127.0.0.1:8787
PLAT="$WT/platform"
PORT="${MS_CONSOLE_PORT:-3737}"          # the console; 3000 stays free for other projects
PLAT_JOBS="api worker web"
SETTINGS="$MAIN/data/settings.json"
RECOVERY="run: $0 rollback"              # up replaces it while Go owns alerts, because rollback then refuses

die() { echo "error: $*" >&2; exit 1; }
loaded() { launchctl print "gui/$UID_/$1" >/dev/null 2>&1; }
equity() { curl -fsS -m 8 "$API/api/portfolio" | jq -c '.portfolio | {equity, cash, trades: (.trades | length), positions: (.positions | length)}'; }
workdir() { /usr/libexec/PlistBuddy -c 'Print :WorkingDirectory' "$LA/$SRV.plist" 2>/dev/null || echo "?"; }

# bootout returns before the job is gone, and a bootstrap right after can then fail.
# unload waits for the job to disappear; load retries a few times.
unload() {
  loaded "$1" || return 0
  launchctl bootout "gui/$UID_/$1" || true
  local n=0
  while loaded "$1"; do
    n=$((n + 1)); [ "$n" -gt 20 ] && die "$1 did not unload; run: launchctl bootout gui/$UID_/$1"
    sleep 0.5
  done
}
load() {
  local n=0
  until launchctl bootstrap "gui/$UID_" "$LA/$1.plist" 2>/dev/null; do
    n=$((n + 1)); [ "$n" -ge 5 ] && die "$1 did not load; $RECOVERY"
    sleep 1
  done
}

wait_health() {
  for _ in $(seq 1 30); do curl -fsS -m 3 "$API/api/health" >/dev/null 2>&1 && return 0; sleep 1; done
  return 1
}

# alert_owner prints go only when the stored JSON value decodes to "go"; no row, "node" and a missing store mean node,
# as in the api. It reads the live store in the main checkout, so a run from a worktree sees the live owner.
# -init /dev/null and the output flags keep an owner sqlite3 rc file from changing the answer. A value that is not
# JSON fails the query. -readonly keeps sqlite3 from creating a file behind a dangling link, which then fails too.
alert_owner() {
  local db="$MAIN/platform/.dev/ms.db" v
  [ -e "$db" ] || [ -L "$db" ] || { echo node; return 0; }
  v="$(sqlite3 -init /dev/null -batch -noheader -list -readonly "$db" "SELECT json_extract(value, '\$') FROM settings WHERE key = 'jobOwner.alerts'")" || {
    echo "error: could not read jobOwner.alerts from $db; repair the store or the sqlite3 install, then run the command again" >&2
    return 1
  }
  if [ "$v" = go ]; then echo go; else echo node; fi
}

# reload_engine owner: while Go owns alerts the engine stays stopped, because it would be a second alert sender.
reload_engine() {
  [ "$1" = go ] && return 0
  # a changed plist only takes effect after a full unload and load; kickstart alone would keep the old directory
  unload "$SRV"
  load "$SRV"
  wait_health || die "engine did not answer within 30 seconds; run: $0 rollback"
}

# --- console stack: three KeepAlive jobs that run `dev.sh run <name>` ---
plabel() { echo "com.market-signals.platform-$1"; }
# backupDir is any absolute path the owner chose; a raw & or < in it would make the plist invalid XML
xml_escape() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }

write_plist() { # name
  cat >"$LA/$(plabel "$1").plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$(plabel "$1")</string>
	<key>ProgramArguments</key>
	<array>
		<string>/bin/bash</string>
		<string>$PLAT/scripts/dev.sh</string>
		<string>run</string>
		<string>$1</string>
	</array>
	<key>WorkingDirectory</key>
	<string>$PLAT</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
		<key>MS_CONSOLE_PORT</key>
		<string>$PORT</string>
		<key>MS_BACKUP_DIR</key>
		<string>$(xml_escape "${BACKUP_DIR:-}")</string>
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>StandardOutPath</key>
	<string>$PLAT/.dev/$1.launchd.log</string>
	<key>StandardErrorPath</key>
	<string>$PLAT/.dev/$1.launchd.log</string>
</dict>
</plist>
PLIST
}

# The daily jobs run once per day at a fixed local time and are not kept alive:
# `backup.sh scheduled` at 03:30 and `rotate-logs.sh` at 04:00. The watchdog job runs `watchdog.sh` every 300 seconds.
TIMED_JOBS="backup rotate-logs watchdog"
at_time() { printf '<key>StartCalendarInterval</key>\n\t<dict>\n\t\t<key>Hour</key>\n\t\t<integer>%s</integer>\n\t\t<key>Minute</key>\n\t\t<integer>%s</integer>\n\t</dict>' "$1" "$2"; }
write_backup_plist() { write_timed_plist backup "$(at_time 3 30)" scheduled; }
write_rotate_plist() { write_timed_plist rotate-logs "$(at_time 4 0)"; }
write_watchdog_plist() { write_timed_plist watchdog '<key>StartInterval</key>
	<integer>300</integer>'; }
write_timed_plist() { # name schedule-xml [arg]
  cat >"$LA/$(plabel "$1").plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$(plabel "$1")</string>
	<key>ProgramArguments</key>
	<array>
		<string>/bin/bash</string>
		<string>$PLAT/scripts/$1.sh</string>
		${3:+<string>$3</string>}
	</array>
	<key>WorkingDirectory</key>
	<string>$PLAT</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
	</dict>
	$2
	<key>StandardOutPath</key>
	<string>$PLAT/.dev/$1.launchd.log</string>
	<key>StandardErrorPath</key>
	<string>$PLAT/.dev/$1.launchd.log</string>
</dict>
</plist>
PLIST
}

console_health() { curl -fsS -m 3 "http://127.0.0.1:$PORT/api/v1/health" >/dev/null 2>&1; }

# Alert links open the new console once settings.json carries consoleUrl. up sets it when it is unset or holds a
# http://127.0.0.1:<port> value an earlier up wrote, so a changed MS_CONSOLE_PORT moves it; any other value is kept.
edit_settings() { # jq filter args...
  local tmp; tmp="$(mktemp "$SETTINGS.XXXXXX")"
  jq "$@" "$SETTINGS" >"$tmp" || { rm -f "$tmp"; return 1; }
  command mv -f "$tmp" "$SETTINGS"
}

reload_jobs() { for j in $PLAT_JOBS; do unload "$(plabel "$j")"; write_plist "$j"; load "$(plabel "$j")"; done; }
served_commit() { curl -fsS -m 3 "http://127.0.0.1:$PORT/api/v1/health" 2>/dev/null | jq -r '.build.commit // empty' 2>/dev/null || true; }

# The previous build stays in .dev/bin.prev and web/.next.prev. restore_build puts it back, reloads the jobs and exits 1.
restore_build() { # reason
  trap - EXIT # a second failure inside reload_jobs must not restore again
  trap '' INT TERM # a second Ctrl-C must not stop the restore between the delete and the copy
  echo "error: $1; restoring the previous build" >&2
  local d
  for d in "$PLAT/.dev/bin" "$PLAT/web/.next"; do
    [ -d "$d.prev" ] && { command rm -rf "$d"; command cp -Rp "$d.prev" "$d"; }
  done
  reload_jobs
  exit 1
}

install_console() {
  command -v pnpm >/dev/null || die "pnpm is required"
  command -v go >/dev/null || die "go is required"
  local bin="$PLAT/.dev/bin" next="$PLAT/web/.next" want served=""
  mkdir -p "$bin"
  # a development stack in this checkout writes the same .next build folder
  "$PLAT/scripts/dev.sh" down
  command rm -rf "$bin.prev" "$next.prev" "$bin.stage"
  command cp -Rp "$bin" "$bin.prev"
  [ -d "$next" ] && command cp -Rp "$next" "$next.prev"
  want="$(git -C "$WT" rev-parse HEAD)"
  # next build writes into the live .next, so from here any exit before the commit check puts the previous build back
  trap 'restore_build "the deploy stopped before the new build was verified"' EXIT INT TERM
  # the Go binaries build into a staging folder, so a failed build leaves .dev/bin untouched
  (cd "$PLAT" && go build -o "$bin.stage/" ./cmd/api ./cmd/worker) || restore_build "the Go build failed"
  [ -d "$PLAT/web/node_modules" ] || (cd "$PLAT/web" && pnpm install --silent)
  (cd "$PLAT/web" && pnpm exec next build) || restore_build "the console build failed"
  command mv -f "$bin.stage"/* "$bin/"
  command rm -rf "$bin.stage"
  reload_jobs
  for j in $TIMED_JOBS; do unload "$(plabel "$j")"; done
  write_backup_plist; write_rotate_plist; write_watchdog_plist
  for j in $TIMED_JOBS; do load "$(plabel "$j")"; done
  for _ in $(seq 1 60); do served="$(served_commit)"; [ -n "$served" ] && break; sleep 1; done
  [ -n "$served" ] || restore_build "the console did not answer on port $PORT (see $PLAT/.dev/web.launchd.log)"
  [ "$served" = "$want" ] || restore_build "the console serves commit $served, but the build is $want"
  trap - EXIT INT TERM
}

remove_console() {
  for j in $PLAT_JOBS $TIMED_JOBS; do unload "$(plabel "$j")"; rm -f "$LA/$(plabel "$j").plist"; done
}

status() {
  for j in $PLAT_JOBS $TIMED_JOBS; do loaded "$(plabel "$j")" && echo "loaded:         $(plabel "$j")" || echo "not loaded:     $(plabel "$j")"; done
  console_health && echo "console:        answering on http://127.0.0.1:$PORT" || echo "console:        not answering on port $PORT"
  echo "worktree:       $WT ($(git -C "$WT" branch --show-current))"
  echo "main checkout:  $MAIN"
  echo "server plist:   working directory $(workdir)"
  for j in "$SRV" "$WATCH"; do loaded "$j" && echo "loaded:         $j" || echo "not loaded:     $j"; done
  if [ "$WT" = "$MAIN" ]; then echo "data:           $MAIN/data (main checkout, no link needed)"
  elif [ -L "$WT/data" ]; then echo "worktree data:  symlink to $(readlink "$WT/data")"
  else echo "worktree data:  not linked"; fi
  curl -fsS -m 3 "$API/api/health" >/dev/null 2>&1 && echo "engine:         answering on $API" || echo "engine:         not answering"
}

up() {
  [ "${MS_ALLOW_LIVE_SWITCH:-}" = 1 ] || die "up repoints the live server; set MS_ALLOW_LIVE_SWITCH=1 to confirm this is an operator decision"
  # the launchd jobs run dev.sh run, which refuses outside the main checkout; refuse here before anything changes
  [ "$WT" = "$MAIN" ] || die "up runs only in the main checkout $MAIN"
  command -v jq >/dev/null || die "jq is required"
  [ -f "$LA/$SRV.plist" ] || [ -f "$BK/$SRV.plist" ] || die "no $SRV plist found"
  [ -f "$WT/scripts/signal-server.mjs" ] || die "worktree has no engine scripts"
  local owner; owner="$(alert_owner)" || exit 1
  if [ "$owner" = go ]; then RECOVERY="fix the cause, then run up again"; fi
  status; echo
  echo "This will:"
  echo "  1. back up the two plists to $BK (only when no backup exists)"
  echo "  2. keep $MAIN/data as it is (this is the main checkout)"
  if [ "$owner" = go ]; then
    echo "  3. point the $SRV plist at $WT and not reload the job, because Go owns alerts"
  else
    echo "  3. point $SRV at $WT and reload it"
  fi
  echo "  4. stop and disable $WATCH (the old five-minute watcher)"
  echo "  5. set consoleUrl in $SETTINGS to http://127.0.0.1:$PORT when it is unset or a http://127.0.0.1 loopback URL,"
  echo "     so alerts open the new console; any other owner-set value is kept"
  echo "  6. build the console stack and run it as three launchd jobs on port $PORT (replaces the dev.sh processes);"
  echo "     a failed build, a console that does not answer on port $PORT within 60 seconds, a console that serves"
  echo "     another commit than HEAD, or a deploy that stops before that check restores the previous build"
  echo "  7. install the daily backup job (03:30, backup.sh scheduled into backupDir from $SETTINGS), log rotation (04:00) and the watchdog (every 5 minutes)"
  if [ "${1:-}" != "-y" ]; then read -r -p "Continue? [y/N] " a; [ "$a" = y ] || die "cancelled"; fi

  before="$(equity || echo unavailable)"
  mkdir -p "$BK"
  for p in "$SRV" "$WATCH"; do [ -f "$BK/$p.plist" ] || { [ -f "$LA/$p.plist" ] && command cp -f "$LA/$p.plist" "$BK/$p.plist"; }; done

  /usr/libexec/PlistBuddy -c "Set :WorkingDirectory $WT" "$LA/$SRV.plist"
  # A LaunchAgent starts with PATH=/usr/bin:/bin:/usr/sbin:/sbin, which has no node. The news tools and any script
  # with an env-node shebang then fail with "env: node: No such file or directory". Give the engine the Homebrew paths.
  ENGINE_PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables dict" "$LA/$SRV.plist" 2>/dev/null || true
  /usr/libexec/PlistBuddy -c "Set :EnvironmentVariables:PATH $ENGINE_PATH" "$LA/$SRV.plist" 2>/dev/null \
    || /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables:PATH string $ENGINE_PATH" "$LA/$SRV.plist"
  plutil -lint "$LA/$SRV.plist" >/dev/null || die "plist is invalid; $RECOVERY"

  if loaded "$WATCH"; then launchctl bootout "gui/$UID_/$WATCH"; fi
  [ -f "$LA/$WATCH.plist" ] && command mv "$LA/$WATCH.plist" "$BK/$WATCH.plist.disabled"

  edit_settings --arg u "http://127.0.0.1:$PORT" '.consoleUrl |= (if ((. // "") | tostring | test("^\\s*$|^http://127\\.0\\.0\\.1:[0-9]+/?$")) then $u else . end)' || die "could not edit $SETTINGS"

  reload_engine "$owner"
  BACKUP_DIR="$(jq -r '.backupDir // empty' "$SETTINGS")" # the api reports the newest backup in its health
  [ -n "$BACKUP_DIR" ] || echo "warning: backupDir is not set in $SETTINGS; the daily backup job will fail until it is, and health reports it only after you run up again" >&2
  install_console
  after="$(equity || echo unavailable)"
  echo; echo "portfolio before: $before"; echo "portfolio after:  $after"
  if [ "$before" = unavailable ] || [ "$after" = unavailable ]; then echo "portfolio not compared: the engine gave no reading"
  elif [ "$before" = "$after" ]; then echo "portfolio unchanged: ok"
  else echo "note: figures differ. A trade or a price move can explain a small change; compare before deciding."; fi
  echo; status
}

# The old five-minute watcher is restored only with --with-watcher: the server already
# watches every pair, and two cycle owners send duplicate alerts.
rollback() {
  local owner; owner="$(alert_owner)" || exit 1
  # the engine start below skips the bar wait of the alert rollback, so Node could send a fresh Go flip again
  [ "$owner" = node ] || die "Go owns alerts (jobOwner.alerts is go in $MAIN/platform/.dev/ms.db); follow docs/job-owners.md#alert-rollback, which sets the flag to node, then run rollback again; nothing changed"
  [ -f "$BK/$SRV.plist" ] || die "no backup at $BK"
  remove_console
  edit_settings 'del(.consoleUrl)' || echo "warning: could not clear consoleUrl from settings; continuing rollback" >&2
  unload "$SRV"
  command cp -f "$BK/$SRV.plist" "$LA/$SRV.plist"
  load "$SRV"
  if [ "${2:-}" = "--with-watcher" ] && [ -f "$BK/$WATCH.plist" ] && ! loaded "$WATCH"; then
    command cp -f "$BK/$WATCH.plist" "$LA/$WATCH.plist"
    load "$WATCH"
  fi
  wait_health || die "engine did not answer within 30 seconds"
  echo "rolled back."; status
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
case "${1:-status}" in
  status) status ;;
  up) up "${2:-}" ;;
  rollback) rollback "$@" ;;
  *) die "usage: $0 status|up [-y]|rollback [--with-watcher]  (up needs MS_ALLOW_LIVE_SWITCH=1)" ;;
esac
fi
