# The removed Node engine

The Node engine was the first version of Market Signals. It fetched candles, sent the alerts, ran the paper bots and served a dashboard. The Go control plane does all of this now, and the engine code is removed. The [platform README](../platform/README.md) describes the running system.

[`b5cbd554`](https://github.com/mfittko/market-signals/tree/b5cbd5547b155e22cced9f5a227c911bc30ab5bf) is a commit on `main` that holds the complete engine. Its [engine reference](https://github.com/mfittko/market-signals/blob/b5cbd5547b155e22cced9f5a227c911bc30ab5bf/docs/engine.md) describes the dashboard, the settings and the decision cycle. Code comments, recorded test data and research records that name a removed file, such as `scripts/bot.mjs`, `scripts/supertrend.mjs` or `scripts/signal-server.mjs`, mean the file at that commit. The [job owners record](job-owners.md) describes how each job moved to Go. There is no way back to the engine.

## The files in data/

Everything under `data/` is gitignored. The engine used the first three files. `platform/scripts/backup.sh` copies `settings.json`, `notes.md` and `pb1.jsonl`, and `backup.sh restore` brings back `notes.md` and `pb1.jsonl` when the backup holds them. No new backup holds the archive `candles.db` or the small engine file `signals.db` any more. Only older backups hold them, and the rule of seven days deletes those. To keep the archive, copy `data/candles.db` to another disk by hand.

- `candles.db` is an archive. It holds the candles, signals, chats, strategies, memories and the paper book of the engine. `platform/cmd/import` and `platform/cmd/ledger-import` read such a file. A manual run of `skills/fxempire-analysis/scripts/fxempire_articles.mjs` still writes the fetched articles to it, unless you pass `--db ""`.
- `settings.json` holds the old engine settings. Its key `backupDir` is still in use: the daily backup, the watchdog and `switch-launchd.sh up` read it. The [README](../README.md#2-install-under-launchd) has the details.
- `notes.md` holds trader notes and is still in use. The Go alert filter reads the end of this file (`platform/internal/api/flip_judge.go`), unless the setting `notesFile` names another file.
- `pb1.jsonl` is the journal of the [pullback forward test](research/experiments/pullback/forward-test.md). The Go api writes it. The backup does not cover a journal at another path.

## Node scripts that stay

| Script | Used by |
|---|---|
| `scripts/verify.mjs`, `scripts/verify-packaging.mjs`, `scripts/check-test-isolation.mjs` | `npm run verify` and the CI job `verify` |
| `scripts/smoke-skills.mjs`, `scripts/detect-instruments.mjs` | the daily workflow `.github/workflows/smoke.yml` |
| `scripts/build-site.mjs` | the workflow `.github/workflows/pages.yml` |
| `scripts/lib/cli.mjs` | `scripts/check-test-isolation.mjs`, `test/cli.test.mjs` and the research records `analyze.mjs` and `backfill.mjs` of the campaign `jevgate` |

## Agent skills

Each skill is a self-contained `SKILL.md` with Node scripts. You can run it from an agent or cron prompt, or directly with `node`. The news poller of the api runs a script of `fxempire-analysis` for the chat tool `fxempire_articles` (`platform/cmd/api/chat_tools.go`), so the api needs `node`. It runs the script after the start, every 30 minutes, and for a question when the last read ended 5 minutes ago or earlier. The chat tool `sentinel_news` reads the free sources in Go (`platform/internal/news`).

| Skill | What it does |
|-------|--------------|
| [`market-sentinel`](../skills/market-sentinel/SKILL.md) | Free breaking geopolitical and macro news, escalation-flagged. Backs the sentinel briefing digest. |
| [`fxempire-analysis`](../skills/fxempire-analysis/SKILL.md) | Multi-asset rates and news or forecasts, turned into an in-depth markdown report. Also backs the chat tool `fxempire_articles`. |
| [`fxempire-live-data`](../skills/fxempire-live-data/SKILL.md) | Near-real-time candles and rates (FXEmpire/Oanda) as JSON for automation. |
| [`briefing-publisher`](../skills/briefing-publisher/SKILL.md) | Publishes a markdown briefing to a GitHub Pages repo. The recommended input is the market-sentinel digest, published as `--series sentinel`. The FXEmpire `--series market` input is deprecated, and `publish_briefing.mjs` still defaults `--series` to `market`. |
| [`hormuz-ais-watch`](../skills/hormuz-ais-watch/SKILL.md) | Strait of Hormuz AIS vessel watcher, an oil and geopolitics signal. |
| [`truthsocial-trump-watch`](../skills/truthsocial-trump-watch/SKILL.md) | Polls `@realDonaldTrump`, detects new posts and emits alert blocks. |

The skills ship as a Claude Code plugin and a Pi extension (`plugin.yaml`, `.claude-plugin/`). `npm run verify` checks that both manifests match `skills/`.
