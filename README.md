# Market Signals

Market Signals is a signal desk for one trader. It alerts you when a market move starts. Agents read the context and advise you. Breaking news for the markets that have a news query comes from a free stack and, with a key, from NewsAPI.ai (the preferred provider). Plain rules guard the exits of every open position. Every trade uses paper money.

Project site: https://market-signals.io (vision, architecture and a usage guide).

Version 0.1.0. No release is tagged yet. Stage: advisory prototype. Agents propose and the trader decides. Version numbers stay below 1.0 until the system is stable. The [Roadmap](#roadmap) lists the milestones.

The Node engine is end of life since 2026-11-20. It gets no new features and no architectural fixes; those are built in Go. The Go control plane on SQLite takes over its work domain by domain, and milestone v0.12.0 removes Node (https://github.com/mfittko/market-signals/issues/345).

## Architecture

The system has four layers. Each kind of state has exactly one component that may change it.

| Layer | Stack | Owns |
|---|---|---|
| Engine (end of life) | Node, SQLite (`scripts/`) | Candles, signals and alerts, the paper ledger and the paper bots, chat, provider budgets for its own calls. It stays the live writer of these until each domain moves to Go. It reads its own `data/settings.json` and strategy table and does not write them. |
| Control plane and worker | Go, SQLite (`platform/`) | Agent runs with leases and fencing, agents and their runtimes (`llm`, `claude-code`, mock), advisory positions, news triage, the run audit trail, the model gateway with its breaker and daily spend cap, and pipeline health. It is the only writer of settings, strategies and memories. Console saves, activations, archives and restores write to the Go strategy store, and agent runs freeze their strategy from it. It also holds the Go paper ledger, which takes the Node book only through an import. |
| Position monitor | Go, rules only (`platform/`) | Stops, targets, trailing stops, time stops and the kill switch for advisory positions, on completed bars. |
| Console | Next.js (`platform/web/`) | The desk, instrument charts, runs, positions, the portfolio, strategies, alerts and settings, updated live over server-sent events. |

The engine writes the live paper book until the owner runs the [live switch](docs/job-owners.md#live-switch). The Go bot then writes the Go paper ledger. That ledger takes the Node book only through `cmd/ledger-import`, with a reconciliation report. The engine runs independently of the control plane. Jobs that have moved to Go stop when the control plane is down.

Read more:

- [docs/decisions/0001-one-database-and-shared-agent-surfaces.md](docs/decisions/0001-one-database-and-shared-agent-surfaces.md): one database, no Redis, shared agent surfaces, and the ownership table during migration.
- [platform/README.md](platform/README.md): the control plane, its guarantees and where they are tested.
- [docs/engine.md](docs/engine.md): the engine reference.
- The architecture page on the site: https://market-signals.io/architecture.html

## Quickstart

You need Node 22.18 or later and a language model key or a Claude Code login. The launchd install and the desktop notifications need macOS. The console stack also needs go, pnpm, jq, openssl and sqlite3.

### 1. Run the engine

```sh
git clone https://github.com/mfittko/market-signals
cd market-signals
node scripts/signal-server.mjs        # dashboard on http://127.0.0.1:8787
```

Open http://127.0.0.1:8787. The dashboard shows the settings and does not save them. Set the LLM provider and the `watchers` (the combos you want alerts for, such as `"WTICO/USD|M5"`) by hand in `data/settings.json`, which is gitignored. The console has its own settings and does not read this file. See [docs/engine.md](docs/engine.md) for the full engine reference.

### 2. Run the console dev stack

```sh
cd platform
scripts/dev.sh up        # development stack on .dev/dev/ms.db, control plane :8081, worker, console :3000
scripts/smoke.sh         # end-to-end check with the mock agent, about 10 seconds
# open http://127.0.0.1:3000 in a browser
scripts/dev.sh down      # stops the development stack
```

`scripts/dev.sh status` shows what runs, and `scripts/dev.sh logs` tails the logs. Do not pipe the launcher into another command. `dev.sh up` writes its own tokens into `platform/.dev/dev/env` (mode 600, gitignored). Each checkout has its own development SQLite file. One development stack runs at a time: a second concurrent `dev.sh up` fails with a clear message that names this checkout's `.dev/dev/up.lock` or the port 8081 or 3000 another checkout's stack holds. The launchd jobs run the live stack from `platform/.dev/env` on `platform/.dev/ms.db`, API 8080 and console 3737, so both stacks run at once. The LLM agent reads its endpoint, model and key from the platform settings store on every model call. Enter them on the console Settings page ([Settings store](platform/README.md#settings-store)). Without a key the `llm` agent's runs fail with `model gateway: not_configured`. The mock agent always runs, and the `claude-code` agent runs when the local `claude` CLI is installed and logged in. Details are in [platform/README.md](platform/README.md).

### 3. Install under launchd

Run `platform/scripts/switch-launchd.sh` from the main checkout. `up` installs the console stack as three KeepAlive jobs (`com.market-signals.platform-api`, `-worker` and `-web`). It installs no Node engine. `up` refuses in a git worktree of the main checkout, because the launchd jobs run `dev.sh run`, which serves the live file `platform/.dev/ms.db` of the main checkout only. A separate clone counts as its own main checkout. `up` reads `backupDir` from `data/settings.json` and writes nothing to that file. A missing file, or one that holds no JSON object, stops `up` before any change, so a new clone needs the file first, for example `{"backupDir": "/Volumes/Backup/ms"}`. The alert links of Go open the `consoleUrl` of the Go settings, or `http://127.0.0.1:3737` when it is unset. Change it with `PATCH /api/v1/settings`.

```sh
platform/scripts/switch-launchd.sh status                          # read-only
MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up       # asks first; -y skips the question
```

`up` refuses to run without `MS_ALLOW_LIVE_SWITCH=1`, because it changes the live stack. It stops the development stack of the checkout first, because both write the same console build folder. The launchd console listens on port 3737 (`MS_CONSOLE_PORT` overrides it). Every step is idempotent, so run `up` again after a pull to rebuild and reload. To undo a change, revert it on `main` and run `up` again; see [Way back](docs/job-owners.md#way-back).

`up` never touches the LaunchAgents of the retired Node engine and of the old five-minute watcher. `status` lists each one until it is removed. [docs/launch-agents.md](docs/launch-agents.md) lists the jobs and the removal steps.

Each `up` first runs `pnpm install --frozen-lockfile` in `platform/web`, so a changed lock file counts. It runs with `CI=true`, so pnpm asks no question. When the install fails, `up` ends before it changes a build or a job. The running console can then fail at its next restart until an install succeeds.

`up` keeps the previous build in `platform/.dev/bin.prev` and `platform/web/.next.prev`. `GET /api/v1/health` reports the running commit in `build.commit`, `build.dirty` and `build.builtAt`, and the Runs page shows it next to the console build. When the Go build or the console build fails, the console does not answer on its port within 60 seconds, the console serves another commit than `git rev-parse HEAD`, or the deploy stops after it saved the previous build and before that commit check (a job that fails to reload, Ctrl-C, a closed terminal), `up` restores the previous build, reloads all six jobs and exits non-zero. It reloads the backup, the log rotation and the watchdog first. A job that does not load stops no other job, and the error names it. When the copy of the previous build fails, the restore ends there, and the api, the worker or the console can be stopped. A first install has no previous build, so the console stack works only after an `up` that succeeds. The error output holds the cause, the command to run next and the `status` command.

The file `platform/.dev/deploy-unverified` marks a deploy that has not passed the commit check. While it exists, `up` keeps the saved build, because the live one can be incomplete. The next successful `up` removes the file. After you revert to a version of `up` without this file and deploy it, delete the file before you deploy a newer version again. Otherwise the newer `up` keeps a saved build that is too old.

A restore leaves two things as they are. The console runs with the packages of the new lock file. If it does not start, revert the change on `main` and run `up` again. The database keeps the changes of the newer version, and health then lists [`schema_newer`](platform/README.md#two-stacks).

`up` also installs `com.market-signals.platform-rotate-logs`, which runs `platform/scripts/rotate-logs.sh` every day at 04:00. It gzips each `platform/.dev/*.launchd.log` over 10 MB, truncates the live file and keeps 7 copies per log.

`platform/scripts/backup.sh` copies the console's SQLite file `platform/.dev/ms.db` and the engine's SQLite files, settings and notes, and checks the integrity of each SQLite copy. Its header lists the restore and prune commands. Each SQLite copy waits up to 60 seconds in total for locks that other processes hold. When that time runs out, the backup fails, names the database file and leaves no backup folder.

After a successful manual or scheduled backup, the script prunes that destination. Run `platform/scripts/backup.sh prune <dest-dir>` to prune it separately. It keeps every verified backup up to seven days old (604,800 seconds inclusive), using the local time in the folder name. If all copies are older, it keeps the newest verified copy. It ignores future and invalid timestamps, symlinks and folders without a regular `.ms-backup` marker. If the clock fails, it deletes nothing.

Daily backups need a target off the main disk. Set `backupDir` in `data/settings.json` once, to an absolute path outside the checkout on a second disk or in a synced folder. `up` installs the `com.market-signals.platform-backup` job, which runs `backup.sh scheduled` every day at 03:30 and logs to `platform/.dev/backup.launchd.log`. The scheduled run fails with a logged reason, and creates no directory, when `data/settings.json` is missing or not valid JSON, or when `backupDir` is unset, not absolute, contains a single quote, is inside the checkout, missing or not writable. It also fails when `platform/.dev/ms.db` is missing. `up` also passes `backupDir` to the control plane as `MS_BACKUP_DIR`, and `GET /api/v1/health` reports it in `backup.configured`, with the newest marked backup in `backup.newestAt` and `backup.ageSeconds`. Both fields ignore backup folders with a future date. The scheduled job reads `backupDir` on every run, but the control plane reads it only when `up` runs, so run `up` again after you set or change `backupDir`.

`up` also installs `com.market-signals.platform-watchdog`, which runs `platform/scripts/watchdog.sh` every 5 minutes and logs to `platform/.dev/watchdog.launchd.log`. It uses only bash, git, curl, jq, sqlite3, find and osascript, so it runs while the API is down. It sends a notification when the newest marked backup under `backupDir` is older than 26 hours, or `backupDir` is unset or missing, and when `http://127.0.0.1:8080/api/v1/health` has failed for 10 minutes in a row. When the health check answers, each condition in its `degraded` list (`worker_missing`, `model_cap_reached`, `feed_unreachable`, `feed_age`, `monitor_overdue`, `schema_newer`, `filter_failing` only while `jobOwner.alerts` is `go`, and `cycle_deadline`, `cycle_hook_error` and `cycle_overdue` only while the api runs the cycle runner) that holds for 10 minutes sends its own "Pipeline degraded" notification, and "Pipeline recovered" once it clears. Each failure notifies once, and its recovery notifies once. The notification is a desktop notification, plus a Pushover push when `PUSHOVER_ENABLED`, `PUSHOVER_TOKEN` and `PUSHOVER_USER` are set in the Go store, `platform/.dev/ms.db` in the main checkout. A value that you save in the console therefore reaches the watchdog, also when the API is stopped later. When the store is missing or cannot be read, the watchdog logs a warning and sends the desktop notification only. The state of each check lives in `platform/.dev/watchdog/`.

```sh
platform/scripts/backup.sh restore <backup-dir>          # console: platform/.dev/ms.db (asks first)
```

`restore` first checks the integrity of the backup file and refuses a backup file that is empty or has no `agents` table. It refuses a symlinked `platform/.dev/ms.db`. It also refuses, with nothing changed, while the api job is loaded or a process holds `platform/.dev/ms.db`: stop the api job with `launchctl bootout gui/$(id -u)/com.market-signals.platform-api`, run the restore again, then run `MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up`. It keeps the current file and its WAL in a new `platform/.dev/.pre-restore-<timestamp>.XXXXXX/` folder, copies the backup file and checks its integrity. A failed copy names that folder, and a second `restore` from the same backup folder completes.

No command restores the files of the Node engine. If `data/settings.json` is lost, copy it from a backup folder by hand.

## Testing

Engine unit tests. They use a fixture database and fake provider binaries, assert the served page, and make no network calls. They include the golden-fixture replay and the engine side of the control-plane hook.

```sh
npm test
npm run verify            # packaging check + unit tests (+ console typecheck and Go tests when installed)
```

Node and npm are the toolchain. The `packageManager: bun` pin in package.json exists only so the dev-loops gate validation runner can pick a runtime for these same scripts.

The golden fixtures in [test/golden/](test/golden/README.md) record what the engine computes for fixed synthetic inputs: indicators, fills, sizing, halts and attribution. A port or refactor replays them. `node scripts/golden-fixtures.mjs` verifies the committed indicators, portfolio and strategies fixtures, and `--write` regenerates them. Go replays the portfolio fills (`platform/internal/fill`), the strategy resolution (`platform/internal/strategy`) and the ATR, RSI, EMA, MACD, Bollinger, VWAP, volume ratio, Supertrend, flip, ADX, resampling and higher-timeframe Supertrend indicators and the indicator summary (`platform/internal/indicator`). The monitor fixtures (`monitor.json`) are recorded and verified in Go: run `go test ./internal/monitor -run TestGoldenReplay` in `platform/`, with `-update` to re-record them.

Browser walkthrough of the engine dashboard: the settings modal with its tabs, the portfolio modal and the bot modal, at six viewports (four orientations and both sides of the 900 px breakpoint). This is dev-only. CI runs it as an opt-in matrix job when the served page changes.

```sh
npm i && npx playwright install webkit
npm run test:e2e
```

Go suite. Every test opens its own SQLite file under a temporary directory, so the suite needs no database service and no env file. CI runs the same command:

```sh
(cd platform && go test -race -count=1 ./...)
```

Console type check and unit tests:

```sh
(cd platform/web && pnpm install --frozen-lockfile && pnpm typecheck && pnpm test)
```

Console route smoke. CI runs it in the `console-e2e` job: it builds the console, starts an isolated Go API and worker on the database file `/tmp/ms-console-e2e.db`, seeds it with `platform/web/e2e/seed.sh` and runs `pnpm e2e`, which drives every page in WebKit at desktop and phone width, in light and dark, measures the layout of every page at nine widths from 320 to 2200 px and at two sizes of a phone in landscape, and of the Desk also with full data, and checks the component catalogue, the archive dialog, the keyboard control of the history tabs and three layouts: the run chart labels, the card gap on Runs and the version buttons. Next, `pnpm e2e:swing` checks the swing trade lines on the Desk, and `pnpm e2e:evaluation` checks the Evaluation page and the paper scorecard on the Strategies page. `pnpm e2e:settings` then checks the Settings page and the paper bot switches. It starts its own api for each scenario and needs `E2E_API_BIN`, the path of the built api. `pnpm e2e:login` checks the login form and the logout. It starts its own api and console for each scenario and also needs `E2E_API_BIN`. The job then runs `pnpm e2e:workflows`, the operator workflow scenarios. They need `E2E_WORKER_PID_FILE`, the file that holds the worker PID, because the last scenario stops the worker.

Site build. It renders `site/content/*.md` into `_site/` (gitignored).

```sh
npm i --no-save --no-package-lock marked@18.0.14
node scripts/build-site.mjs
```

## Engine reference

The engine reference lives in [docs/engine.md](docs/engine.md). The engine is end of life and gets no new features (https://github.com/mfittko/market-signals/issues/345). The reference covers:

- the decision cycle and the two signal kinds (supertrend flips and volume impulses),
- the dashboard on port 8787,
- per-combo bots, versioned strategies and the virtual CFD portfolio,
- trader memory,
- the four gates and their prompts,
- market-sentinel news and the NewsAPI.ai and GNews providers,
- provider configuration in `data/settings.json`, the verdict budget, the fallback provider and Pushover,
- opt-in live prediction (`TYPESAFE_API_KEY`, `predictionEnabled`, `/api/predict` and `/api/predictions`),
- the `data/` layout,
- the agent skills, backtesting and packaging.

## Roadmap

The milestones and their issues are public at https://github.com/mfittko/market-signals/milestones.

| Version | Goal |
|---|---|
| [v0.2.0](https://github.com/mfittko/market-signals/milestone/1) | Ship the advisory foundation (closed) |
| [v0.3.0](https://github.com/mfittko/market-signals/milestone/2) | Backups and foundations |
| [v0.4.0](https://github.com/mfittko/market-signals/milestone/12) | Go ledger and settings store |
| [v0.5.0](https://github.com/mfittko/market-signals/milestone/4) | Research foundation |
| [v0.6.0](https://github.com/mfittko/market-signals/milestone/9) | Go alert delivery, health and model gateway |
| [v0.7.0](https://github.com/mfittko/market-signals/milestone/7) | Console contracts |
| [v0.7.1](https://github.com/mfittko/market-signals/milestone/21) | Go on SQLite |
| [v0.8.0](https://github.com/mfittko/market-signals/milestone/13) | Go market data and scheduler |
| [v0.9.0](https://github.com/mfittko/market-signals/milestone/14) | Go news |
| [v0.10.0](https://github.com/mfittko/market-signals/milestone/15) | Go alert and bot cycles |
| [v0.11.0](https://github.com/mfittko/market-signals/milestone/16) | Go chat, predictions and store ownership |
| [v0.12.0](https://github.com/mfittko/market-signals/milestone/17) | Node cutover |
| [v0.13.0](https://github.com/mfittko/market-signals/milestone/8) | Research: entry ladder, exits and multi-week |
| [v0.14.0](https://github.com/mfittko/market-signals/milestone/3) | Alert quality: follow-through, metric rules and gates |
| [v0.15.0](https://github.com/mfittko/market-signals/milestone/11) | Shadow accounting |
| [v0.16.0](https://github.com/mfittko/market-signals/milestone/5) | Paper execution, opt-in |
| [v0.17.0](https://github.com/mfittko/market-signals/milestone/10) | EntryGuard and prediction shadow |
| [v0.18.0](https://github.com/mfittko/market-signals/milestone/18) | Predictions in bot decisions |
| [v0.19.0](https://github.com/mfittko/market-signals/milestone/19) | News and market-data extensions |
| [v0.20.0](https://github.com/mfittko/market-signals/milestone/20) | Operator console, admin CLI and research campaigns |

The Node engine is end of life. Most milestones from v0.4.0 to v0.12.0 move its work to Go, and v0.12.0 removes Node. The plan and the parity inventory are in https://github.com/mfittko/market-signals/issues/345.

The agent platform arrived in https://github.com/mfittko/market-signals/pull/232. The umbrella epic is https://github.com/mfittko/market-signals/issues/229.
