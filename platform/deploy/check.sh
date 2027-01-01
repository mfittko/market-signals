#!/usr/bin/env bash
# Starts a copy from a built image on an empty volume, checks it and removes it.
#   platform/deploy/check.sh <image>
# The image must be a build of the commit that is checked out here. The script needs docker, git and jq.
# It builds nothing and needs no secret. The copy has only a loopback address, so no provider is called.
set -euo pipefail

image="${1:?usage: $0 <image>}"
COMMIT="$(git -C "$(dirname "$0")" rev-parse HEAD)"
run="ms758-check-$$-$RANDOM"
names=(no-login empty-login news no-db empty-db no-folder api api-2 api-3 api-4 api-5 api-6 api-7 api-8 api-new worker console
  heartbeat no-address backup backup-2 backup-3 backup-4 backup-killed touch
  restore-new restore-busy restore-unmarked restore-unmarked-2 restore-again restore-killed restore-killed-2 restore-last
  recovery recovery-no-db recovery-busy recovery-killed recovery-new-busy recovery-new-failed)
api=http://127.0.0.1:8080 console=http://127.0.0.1:3000

password="check-only-password-$RANDOM"
MS_LOGIN="check:$password"
MS_WORKER_TOKEN="check-only-worker-$RANDOM"
MS_INGEST_TOKEN="check-only-ingest-$RANDOM"
MS_OPERATOR_TOKEN="check-only-operator-$RANDOM"
export COMMIT MS_LOGIN MS_WORKER_TOKEN MS_INGEST_TOKEN MS_OPERATOR_TOKEN
unset MS_PULLBACK_START # only the api that sets it below may record the forward test

cleanup() {
  local code=$? n
  trap - EXIT
  trap '' INT TERM # a second Ctrl-C must not end the cleanup
  for n in "${names[@]}"; do
    docker container inspect "$run-$n" >/dev/null 2>&1 || continue
    [ "$code" = 0 ] || { echo "--- log of $n"; docker logs --tail 20 "$run-$n"; } >&2 || true
    docker rm -f "$run-$n" >/dev/null || true
  done
  for n in db db-new backup; do
    if docker volume inspect "$run-$n" >/dev/null 2>&1; then docker volume rm "$run-$n" >/dev/null || true; fi
  done
  exit "$code"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

die() { echo "FAIL $*" >&2; exit 1; }
start() { docker run -d --pull never --name "$run-$1" "${@:2}" >/dev/null || die "$1 did not start"; }
# start_api <container> [volume of the database]: docker passes MS_PULLBACK_START only when it is set
start_api() {
  start "$1" --network none -v "$run-${2:-db}:/app/platform/.dev" -v "$run-backup:/backup:ro" \
    -e MS_PULLBACK_START -e MS_LOGIN -e MS_WORKER_TOKEN -e MS_INGEST_TOKEN -e MS_OPERATOR_TOKEN "$image" api
}
start_recovery() { start "$1" --network none -v "$run-db:/app/platform/.dev" "$image" recovery-code check; }
start_backup() { start "$1" --network none -v "$run-db:/app/platform/.dev" -v "$run-backup:/backup" "$image" backup; }
# start_restore <container> <backup folder> [volume of the database]: SQLite needs write access to check the copy
start_restore() {
  start "$1" --network none -v "$run-${3:-db}:/app/platform/.dev" -v "$run-backup:/backup" "$image" restore "$2"
}
# start_paused <container> <tool> <body> <argument of the image>...: starts a process that finds <body> as its <tool>.
# The body creates /tmp/paused in the middle of the work and then waits, so the process can be ended at that point.
start_paused() {
  start "$1" --network none -v "$run-db:/app/platform/.dev" -v "$run-backup:/backup" -e TOOL="$2" -e BODY="$3" \
    --entrypoint sh "$image" -c 'mkdir /tmp/bin && printf "#!/bin/sh\n%s\n" "$BODY" >"/tmp/bin/$TOOL" &&
      chmod +x "/tmp/bin/$TOOL" && PATH="/tmp/bin:$PATH" exec /app/platform/deploy/entry.sh "$@"' sh "${@:4}"
  within 30 "$1 did not reach the pause" docker exec "$run-$1" test -f /tmp/paused
}

# within <seconds> <message> <command>: repeats the command until it succeeds
within() {
  local end=$((SECONDS + $1)) message="$2"
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$end" ] || die "$message"
    sleep 0.3
  done
}

# http <container> <method> <url> [body]: prints {status, cookie, body}. It sends COOKIE and TOKEN when they are set.
http() {
  docker exec -e BODY="${4:-}" -e COOKIE -e TOKEN "$run-$1" node -e '
    const [method, url] = process.argv.slice(1), { BODY, COOKIE, TOKEN } = process.env;
    const headers = { ...(COOKIE && { cookie: COOKIE }), ...(TOKEN && { authorization: `Bearer ${TOKEN}` }) };
    fetch(url, { method, headers, body: BODY || undefined, signal: AbortSignal.timeout(10_000) }).then(async (r) => {
      const text = await r.text();
      let body = text;
      try { body = JSON.parse(text); } catch {}
      console.log(JSON.stringify({ status: r.status, cookie: r.headers.get("set-cookie")?.split(";")[0], body }));
    }).catch((e) => { console.error(e.cause ?? e); process.exitCode = 1; });' "$2" "$3"
}

# expect <what> <jq filter> <answer of http>
expect() {
  jq -e "$2" <<<"$3" >/dev/null || die "$1: $(head -c 600 <<<"$3")"
  echo "ok   $1"
}

# set_up <container> <url> <recovery code>: sets up an authenticator and keeps the cookie of this login in COOKIE
set_up() {
  local body answer first
  [[ "$3" =~ ^[A-Z2-7]{16}$ ]] || die "the command printed no recovery code for $1"
  body="{\"user\":\"check\",\"password\":\"$password\",\"code\":\"$3\"}"
  answer="$(http "$1" POST "$2/api/v1/session" "$body")"
  expect "the recovery code opens the setup: $1" '.status == 200 and .cookie == null and .body.setup.secret != null' "$answer"
  first="$(docker exec "$run-$1" node -e '
    const bits = [...process.argv[1]].map((c) => "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".indexOf(c).toString(2).padStart(5, "0")).join("");
    const step = Buffer.alloc(8);
    step.writeBigInt64BE(BigInt(Math.floor(Date.now() / 30_000)));
    const key = Buffer.from(bits.match(/.{8}/g).map((b) => parseInt(b, 2)));
    const mac = require("crypto").createHmac("sha1", key).update(step).digest();
    console.log(String((mac.readUInt32BE(mac[19] & 15) & 0x7fffffff) % 1e6).padStart(6, "0"));' \
    "$(jq -r .body.setup.secret <<<"$answer")")"
  answer="$(http "$1" POST "$2/api/v1/session" "$(jq -c --arg code "$first" '.newCode = $code' <<<"$body")")"
  expect "the first code completes the setup: $1" '.status == 200 and .cookie != null' "$answer"
  COOKIE="$(jq -r .cookie <<<"$answer")"
  export COOKIE
}

answers() { http "$1" GET "$2" 2>/dev/null | jq -e '.status == 200' >/dev/null; }
exited() { [ "$(docker inspect -f '{{.State.Status}}' "$run-$1")" = exited ]; }
exit_code() { docker inspect -f '{{.State.ExitCode}}' "$run-$1"; }

# ended <container> <exit code> <text of its log>: for a container that ran once, because docker keeps the log of each run
ended() {
  within 30 "$1 did not end" exited "$1"
  [ "$(exit_code "$1")" = "$2" ] || die "$1 ended with $(exit_code "$1") instead of $2"
  docker logs "$run-$1" 2>&1 | grep -F -- "$3" >/dev/null || die "the log of $1 does not say: $3"
}

# save_cap <container> <url> <value>: saves one setting, which shows later which data a copy holds
save_cap() {
  local revision
  revision="$(http "$1" GET "$2/api/v1/settings" | jq .body.revision)"
  expect "the copy saves the setting $3" '.status == 200' \
    "$(http "$1" PATCH "$2/api/v1/settings" "{\"llmDailyCapUsd\":$3,\"baseRevision\":$revision}")"
}
# finds_cap <what> <container> <value>
finds_cap() { expect "$1" ".body.settings.llmDailyCapUsd == $3" "$(http "$2" GET "$api/api/v1/settings")"; }

# put_files <container> <text>: writes the notes and the journal
put_files() {
  docker exec "$run-$1" sh -c 'cd /app/data && echo "notes $1" >notes.md && echo "journal $1" >pb1.jsonl' sh "$2" ||
    die "$1 could not write the notes and the journal"
}
# finds_files <what> <container> <text>: reads the path of the alert filter, then the path of the journal on the volume
finds_files() {
  local got
  got="$(docker exec "$run-$2" cat /app/data/notes.md /app/platform/.dev/data/pb1.jsonl)" || die "$1: a file is missing"
  [ "$got" = "notes $3"$'\n'"journal $3" ] || die "$1: $got"
  echo "ok   $1"
}

# backup_folder <container>: prints the folder of its finished copy and fails while there is none
backup_folder() { docker logs "$run-$1" 2>&1 | sed -n 's/^backup written to \([^ ]*\) .*/\1/p' | grep .; }
backup_done() { backup_folder "$1" >/dev/null; }
# old_files <container>: prints the folders that a restore left beside the database
old_files() { docker exec "$run-$1" find /app/platform/.dev -name '.pre-restore-*'; }

# heartbeat_says <pattern>: looks for a reason in the log of the heartbeat
heartbeat_says() { docker logs "$run-heartbeat" 2>&1 | grep -E "no call: ($1)" >/dev/null; }

worker_online() {
  http console GET "$console/api/v1/health" 2>/dev/null |
    jq -e '.body.stats.workers | any(.id == "worker-1" and .online)' >/dev/null
}

# hold_stream <container> <url>: opens the event stream and keeps it open, as a browser does
hold_stream() {
  docker exec -d -e COOKIE "$run-$1" node -e '
    fetch(process.argv[1], { headers: { cookie: process.env.COOKIE } }).then(async (r) => {
      if (r.ok) require("fs").writeFileSync("/tmp/stream-open", "");
      for await (const _ of r.body);
    });' "$2/api/v1/stream"
  within 15 "the event stream of $1 did not open" docker exec "$run-$1" test -f /tmp/stream-open
}

# stop <container> [seconds]: docker kills the process after 30 or the given seconds, which gives the exit code 137
stop() {
  local took code TIMEFORMAT=%R
  took="$({ time docker stop -t "${2:-30}" "$run-$1" >/dev/null; } 2>&1)" || die "docker stop $1: $took"
  code="$(exit_code "$1")"
  case "$code" in 0 | 143) ;; *) die "$1 ended with $code after SIGTERM ($took s)" ;; esac
  echo "ok   $1 stopped in $took s"
}

# These containers share no volume with the copy, so they run beside it.
start no-db --network none "$image" backup
start recovery-no-db --network none "$image" recovery-code check
# a restore to an empty volume: first while it checks the backup, then after its copy failed
start recovery-new-busy --network none --entrypoint sh "$image" -c 'cd /app/platform/.dev && echo before >ms.db.restore &&
  exec 8<ms.db.restore && flock -n 8 && exec /app/platform/deploy/entry.sh recovery-code check'
start recovery-new-failed --network none --entrypoint sh "$image" -c 'cd /app/platform/.dev && echo before >ms.db.restore &&
  : >ms.db && exec /app/platform/deploy/entry.sh recovery-code check'
start empty-db --network none --entrypoint sh "$image" -c \
  ': >/app/platform/.dev/ms.db && exec /app/platform/deploy/entry.sh backup'
start no-login --network none -e MS_WORKER_TOKEN -e MS_INGEST_TOKEN "$image" api
start empty-login --network none -e MS_LOGIN= -e MS_WORKER_TOKEN -e MS_INGEST_TOKEN "$image" api
start no-address --network none "$image" heartbeat
start news --network none -e SENTINEL_NEWS_OFFLINE=1 --entrypoint sh "$image" -c '
  node --input-type=module -e "await import(\"./skills/fxempire-analysis/scripts/fxempire_articles.mjs\")" &&
    exec node skills/market-sentinel/scripts/sentinel_news.mjs --instrument WTICO/USD --json'

start_api api
within 60 "the api did not answer" answers api "$api/api/v1/health"
start worker --network "container:$run-api" -e MS_WORKER_TOKEN "$image" worker
start console --network "container:$run-api" "$image" console
# 127.0.0.2 answers only when the console listens on every address, which a service needs
within 60 "the console did not answer" answers console http://127.0.0.2:3000/

expect "the name and the password alone open nothing" '.status == 401 and .cookie == null and .body.code == "login_failed"' \
  "$(http console POST "$console/api/v1/session" "{\"user\":\"check\",\"password\":\"$password\"}")"
docker logs "$run-api" 2>&1 | grep -F "entry.sh recovery-code check" >/dev/null || die "the log of the api does not name the command"
set_up console "$console" "$(docker exec "$run-api" /app/platform/deploy/entry.sh recovery-code check)"
expect "the copy has its instruments" '.status == 200 and (.body.instruments | length) > 0' \
  "$(http console GET "$console/api/v1/desk")"
expect "the copy has its paper account" '.status == 200 and .body.portfolio != null' \
  "$(http console GET "$console/api/v1/portfolio")"
within 30 "the worker is not online" worker_online
echo "ok   the worker is online"
expect "health reports the commit without a change" '.body.build.commit == env.COMMIT and .body.build.dirty == false' \
  "$(http console GET "$console/api/v1/health")"
# the browser gets the commit of the console in these files; the Runs page compares it with the one of health
docker exec "$run-console" grep -rqF "$COMMIT" /app/platform/web/.next/static || die "the console does not hold the commit"
echo "ok   the console holds the same commit"

expect "the worker reads its model settings" '.status == 200 and .body.configured == false' \
  "$(TOKEN="$MS_WORKER_TOKEN" http worker GET "$api/api/v1/runtime/llm-config")"
for path in runtime %72untime; do # the encoded form passes the console, so the api must refuse it
  expect "the console does not serve /$path/llm-config" '.status == 404' \
    "$(TOKEN="$MS_WORKER_TOKEN" http console GET "$console/api/v1/$path/llm-config")"
  expect "the console does not serve /$path/claim" '.status == 404' \
    "$(TOKEN="$MS_WORKER_TOKEN" http console POST "$console/api/v1/$path/claim" '{"workerId":"check","runtimes":["mock"]}')"
done

expect "health knows no backup yet" '.body.backup.configured and .body.backup.ageSeconds == null' \
  "$(http console GET "$console/api/v1/health")"
# Nothing listens at the address. Without a network, the api can also list a condition, which the heartbeat reports first.
start heartbeat --network "container:$run-api" -e MS_HEARTBEAT_URL=http://127.0.0.1:3999/ "$image" heartbeat
within 15 "the heartbeat did not read the conditions of the api" heartbeat_says 'health lists|health shows no age of a backup'
echo "ok   the heartbeat reads health and makes no call without a backup"
save_cap console "$console" 5
put_files api 5
start_backup backup
start no-folder --network none -v "$run-db:/app/platform/.dev" --tmpfs /backup:mode=555 "$image" backup
within 30 "the backup did not finish" backup_done backup
folder="$(backup_folder backup)"
echo "ok   the backup of a running copy finished"
expect "health shows the age of the backup" '.body.backup.ageSeconds | . != null and . < 60' \
  "$(http console GET "$console/api/v1/health")"
start_restore restore-new "$folder" db-new
ended no-folder 1 "could not create the backup folder"
echo "ok   a backup that cannot write ends with an error"
for name in no-db empty-db; do
  ended "$name" 1 "there is nothing to back up; start the api"
  [ -z "$(docker diff "$run-$name" | grep -F /backup/ || true)" ] || die "$name left a backup folder"
  echo "ok   the backup counts no copy without a database: $name"
done
ended recovery-no-db 1 "start this version once, then create the recovery code again"
[ -z "$(docker diff "$run-recovery-no-db" | grep -F ms.db || true)" ] || die "the refused command created a file"
echo "ok   the recovery code needs a database and creates none"
ended recovery-new-busy 1 "a restore of this database is running"
ended recovery-new-failed 1 "run restore <folder> again"
echo "ok   the recovery code names the restore also on a new volume"

for name in no-login empty-login; do
  ended "$name" 1 "set MS_LOGIN=<name>:<password>"
  echo "ok   the api refuses to start: $name"
done
ended no-address 1 "set the key MS_HEARTBEAT_URL in the secret"
echo "ok   the heartbeat refuses to start without its address"
ended news 0 '"instrument": "WTICO/USD"'
echo "ok   the news tool runs"

start_api api-2
ended api-2 1 "is held by another stack: pid 1, address ms-api 0.0.0.0:8080"
echo "ok   a second api on the same volume refuses to start"

stop worker
hold_stream console "$console"
stop console
hold_stream api "$api"
stop api

docker start "$run-api-2" >/dev/null
within 60 "the second api did not start after the first one stopped" answers api-2 "$api/api/v1/health"
echo "ok   the second api starts after the first one stopped"
save_cap api-2 "$api" 7
docker kill "$run-api-2" >/dev/null
start_api api-3
within 60 "the api did not start after a crash" answers api-3 "$api/api/v1/health"
finds_cap "a new api finds the setting after a crash" api-3 7
expect "a new api finds the paper account after a crash" '.status == 200 and .body.portfolio != null' \
  "$(http api-3 GET "$api/api/v1/portfolio")"
finds_files "a new api container finds the notes and the journal" api-3 5

ended restore-new 0 "restored."
start recovery --network none -v "$run-db-new:/app/platform/.dev" --entrypoint sleep "$image" 900
code_new="$(docker exec "$run-recovery" /app/platform/deploy/entry.sh recovery-code check)" ||
  die "the command does not work without an api"
MS_PULLBACK_START=2026-01-01T00:00:00Z start_api api-new db-new

before="$(http api-3 GET "$api/api/v1/settings")"
start_restore restore-busy "$folder"
ended restore-busy 1 "an api, a backup copy or another restore uses the database; stop the api, or wait until the copy or \
the other restore ends, then run the restore again; nothing was restored"
[ "$(http api-3 GET "$api/api/v1/settings")" = "$before" ] || die "the refused restore changed the settings"
[ -z "$(old_files api-3)" ] || die "the refused restore wrote beside the database"
echo "ok   a restore refuses while an api runs and changes nothing"

# the copy itself is complete here, so only the missing mark tells that the backup did not finish
start_paused backup-killed sqlite3 '/usr/bin/sqlite3 "$@" || exit
  case "$*" in *.backup*) touch /tmp/paused; exec sleep 120 ;; esac' backup
stop backup-killed 5
stop backup 5
unmarked="$(docker exec "$run-api-3" sh -c 'for d in /backup/*; do [ -f "$d/.ms-backup" ] || echo "$d"; done')"
docker exec "$run-api-3" test -s "$unmarked/ms.db" || die "the killed backup left no unmarked copy: $unmarked"
stop api-3
start_restore restore-unmarked "$unmarked"
ended restore-unmarked 1 "containing .ms-backup and ms.db"
echo "ok   a restore refuses the folder of a killed backup"
# a new file time alone, for example after a change of the owner, must not look like a restore that did not finish
docker run --rm --pull never --name "$run-touch" --network none -v "$run-db:/app/platform/.dev" --entrypoint touch \
  "$image" /app/platform/.dev/ms.db
start_api api-4
sleep 1 # the folder name has the second in it, and a second backup in the same second fails
start_backup backup-2
within 30 "the backup after a killed one did not finish" backup_done backup-2
echo "ok   the next backup finishes"
within 60 "the api did not start after a refused restore" answers api-4 "$api/api/v1/health"
finds_cap "the api starts after a refused restore and finds the setting" api-4 7
save_cap api-4 "$api" 8
put_files api-4 8
docker kill "$run-api-4" >/dev/null # a killed api leaves this change in the WAL file, which the restore must keep

start_paused restore-killed cp 'case "$3" in */.dev/ms.db) head -c 4096 "$2" >"$3"; touch /tmp/paused; exec sleep 120 ;; esac
  exec /bin/cp "$@"' restore "$folder"
start_api api-5
start_backup backup-3
start_recovery recovery-busy
for name in api-5 backup-3 recovery-busy; do ended "$name" 1 "a restore of this database is running"; done
echo "ok   no api, no backup and no recovery code starts during a restore"
docker kill "$run-restore-killed" >/dev/null
start_api api-6
start_backup backup-4
start_recovery recovery-killed
for name in api-6 backup-4 recovery-killed; do ended "$name" 1 "run restore <folder> again"; done
echo "ok   no api, no backup and no recovery code starts after a killed restore"
start_restore restore-unmarked-2 "$unmarked"
ended restore-unmarked-2 1 "containing .ms-backup and ms.db"
start_api api-7
ended api-7 1 "run restore <folder> again"
echo "ok   a refused restore does not release the database of a killed one"
start_restore restore-again "$folder"
ended restore-again 0 "restored."
# the same folder again, with no api in between: only the times of the database show that this restore changed something
start_paused restore-killed-2 cp 'case "$3" in */app/data/pb1.jsonl) echo half >"$3"; touch /tmp/paused; exec sleep 120 ;; esac
  exec /bin/cp "$@"' restore "$folder"
docker kill "$run-restore-killed-2" >/dev/null
start_api api-8
ended api-8 1 "run restore <folder> again"
echo "ok   no api starts after a restore that was killed between the notes and the journal"
start_restore restore-last "$folder"
ended restore-last 0 "restored."
docker start "$run-api-5" >/dev/null
within 60 "the api did not start after the second restore" answers api-5 "$api/api/v1/health"
finds_cap "a restore after a killed one brings back the setting" api-5 5
finds_files "a restore after a killed one brings back the notes and the journal" api-5 5
docker exec "$run-api-5" sh -c 'cat /app/platform/.dev/.pre-restore-*/pb1.jsonl' | grep -x 'journal 8' >/dev/null ||
  die "the journal from before the restore is not kept"
old="$(docker exec "$run-api-5" sh -c 'for d in /app/platform/.dev/.pre-restore-*; do
  sqlite3 "$d/ms.db" "select value from settings where key = '\''llmDailyCapUsd'\''" 2>/dev/null; done; true')"
grep -qx 8 <<<"$old" || die "the database from before the restore is not kept: $old"
echo "ok   the database from before the restore is kept, with the last change before the crash"

within 60 "the api did not start on the new volume" answers api-new "$api/api/v1/health"
expect "the session of the backup is over after the command" '.status == 401' "$(http api-new GET "$api/api/v1/settings")"
set_up api-new "$api" "$code_new"
finds_cap "a restore to an empty volume brings back the setting" api-new 5
finds_files "a restore to an empty volume brings back the notes and the journal" api-new 5
docker logs "$run-api-new" 2>&1 | grep -F 'msg="pullback journal on" journal=/app/platform/.dev/data/pb1.jsonl' >/dev/null ||
  die "the api with MS_PULLBACK_START does not log the journal"
[ -z "$(docker logs "$run-api" 2>&1 | grep -F 'pullback journal' || true)" ] || die "the api without MS_PULLBACK_START uses the journal"
echo "ok   only a copy with MS_PULLBACK_START records the forward test"
# The first api stopped long ago, and the heartbeat still uses its network. It looks once a minute.
within 75 "the heartbeat did not see the stopped api" heartbeat_says 'health does not answer'
echo "ok   the heartbeat makes no call after the api stopped"
stop heartbeat 5
echo "The image passed in $SECONDS s."
