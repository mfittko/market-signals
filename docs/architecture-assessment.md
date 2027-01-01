# Architecture assessment after the Node cutover

Date: 2026-12-29. Commit read: [`5223c658`](https://github.com/mfittko/market-signals/tree/5223c6581fe0b5886f053cf7c42066dc883b43e2) on `main`.

This page checks eight findings of the architecture assessment of 2026-11-19 against the code. The old document is lost, and this page gives no scores. The wording of a finding comes from the issues that quote it. When only the name is left, this page assesses the area that the name gives. A finding is partly closed while a part of its area is open.

| Finding | Status | Source of the wording |
|---|---|---|
| boundaries-1 | Closed | https://github.com/mfittko/market-signals/issues/366 and https://github.com/mfittko/market-signals/issues/350 |
| boundaries-2 | Closed | https://github.com/mfittko/market-signals/issues/366 and https://github.com/mfittko/market-signals/issues/347 |
| boundaries-6 | Partly closed | https://github.com/mfittko/market-signals/issues/366 |
| security-1 | Partly closed | https://github.com/mfittko/market-signals/issues/362 and https://github.com/mfittko/market-signals/issues/347 |
| security-4 | Partly closed | Only the name is known |
| ai-2 | Closed | https://github.com/mfittko/market-signals/issues/350 |
| evolvability-3 | Partly closed | Only the name is known |
| evolvability-4 | Partly closed | Only the name is known |

Issues 347 and 350 each quote several findings together and do not say which sentence belongs to which finding. Issue 366 pairs the three boundaries findings with their topics by order.

## Boundaries

boundaries-1, the engine proxy, is closed. The api has no proxy and no engine client. [`server.go`](../platform/internal/api/server.go) registers no path below `/engine`, and [`chat_test.go`](../platform/internal/api/chat_test.go) gets 404 from the old paths. Issue 350 also says that Go had no alert filter, no impulse alert and no chat. Go has them now, for example in [`flips.go`](../platform/internal/alert/flips.go) and [`chat.go`](../platform/internal/api/chat.go).

boundaries-2, the engine calls of the console, is closed. [`engine-inventory.test.mjs`](../test/engine-inventory.test.mjs) scans the console and the Go code, and its list of engine calls is empty. The Go side in issue 347 is the settings store: [`schema.go`](../platform/internal/settings/schema.go) gives each key a type and refuses unknown keys.

Two owner checks of 2026-12-29 support both results. No Node engine ran from 2026-12-27 01:35 to 2026-12-29 08:33 UTC, and Pushover accepted all 89 alerts that were due in that time. The import check on a copy found no new signal and no new candle in the old database. It found 14,514 news rows and 48 trades with different content, and no missing row.

boundaries-6, Node and Go code side by side, is partly closed. The engine, its server and its test lane are gone, as [`engine.md`](engine.md) records. These parts are open:

- The api still starts two Node skill scripts for the chat tools `fxempire_articles` and `sentinel_news` ([`chat_tools.go`](../platform/cmd/api/chat_tools.go)). https://github.com/mfittko/market-signals/issues/532 owns the Go clients of the paid news providers, which only `sentinel_news` calls today. No issue owns the move of the two chat tools to Go. Correction of 2027-01-01: since slice `news` of https://github.com/mfittko/market-signals/issues/911, `sentinel_news` reads the stored news and the free sources in Go. It starts no Node process and calls no paid provider.
- The backup, the watchdog and the launcher read `backupDir` from the old engine file `data/settings.json` ([`backup.sh`](../platform/scripts/backup.sh)). https://github.com/mfittko/market-signals/issues/780 plans the copy in the cluster without this key. No issue owns a new place for it on a local install.

## Security

security-1, transcription and its key, is partly closed. The key `sttOpenaiKey` is still plain text in the database, and https://github.com/mfittko/market-signals/issues/821 owns this. The other parts are closed. The engine did the transcription and read the key from `settings.json`. Go does it now with one fixed provider address and reads the key from its own store ([`transcribe.go`](../platform/internal/api/transcribe.go)). A local program comes only from `MS_STT_BIN` at the start of the api. The settings route refuses file and executable paths and masks keys ([`schema.go`](../platform/internal/settings/schema.go), [`settings_test.go`](../platform/internal/api/settings_test.go)). This also closes risk R1 of https://github.com/mfittko/market-signals/issues/345, a hostile local page that sets the path of a program. That issue names no finding for R1.

security-4 is partly closed. Only its name is known, so this part assesses who can reach the api and its keys.

- Closed: the engine and its write routes without authentication are gone. In [`server.go`](../platform/internal/api/server.go), `hostGuard` refuses unknown host names, and `originGuard` refuses writes from other web pages. The operator, worker and ingest routes need a token. The api listens on `127.0.0.1` by default and refuses any other address without a login ([`main.go`](../platform/cmd/api/main.go)).
- Open: the login exists ([`login.go`](../platform/internal/api/login.go)) and is off by default. Without it, each program on the same machine can use the console routes. Each device that reaches a console served over a private network can use them too. https://github.com/mfittko/market-signals/issues/235 keeps this default on purpose.
- Open: [`dev.sh`](../platform/scripts/dev.sh) still passes the login password to the worker and the console, so a stack that it starts must not set a login yet. The slice `login-env` of https://github.com/mfittko/market-signals/issues/235 owns this.
- Open: the database and its backups hold the provider keys as plain text ([`store.go`](../platform/internal/settings/store.go)). https://github.com/mfittko/market-signals/issues/821 owns this.
- Open: the old file `data/settings.json` can still hold keys as plain text, and [`backup.sh`](../platform/scripts/backup.sh) copies it. No issue owns this.

## AI

ai-2, the sandbox flags of Claude Code, is closed. The engine held the flag list twice. In Go, `claudeArgs` in [`claude_code.go`](../platform/internal/runtime/claude_code.go) is the only list, and a [recorded list](../platform/internal/runtime/testdata/claude-args.golden.json) protects it. Each call has a deadline, and a cancelled call stops the whole process group. The chat, the alert filter and the agent runs use this code.

## Evolvability

evolvability-3 and evolvability-4 are partly closed. Only their names are known. No source says what separates the two, so both get the same result. This part assesses how many places a change must touch.

- Closed: each trading job has one implementation, and the switches between a Node and a Go owner are gone ([`job-owners.md`](job-owners.md)). Recorded results in [`test/golden`](../test/golden/README.md) protect the Go rules without Node code.
- Open: the free news sources have two implementations, [`fetch.go`](../platform/internal/news/fetch.go) for the stored news and [`sentinel_news.mjs`](../skills/market-sentinel/scripts/sentinel_news.mjs) for the skill and the chat tool. The search terms are in [`news-queries.json`](../config/news-queries.json) and again in [`instruments.yaml`](../config/instruments.yaml). A [test](../test/instruments-config.test.mjs) keeps the terms equal. No issue owns the merge of the two. Correction of 2027-01-01: since slice `news` of https://github.com/mfittko/market-signals/issues/911, the chat tool reads the stored news and the free sources in Go, through `fetch.go`. It starts no Node process and calls no paid provider, so the script serves only the skill.
- Open: the skills also have their own clients for candles ([`fxempire_live_data.mjs`](../skills/fxempire-live-data/scripts/fxempire_live_data.mjs)) and rates ([`fxempire_rates.mjs`](../skills/fxempire-analysis/scripts/fxempire_rates.mjs)). The Go clients are in [`fetch.go`](../platform/internal/marketdata/fetch.go) and [`tools.go`](../platform/internal/chat/tools.go). No issue owns a merge.
- Open: [`schema.go`](../platform/internal/settings/schema.go) accepts or knows 12 settings that no other Go code reads: `port`, `instruments`, `keepFresh`, `snapshotContext`, `info`, `ind`, `anthropicThinking`, `uiRefreshSeconds`, `sttOpenaiBaseUrl`, `piBin`, `notifierBin` and `sttBin`. https://github.com/mfittko/market-signals/issues/786 plans the removal of all except `instruments`, which it does not name.
- Open: the importers `cmd/import` and `cmd/ledger-import` stay for old data ([`import.go`](../platform/internal/legacy/import.go)). The event routes that once received the bot events of the engine stay for test runs ([`server.go`](../platform/internal/api/server.go)). https://github.com/mfittko/market-signals/issues/366 keeps all of them on purpose. The open issues https://github.com/mfittko/market-signals/issues/782, https://github.com/mfittko/market-signals/issues/785 and https://github.com/mfittko/market-signals/issues/786 name the removal of the importers as a start condition, but no issue does the work.
