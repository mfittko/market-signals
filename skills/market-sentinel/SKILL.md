---
name: market-sentinel
description: Fetch breaking geopolitical/macro news from free, query-driven sources (Google News, GDELT, Al Jazeera, OilPrice.com, Yahoo Finance) and flag escalation. Use when you need fast-moving news the FXEmpire scrape or the Truth Social archive would miss (e.g. a tanker attack or a war-powers story that moves crude).
---

# market-sentinel

`scripts/sentinel_news.mjs` fetches, normalizes, dedups, and escalation-flags breaking news for one instrument's query.

## Quick start

```bash
# By instrument (resolves the query + Yahoo symbol from config/instruments.yaml)
node skills/market-sentinel/scripts/sentinel_news.mjs --instrument WTICO/USD --hours 12 --json

# Explicit query (bypasses the config lookup)
node skills/market-sentinel/scripts/sentinel_news.mjs --query '(oil OR OPEC OR Hormuz)' --json
```

Output defaults to markdown; `--json` emits `{items, escalation, asOf, meta}`, where each item is
`{source, title, timeIso, summary, url, tone, themes, escalation}`.

## Sources (all free, keyless)

- Google News RSS (`news.google.com/rss/search`) — primary breaking aggregator
- GDELT DOC 2.0 (`api.gdeltproject.org/api/v2/doc/doc`) — breadth + tone/themes, rate-limited to ~1 req/5s per IP
- Al Jazeera (`aljazeera.com/xml/rss/all.xml`) — Middle-East/conflict backstop
- OilPrice.com (`oilprice.com/rss/main`) — dedicated energy
- Yahoo Finance per-symbol headline RSS — instrument-tagged (only when a `yahooSymbol` is configured)

Every source is failure-isolated: a dead feed logs and yields `[]`, never throws the whole call.

## Escalation

The top-level `escalation` boolean is true when a GDELT tone score is below `GDELT_TONE_ESCALATION_THRESHOLD` (-5) OR the
title/summary hits a word in the `ESCALATION_LEXICON` constant (attack, strike, sanction, embargo, Hormuz,
tanker, missile, drone, escalat*, war, OPEC cut, supply disruption).

## Per-instrument config

`config/instruments.yaml` carries a hand-maintained `sentinel` query string + `yahooSymbol` per rate slug
(oil, gold, silver, natural gas, platinum, spx500-usd). An instrument without a committed entry is never guessed —
`--instrument` on one resolves nothing and errors instead of fabricating a query.
`config/news-queries.json` holds the Go copy of the query and `yahooSymbol`; `test/instruments-config.test.mjs`
fails until both files change together.

## Briefing digest (issue #91)

`scripts/sentinel_briefing.mjs` renders a markdown digest (title, asOf, an escalation
summary, and top headlines grouped per instrument) across every instrument with a
committed sentinel query. It feeds `skills/briefing-publisher/scripts/publish_briefing.mjs --series sentinel`
— the replacement for the FXEmpire market-analysis briefing input, which dried out (#11/#28).

```bash
node skills/market-sentinel/scripts/sentinel_briefing.mjs --output-file /tmp/sentinel-briefing.md
# offline/test path (no network): --fixture <path-to-json-array>
```

## Who runs this skill

The chat tool `sentinel_news` of the console runs `sentinel_news.mjs --json` (`platform/cmd/api/chat_tools.go`).
The control plane polls the free sources with its own Go code (`platform/internal/news`) for the alert filter,
the bots and the agents. News is advisory context.

## NewsAPI.ai preferred provider (issue #104)

When `NEWSAPI_AI_KEY` is set, NewsAPI.ai (Event Registry) is the **preferred, effectively-primary** provider.
**NewsAPI.ai-first, union (#115 revisited, #149):** in-window NewsAPI.ai and free-stack items are **merged**,
not either/or. GDELT, NewsAPI.ai and GNews have at most 3.5 seconds each, and a later answer is left out.
NewsAPI.ai items go first, so on a canonical (url/fuzzy-title) collision the richer NewsAPI.ai item wins the dedup. `out.newsApiAi.authoritative` is now diagnostic only: it
flags that the paid provider returned in-window items and is not in shadow mode. Without a key, behavior is
byte-for-byte the free stack. Never a single point of failure: any error/timeout/quota falls back to the free
sources, and news stays advisory — it never bypasses the deterministic risk clamps or opens a trade.

A run makes one paid request (`getArticles`, query-filtered) when a key is set, the mode is `auto` or `shadow`, and
the allowlist is empty or holds the `--instrument` value. A run without `--instrument` ignores the allowlist. A query
with more than 15 keywords makes no paid request, and `SENTINEL_NEWS_OFFLINE=1` stops all requests. No budget limits
the paid requests.

The script reads its config from the environment. The chat tool passes the values of the console's settings store:

- `NEWSAPI_AI_KEY` enables NewsAPI.ai.
- `NEWSAPI_AI_MODE` is `auto` (default), `shadow` (fetch, but keep the articles out of the output) or `off`.
- `NEWSAPI_AI_INSTRUMENTS` is an allowlist such as `WTICO/USD`. Empty means all instruments.

GNews, a second provider, reads `GNEWS_KEY`, `GNEWS_MODE` and `GNEWS_INSTRUMENTS` the same way. Its mode is `off` by
default. The articles of a free GNews key are 12 hours old.

## Options

- `--instrument <sym>` candle symbol (e.g. `WTICO/USD`)
- `--query <text>` explicit search query (overrides `--instrument`)
- `--yahoo-symbol <sym>` explicit Yahoo Finance symbol, used alongside `--query`
- `--hours <n>` lookback window (default 12)
- `--max-items <n>` total cap after dedup (default 30)
- `--json` structured output
