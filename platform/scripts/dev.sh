#!/usr/bin/env bash
# One-command local stack: Go control plane, Go worker, Next.js console, on one SQLite file per stack.
# Each stack has its own SQLite file, run directory, env file and ports.
#   development (up, down, status, logs): run directory .dev/dev, database .dev/dev/ms.db, API 8081, console 3000
#   live (run; the launchd jobs; main checkout only): run directory .dev, database .dev/ms.db, API 8080, console MS_CONSOLE_PORT (3737)
#   scripts/dev.sh up      start the development stack (idempotent)
#   scripts/dev.sh down    stop the development app processes
#   scripts/dev.sh status  show what of the development stack is running
#   scripts/dev.sh logs    tail the development logs
#   scripts/dev.sh run api|worker|web   one live service in the foreground, for a supervisor such as launchd
# Environment: MS_ENGINE_URL (default: the engine on 127.0.0.1:8787 when reachable). The control plane reads it with
#              GETs; its only candle read left is /api/indicators, for engine events and wakes, while
#              jobOwner.bot is not go;
#              the console proxy also forwards POST /settings, POST /chat and DELETE /threads.
#              MS_SETTINGS (engine settings.json; the control plane imports it into the settings store at start,
#              and every model call reads its provider from the store; the worker reads it from the control plane).
#              Without MS_SETTINGS the launcher passes only this checkout's own data/settings.json. A worktree never
#              reads the main checkout's file.
# Secrets: each stack's env file (.dev/env live, .dev/dev/env development; mode 600, gitignored) holds its own worker
#          and ingest tokens, generated once.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
ROOT="$(pwd)"
. "$ROOT/scripts/api-origins.sh"

# use_stack dev|live sets the run directory and the API address of one stack. MS_RUN_DIR overrides the directory
# of both, so a test can use a scratch directory.
use_stack() {
  if [ "$1" = dev ]; then
    RUN="${MS_RUN_DIR:-$ROOT/.dev/dev}"
    # the worker and the console proxy reach the development control plane, never the live one on 8080
    export MS_API_ADDR=127.0.0.1:8081 MS_API_URL=http://127.0.0.1:8081
  else
    RUN="${MS_RUN_DIR:-$ROOT/.dev}"
  fi
  mkdir -p "$RUN/bin"
}

# every line this script prints carries a time and a level, like the Go services' slog text output
log() { local level="$1"; shift; echo "time=$(date +%Y-%m-%dT%H:%M:%S%z) level=$level msg=\"$*\""; }
die() { log ERROR "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null || die "$1 is required"; }

# live_checkout_only <command>: the live stack (run) belongs to the main checkout, found the way switch-launchd.sh
# finds it. `run` serves the live file platform/.dev/ms.db of the main checkout, so a run from another checkout would
# start a second live stack on an empty file of its own.
live_checkout_only() {
  . "$ROOT/scripts/main-root.sh"
  local main; main="$(main_root "$ROOT")" || die "scripts/dev.sh $1 cannot find the main checkout: git rev-parse failed in $ROOT"
  [ "$(cd "$ROOT/.." && pwd -P)" = "$main" ] \
    || die "scripts/dev.sh $1 uses the live stack and runs only in the main checkout $main; use scripts/dev.sh up for the development stack here"
}
# the check runs before use_stack creates the run directory, so a refused command writes nothing
if [[ "${BASH_SOURCE[0]}" == "$0" ]] && [[ "${1:-}" == run ]]; then live_checkout_only "$1"; fi
use_stack live

# A pid file can outlive its process, and the number can then belong to an unrelated program. So a pid counts as
# ours only when it is running and its command line is the expected program: the built binary for api and worker,
# and the pnpm or next process for web.
alive() {
  [ -f "$RUN/$1.pid" ] || return 1
  local pid cmd; pid="$(cat "$RUN/$1.pid")"
  kill -0 "$pid" 2>/dev/null || return 1
  cmd="$(ps -o command= -p "$pid" 2>/dev/null)" || return 1
  case "$1" in
    api|worker) [[ "$cmd" == *"$RUN/bin/$1"* ]] ;;
    web) [[ "$cmd" == *pnpm* || "$cmd" == *next* ]] ;;
    *) return 1 ;;
  esac
}

stop_one() {
  if alive "$1"; then
    local pid; pid="$(cat "$RUN/$1.pid")"
    pkill -P "$pid" 2>/dev/null || true
    kill "$pid" 2>/dev/null || true
  fi
  rm -f "$RUN/$1.pid"
}

# start <name> <dir> <command...>: run detached, record the pid, log to .dev/<name>.log
start() {
  local name="$1" dir="$2"; shift 2
  # the parent empties the log before the launch, so a read right after start never sees a previous run's lines;
  # the child only appends
  : >"$RUN/$name.log"
  # exec makes the background pid the program itself, so alive() and stop_one see the real process
  (cd "$dir" && exec "$@" </dev/null >>"$RUN/$name.log" 2>&1 & echo $! >"$RUN/$name.pid")
}

# pid_running <name>: the recorded process still exists. Right after start it can still be the forked shell before
# its exec, so alive() can fail although the program is about to run; this asks only whether the process is gone.
pid_running() { [ -f "$RUN/$1.pid" ] && kill -0 "$(cat "$RUN/$1.pid")" 2>/dev/null; }

# wait_listening <name> <label> <line> <port> <url> <seconds>: wait for the log line this run's own process prints
# only once it holds its port. The checkouts share the ports, so an answer on the port can come from another
# checkout's stack and proves nothing. When the process exits first, an answer on the port means another checkout
# holds it; no answer means the process failed for its own reason.
wait_listening() {
  local name="$1" label="$2" line="$3" port="$4" url="$5"
  for _ in $(seq 1 "$6"); do
    grep -q "$line" "$RUN/$name.log" 2>/dev/null && return 0
    if ! pid_running "$name"; then
      if curl -fsS -m 2 "$url" >/dev/null 2>&1; then port_taken "$port"; fi
      die "$label exited before it listened (see $RUN/$name.log)"
    fi
    sleep 1
  done
  grep -q "$line" "$RUN/$name.log" 2>/dev/null || die "$label did not become ready (see $RUN/$name.log)"
}

wait_http() { # url name seconds
  for _ in $(seq 1 "$3"); do
    curl -fsS -m 2 "$1" >/dev/null 2>&1 && return 0
    sleep 1
  done
  die "$2 did not become ready (see $RUN/*.log)"
}

load_env() {
  if [ ! -f "$RUN/env" ]; then
    # The launchd jobs start together, so concurrent first runs must keep one token pair and never source a partial
    # file: the pair goes to a temp file (mktemp creates it with mode 600, as the secrets need), and ln publishes it
    # only when no env file exists yet. A failed ln with an env file present means another run published first.
    local tmp; tmp="$(mktemp "$RUN/.env.XXXXXX")"
    { echo "MS_WORKER_TOKEN=$(openssl rand -hex 16)"; echo "MS_INGEST_TOKEN=$(openssl rand -hex 16)"; } >"$tmp"
    ln "$tmp" "$RUN/env" 2>/dev/null || [ -f "$RUN/env" ] || { rm -f "$tmp"; die "cannot create $RUN/env"; }
    rm -f "$tmp"
  fi
  set -a
  . "$RUN/env"
  set +a
}

engine_url() {
  if [ -n "${MS_ENGINE_URL:-}" ]; then echo "$MS_ENGINE_URL"; return; fi
  if curl -fsS -m 6 http://127.0.0.1:8787/api/health >/dev/null 2>&1; then echo http://127.0.0.1:8787; else echo ""; fi
}

settings_file() {
  if [ -n "${MS_SETTINGS:-}" ]; then echo "$MS_SETTINGS"; return; fi
  # only this checkout's own file: a worktree never falls back to the main checkout's live settings
  if [ -f "$ROOT/../data/settings.json" ]; then echo "$ROOT/../data/settings.json"; fi
  return 0
}

# run <api|worker|web>: one service in the foreground, for a supervisor such as launchd.
# The engine URL is not probed here: the engine may start after this service, and the control plane retries.
run() {
  load_env
  case "${1:-}" in
    api) cd "$ROOT"
      # the api imports the settings file into the store at start; the model calls read the store.
      # The database path goes in as an env var only: a prebuilt api that predates it ignores the variable.
      MS_DB_PATH="$RUN/ms.db" MS_SETTINGS="$(settings_file)" MS_ALLOWED_ORIGINS="$(api_origins)" \
        MS_ENGINE_URL="${MS_ENGINE_URL:-http://127.0.0.1:8787}" exec "$RUN/bin/api" ;;
    worker) cd "$ROOT"
      # same sh step as `up`: a path with `=` in it must not be an operand of env
      exec env -u MS_OPERATOR_TOKEN -u MS_INGEST_TOKEN sh -c 'exec "$0"' "$RUN/bin/worker" ;;
    web) cd "$ROOT/web"
      # same rule as `up`: the console inherits no database password or token
      exec env -u MS_DB_PASSWORD -u MS_DEV_DB_PASSWORD -u MS_DATABASE_URL -u MS_TEST_DATABASE_URL -u MS_WORKER_TOKEN -u MS_INGEST_TOKEN -u MS_OPERATOR_TOKEN \
        pnpm exec next start -p "${MS_CONSOLE_PORT:-3737}" -H 127.0.0.1 ;;
    *) die "usage: $0 run api|worker|web" ;;
  esac
}

port_taken() { # 8081|3000
  case "$1" in
    8081) die "port 8081 already serves a control plane from another checkout; stop that stack with scripts/dev.sh down there" ;;
    3000) die "port 3000 already serves a console from another checkout; stop that stack with scripts/dev.sh down there" ;;
  esac
}

up() {
  # one up per checkout: a second concurrent up here would empty the first one's logs and overwrite its pid files.
  # A killed run can leave the directory behind, so the refusal names it.
  mkdir "$RUN/up.lock" 2>/dev/null \
    || die "another scripts/dev.sh up runs in this checkout; if none runs, a killed run left $RUN/up.lock: remove it and run again"
  trap 'rmdir "$RUN/up.lock" 2>/dev/null || true' EXIT
  need go; need pnpm; need openssl
  # the checkouts share the ports, so an answer there with this checkout's service down comes from another
  # checkout's stack; wait_http would take that answer as this stack being ready
  if ! alive api && curl -fsS -m 2 "$MS_API_URL/api/v1/health" >/dev/null 2>&1; then port_taken 8081; fi
  if ! alive web && curl -fsS -m 2 http://127.0.0.1:3000/api/v1/health >/dev/null 2>&1; then port_taken 3000; fi
  load_env

  go build -o "$RUN/bin/" ./cmd/api ./cmd/worker
  local engine; engine="$(engine_url)"

  # two concurrent ups both pass the preflight, so the other checkout's api can answer on 8081 while this api still
  # starts; the api logs "control plane listening" only after its listen succeeded. An api that was already up needs
  # no proof: alive() already showed it is this checkout's.
  if ! alive api; then
    MS_DB_PATH="$RUN/ms.db" MS_SETTINGS="$(settings_file)" MS_ENGINE_URL="$engine" start api "$ROOT" "$RUN/bin/api"
    wait_listening api "control plane" "control plane listening" 8081 "$MS_API_URL/api/v1/health" 20
  fi
  wait_http "$MS_API_URL/api/v1/health" "control plane" 20

  if ! alive worker; then
    # env reads an operand that contains `=` as an assignment and, with no command left, prints its environment and so
    # the worker token to the log; sh takes the path instead and execs it, so the pid stays the worker's
    start worker "$ROOT" env -u MS_OPERATOR_TOKEN -u MS_INGEST_TOKEN sh -c 'exec "$0"' "$RUN/bin/worker"
  fi

  if ! alive web; then
    [ -d web/node_modules ] || (cd web && pnpm install --silent)
    # the console never calls the database and holds no token, so it inherits no worker token, ingest token, operator
    # token or database password and URL line that an older env file still holds
    start web "$ROOT/web" env -u MS_DB_PASSWORD -u MS_DEV_DB_PASSWORD -u MS_DATABASE_URL -u MS_TEST_DATABASE_URL -u MS_WORKER_TOKEN -u MS_INGEST_TOKEN -u MS_OPERATOR_TOKEN pnpm dev
    # next dev logs "Ready in" only once its server listens, and exits on a bound port, so the same proof applies
    wait_listening web "console" "Ready in" 3000 http://127.0.0.1:3000/api/v1/health 90
  fi
  wait_http http://127.0.0.1:3000/api/v1/health "console" 90

  echo
  echo "Console:        http://127.0.0.1:3000"
  echo "Control plane:  $MS_API_URL/api/v1/health"
  echo "Database:       $RUN/ms.db"
  echo "Engine (read):  ${engine:-not connected; demo runs work, live-engine runs do not}"
  echo "Ingest token for the engine hook: $RUN/env"
}

down() {
  load_env
  for p in web worker api; do stop_one "$p"; done
  echo "stopped"
}

status() {
  load_env
  for p in api worker web; do
    if alive "$p"; then echo "$p: running (pid $(cat "$RUN/$p.pid"))"; else echo "$p: stopped"; fi
  done
}

# sourcing the file (the launcher test does) loads the helpers without running a command
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
case "${1:-up}" in
  up|down|status|logs) use_stack dev ;;
esac
case "${1:-up}" in
  up) up ;;
  down) down ;;
  status) status ;;
  run) run "${2:-}" ;;
  logs) tail -n 40 -f "$RUN"/api.log "$RUN"/worker.log "$RUN"/web.log ;;
  *) die "usage: $0 up|down|status|logs|run" ;;
esac
fi
