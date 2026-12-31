#!/usr/bin/env bash
# Sends each field of the Alpaca data client, and asks only for SPY, QQQ, GLD and USO, so it tests no ticker with a dot.
# It prints status, number of rows and error code only.
set +x -u
unset id secret
printf 'Key ID (hidden): '; read -rs id; echo
printf 'Secret (hidden): '; read -rs secret; echo

ask() {
  local label=$1 route=$2 field
  shift 2
  for field; do set -- "$@" --data-urlencode "$field"; shift; done
  answer=$(printf 'header = "APCA-API-KEY-ID: %s"\nheader = "APCA-API-SECRET-KEY: %s"\n' "$id" "$secret" |
    curl -q -sS --noproxy '*' --max-time 10 -G -K - -w '\n%{http_code}' "https://data.alpaca.markets$route" "$@")
  token=$(sed -nE 's/.*"next_page_token": *"([^"]+)".*/\1/p' <<<"$answer")
  printf '%-22s HTTP %s, %s rows %s %s\n' "$label" "$(tail -n 1 <<<"$answer")" "$(grep -oE '"t": *"' <<<"$answer" | wc -l | tr -d ' ')" \
    "${token:+more pages}" "$(grep -oE '"code": *[0-9]+' <<<"$answer")"
}
bars() { # label, fund, timeframe, first day, feed, limit, then an optional page token
  ask "$1" /v2/stocks/bars "symbols=$2" "timeframe=$3" "start=$4T14:30:00Z" end=2026-12-29T20:59:59Z "limit=$6" \
    adjustment=split sort=asc "feed=$5" "${@:7}"
}

for feed in iex sip; do
  for fund in SPY QQQ GLD USO; do bars "bars $feed $fund 1Min" $fund 1Min 2026-12-28 $feed 10000; done
  # the first days of a chart window with 481 bars
  bars "bars $feed SPY 5Min" SPY 5Min 2026-12-17 $feed 10000
  bars "bars $feed SPY 15Min" SPY 15Min 2026-12-01 $feed 10000
  bars "bars $feed SPY 30Min" SPY 30Min 2026-11-03 $feed 10000
done
bars 'page 1' SPY 1Min 2026-12-28 iex 1
if [ -n "$token" ]; then bars 'page 2' SPY 1Min 2026-12-28 iex 1 "page_token=$token"; else echo 'page 2 not tested'; fi
for feed in iex delayed_sip sip; do
  ask "price $feed" /v2/stocks/snapshots symbols=SPY "feed=$feed"
done
