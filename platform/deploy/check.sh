#!/usr/bin/env bash
# Starts a copy from a built image on an empty volume, checks it and removes it.
#   platform/deploy/check.sh <image>
# The image must be a build of the commit that is checked out here. The script needs docker, git and jq.
# It builds nothing and needs no secret. The copy has only a loopback address, so no provider is called.
set -euo pipefail

image="${1:?usage: $0 <image>}"
COMMIT="$(git -C "$(dirname "$0")" rev-parse HEAD)"
run="ms758-check-$$-$RANDOM"
names=(no-login empty-login news api api-2 api-3 worker console)
api=http://127.0.0.1:8080 console=http://127.0.0.1:3000

password="check-only-password-$RANDOM"
MS_LOGIN="check:$password"
MS_WORKER_TOKEN="check-only-worker-$RANDOM"
MS_INGEST_TOKEN="check-only-ingest-$RANDOM"
MS_OPERATOR_TOKEN="check-only-operator-$RANDOM"
export COMMIT MS_LOGIN MS_WORKER_TOKEN MS_INGEST_TOKEN MS_OPERATOR_TOKEN

cleanup() {
  local code=$? n
  trap - EXIT
  trap '' INT TERM # a second Ctrl-C must not end the cleanup
  for n in "${names[@]}"; do
    docker container inspect "$run-$n" >/dev/null 2>&1 || continue
    [ "$code" = 0 ] || { echo "--- log of $n"; docker logs --tail 20 "$run-$n"; } >&2 || true
    docker rm -f "$run-$n" >/dev/null || true
  done
  if docker volume inspect "$run-db" >/dev/null 2>&1; then docker volume rm "$run-db" >/dev/null || true; fi
  exit "$code"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

die() { echo "FAIL $*" >&2; exit 1; }
start() { docker run -d --pull never --name "$run-$1" "${@:2}" >/dev/null || die "$1 did not start"; }
start_api() {
  start "$1" --network none -v "$run-db:/app/platform/.dev" \
    -e MS_LOGIN -e MS_WORKER_TOKEN -e MS_INGEST_TOKEN -e MS_OPERATOR_TOKEN "$image" api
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

answers() { http "$1" GET "$2" 2>/dev/null | jq -e '.status == 200' >/dev/null; }
exited() { [ "$(docker inspect -f '{{.State.Status}}' "$run-$1")" = exited ]; }
exit_code() { docker inspect -f '{{.State.ExitCode}}' "$run-$1"; }

# ended <container> <exit code> <text of its log>
ended() {
  within 30 "$1 did not end" exited "$1"
  [ "$(exit_code "$1")" = "$2" ] || die "$1 ended with $(exit_code "$1") instead of $2"
  docker logs "$run-$1" 2>&1 | grep -F -- "$3" >/dev/null || die "the log of $1 does not say: $3"
}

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

# stop <container>: docker kills the process after 30 seconds, which gives the exit code 137
stop() {
  local took code TIMEFORMAT=%R
  took="$({ time docker stop -t 30 "$run-$1" >/dev/null; } 2>&1)" || die "docker stop $1: $took"
  code="$(exit_code "$1")"
  case "$code" in 0 | 143) ;; *) die "$1 ended with $code after SIGTERM ($took s)" ;; esac
  echo "ok   $1 stopped in $took s"
}

# These three containers share no volume with the copy, so they run beside it.
start no-login --network none -e MS_WORKER_TOKEN -e MS_INGEST_TOKEN "$image" api
start empty-login --network none -e MS_LOGIN= -e MS_WORKER_TOKEN -e MS_INGEST_TOKEN "$image" api
start news --network none --entrypoint node "$image" --input-type=module -e '
  await import("./skills/fxempire-analysis/scripts/fxempire_articles.mjs");
  await import("./skills/market-sentinel/scripts/sentinel_news.mjs");
  const { sentinelConfigForInstrument } = await import("./scripts/lib/instruments.mjs");
  if (!sentinelConfigForInstrument("WTICO/USD")) throw new Error("config/instruments.yaml has no news query");
  console.log("news scripts loaded");'

start_api api
within 60 "the api did not answer" answers api "$api/api/v1/health"
start worker --network "container:$run-api" -e MS_WORKER_TOKEN "$image" worker
start console --network "container:$run-api" "$image" console
# 127.0.0.2 answers only when the console listens on every address, which a service needs
within 60 "the console did not answer" answers console http://127.0.0.2:3000/

login="$(http console POST "$console/api/v1/session" "{\"user\":\"check\",\"password\":\"$password\"}")"
expect "the login through the console works" '.status == 200 and .cookie != null' "$login"
COOKIE="$(jq -r .cookie <<<"$login")"
export COOKIE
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
done

for name in no-login empty-login; do
  ended "$name" 1 "set MS_LOGIN=<name>:<password>"
  echo "ok   the api refuses to start: $name"
done
ended news 0 "news scripts loaded"
echo "ok   the news scripts load"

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
revision="$(http api-2 GET "$api/api/v1/settings" | jq .body.revision)"
expect "the copy saves a setting" '.status == 200' \
  "$(http api-2 PATCH "$api/api/v1/settings" "{\"llmDailyCapUsd\":7,\"baseRevision\":$revision}")"
docker kill "$run-api-2" >/dev/null
start_api api-3
within 60 "the api did not start after a crash" answers api-3 "$api/api/v1/health"
expect "a new api finds the setting after a crash" '.body.settings.llmDailyCapUsd == 7' \
  "$(http api-3 GET "$api/api/v1/settings")"
expect "a new api finds the paper account after a crash" '.status == 200 and .body.portfolio != null' \
  "$(http api-3 GET "$api/api/v1/portfolio")"
echo "The image passed in $SECONDS s."
