#!/bin/sh
# Starts one process of a copy. The three containers of a copy share one loopback address, as in a pod.
set -eu
case "${1:-}" in
  # the api refuses this address without MS_LOGIN, so an open console never shows data without a login
  api) cd /app/platform && exec /app/bin/api -addr 0.0.0.0:8080 -db /app/platform/.dev/ms.db ;;
  # a fixed name, because the default is the host name and would add one worker with each update
  worker) exec /app/bin/worker -id worker-1 ;;
  # At SIGTERM, Next.js waits for every open request, and an open event stream never ends. The preloaded handler ends
  # the console after 5 seconds, the time that the api also gives to open requests.
  console) cd /app/platform/web && exec node \
    --import 'data:text/javascript,process.on("SIGTERM",()=>setTimeout(()=>process.exit(143),5000))' \
    node_modules/next/dist/bin/next start -p 3000 -H 0.0.0.0 ;;
  *) echo "usage: entry.sh api|worker|console" >&2; exit 2 ;;
esac
