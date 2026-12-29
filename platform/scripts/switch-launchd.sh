#!/usr/bin/env bash
# Install the live Market Signals setup under launchd: the console stack (control plane, worker, web) as three
# KeepAlive jobs, plus a daily backup job, a daily log rotation job and a five-minute watchdog job.
# Every step is idempotent: run `up` again after a pull to rebuild and reload.
#
#   scripts/switch-launchd.sh status     show what launchd runs and from where (read-only)
#   MS_ALLOW_LIVE_SWITCH=1 scripts/switch-launchd.sh up   install or update the live setup; main checkout only (asks first; -y skips the question)
#
# `up` writes nothing to data/settings.json and reads only backupDir from it. A missing file, or one
# that holds no JSON object, stops `up` before any change. `up` changes the live stack, so it refuses to run unless
# MS_ALLOW_LIVE_SWITCH=1 is set.
#
# The Node engine and the old five-minute watcher are retired. `up` never touches their jobs or plists. `status` lists
# each of the two while its job is loaded or its plist exists. docs/launch-agents.md says how the owner removes them.
set -euo pipefail

WT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"                  # worktree root, physical like MAIN
. "$(dirname "${BASH_SOURCE[0]}")/main-root.sh"
MAIN="$(main_root "$WT")"  # main checkout
LA="$HOME/Library/LaunchAgents"
UID_="$(id -u)"
OLD_JOBS="com.market-signals.signal-server com.market-signals.supertrend"
PLAT="$WT/platform"
PORT="${MS_CONSOLE_PORT:-3737}"          # the console; 3000 stays free for other projects
PLAT_JOBS="api worker web"
SETTINGS="$MAIN/data/settings.json"

die() { echo "error: $*" >&2; exit 1; }
loaded() { launchctl print "gui/$UID_/$1" >/dev/null 2>&1; }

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
  local n=0 err
  until err="$(launchctl bootstrap "gui/$UID_" "$LA/$1.plist" 2>&1)"; do
    n=$((n + 1)); [ "$n" -ge 5 ] && die "$1 did not load; fix the cause, then run up again (launchctl: $err)"
    sleep 1
  done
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

reload_jobs() { for j in $PLAT_JOBS; do unload "$(plabel "$j")"; write_plist "$j"; load "$(plabel "$j")"; done; }
served_commit() { curl -fsS -m 3 "http://127.0.0.1:$PORT/api/v1/health" 2>/dev/null | jq -r '.build.commit // empty' 2>/dev/null || true; }

# The previous build stays in .dev/bin.prev and web/.next.prev. restore_build puts it back, reloads the jobs and exits 1.
restore_build() { # reason
  trap - EXIT # a second failure inside reload_jobs must not restore again
  trap '' INT TERM # a second Ctrl-C must not stop the restore between the delete and the copy
  echo "error: $1; restoring the previous build" >&2
  # printed before the restore, so it also stands when the restore itself fails
  echo "On a first install, or when this restore fails, api, worker or web can be stopped. Fix the cause, then run: MS_ALLOW_LIVE_SWITCH=1 $WT/platform/scripts/switch-launchd.sh up" >&2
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

status() {
  for j in $PLAT_JOBS $TIMED_JOBS; do loaded "$(plabel "$j")" && echo "loaded:         $(plabel "$j")" || echo "not loaded:     $(plabel "$j")"; done
  console_health && echo "console:        answering on http://127.0.0.1:$PORT" || echo "console:        not answering on port $PORT"
  echo "worktree:       $WT ($(git -C "$WT" branch --show-current))"
  echo "main checkout:  $MAIN"
  for j in $OLD_JOBS; do # -L also finds a dangling symlink
    if loaded "$j"; then echo "loaded:         $j (retired)"
    elif [ -f "$LA/$j.plist" ] || [ -L "$LA/$j.plist" ]; then echo "not loaded:     $j (retired, plist installed)"; fi
  done
  if [ "$WT" = "$MAIN" ]; then echo "data:           $MAIN/data (main checkout, no link needed)"
  elif [ -L "$WT/data" ]; then echo "worktree data:  symlink to $(readlink "$WT/data")"
  else echo "worktree data:  not linked"; fi
}

up() {
  [ "${MS_ALLOW_LIVE_SWITCH:-}" = 1 ] || die "up changes the live stack; set MS_ALLOW_LIVE_SWITCH=1 to confirm this is an operator decision"
  # the launchd jobs run dev.sh run, which refuses outside the main checkout; refuse here before anything changes
  [ "$WT" = "$MAIN" ] || die "up runs only in the main checkout $MAIN"
  command -v jq >/dev/null || die "jq is required"
  # the api reports the newest backup in its health
  # -e also fails on an empty or blank file, which gives jq no value at all
  BACKUP_DIR="$(jq -er 'if type == "object" then .backupDir // "" else error("not a JSON object") end' "$SETTINGS")" || die "could not read a JSON object from $SETTINGS; nothing changed"
  status; echo
  echo "This will:"
  echo "  1. build the console stack and run it as three launchd jobs on port $PORT (replaces the dev.sh processes);"
  echo "     a failed build, a console that does not answer on port $PORT within 60 seconds, a console that serves"
  echo "     another commit than HEAD, or a deploy that stops before that check restores the previous build"
  echo "  2. install the daily backup job (03:30, backup.sh scheduled into backupDir from $SETTINGS), log rotation (04:00) and the watchdog (every 5 minutes)"
  if [ "${1:-}" != "-y" ]; then read -r -p "Continue? [y/N] " a; [ "$a" = y ] || die "cancelled"; fi

  [ -n "$BACKUP_DIR" ] || echo "warning: backupDir is not set in $SETTINGS; the daily backup job will fail until it is, and health reports it only after you run up again" >&2
  mkdir -p "$LA" # a new macOS account has no LaunchAgents folder
  install_console
  echo; status
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
case "${1:-status}" in
  status) status ;;
  up) up "${2:-}" ;;
  *) die "usage: $0 status|up [-y]  (up needs MS_ALLOW_LIVE_SWITCH=1)" ;;
esac
fi
