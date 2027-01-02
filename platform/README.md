# Agent control plane

The Go control plane runs every job that the [removed Node engine](../docs/engine.md) had.
[docs/job-owners.md](../docs/job-owners.md) describes the jobs. Agent runs only propose. The Go paper bot books
to the [Go paper ledger](#paper-ledger).

```
Go candle store ──bars──▶ Go paper bot ──▶ Go paper ledger
     │                    deterministic exits, fills, kill switch
     ▼
cycles, monitor, operator ──snapshot──▶ run queue ──claim (lease + fence)──▶ Go worker ──▶ runtime (mock | llm | claude-code)
                                            ▲  SQLite                                │
                                            └── run events, tool audit ◀── tool gateway (allowlist, budget, scope)
                                                                     │
                                                                     ▼
                                     Next.js console ◀── SSE ── durable event log
```

## Run it

Needs go, pnpm, jq, openssl and sqlite3. Do not pipe the launcher into another command.

```sh
cd platform
scripts/dev.sh up        # development stack on .dev/dev/ms.db: control plane :8081, worker, console :3000
scripts/smoke.sh         # end-to-end check, about 10 seconds
open http://127.0.0.1:3000
scripts/dev.sh down
```

### Two stacks

The development stack and the live stack run side by side. Each has its own SQLite file, run directory, env file
and ports. The two stacks share only the checkout rules below: the live command runs only in the main checkout,
and the development stack of every checkout uses the same ports.

| | Development | Live |
|---|---|---|
| Commands | `dev.sh up`, `down`, `status`, `logs` | `dev.sh run api\|worker\|web` (the launchd jobs from `switch-launchd.sh`) |
| Run directory (binaries, pid files, logs) | `platform/.dev/dev/` | `platform/.dev/` |
| Env file (mode 600, gitignored) | `platform/.dev/dev/env` | `platform/.dev/env` |
| SQLite file | `platform/.dev/dev/ms.db` | `platform/.dev/ms.db` |
| Control plane | `127.0.0.1:8081` | `127.0.0.1:8080` |
| Console | `127.0.0.1:3000` (`pnpm dev`) | `127.0.0.1:$MS_CONSOLE_PORT` (3737 by default) |

Each env file holds its own worker token and ingest token. `backup.sh` copies the live file `platform/.dev/ms.db`
only. `MS_RUN_DIR` overrides the run directory of both stacks, for tests.

The live-stack command `dev.sh run` runs only in the main checkout, which `switch-launchd.sh` finds the same way:
the checkout that holds the git directory. `dev.sh run` serves the live file `platform/.dev/ms.db` of the main
checkout, so a run from a worktree would start a second live stack on an empty file of its own. In a worktree it
refuses before it writes a file, and the message names the main checkout. A separate clone counts as its own main
checkout. The development commands work in every checkout.

Each checkout (the main checkout and its worktrees, or other clones) has its own run directory, env file and
development SQLite file. The checkouts share the ports 8081 and 3000, so one development stack runs at a time. In
the same checkout a second concurrent `dev.sh up` refuses at once with `another scripts/dev.sh up runs in this
checkout` and names the lock directory `.dev/dev/up.lock`; a killed run can leave that directory behind, so remove
it and run again. From another checkout, `dev.sh up` refuses before it builds anything, or fails once its own api
or console exits, when the other checkout's stack answers on port 8081 or 3000, and the message names the port:
stop that stack with `scripts/dev.sh down` there.

One control plane runs per SQLite file. At start the control plane takes an exclusive `flock` on the
symlink-resolved database path plus `.lock` and writes its pid, listen address and start time into that file. A
second control plane on the same file exits with code 1 before it binds a port, and its message names the file and
the holder. The OS releases the lock when the holder exits, also after `kill -9`. The lock is per file, so the two
stacks do not block each other.

At its start the control plane also compares `PRAGMA user_version` of the file with the number of its own migrations. A
failed deploy restores the old programs and leaves the database as it is, so the file can be newer than the program. The
control plane then starts, logs one warning and lists `schema_newer` in `degraded` of `/api/v1/health`. The console
shows its text, the watchdog pushes it after 10 minutes, and the copilot gets it with the data of the page. The condition
is gone after a control plane with the same or a newer schema version starts. Deploy the newer version again, or restore a
backup from before the deploy.

The status, the Desk, the chart of a bot, the candle keeper and the alert rules also read while other programs keep the disk
busy, so they read few pages of the file. The migrations 017 and 018 hold their indexes. An index with a condition or an
expression repeats the text of its query, so a change of the query needs a new index. `TestReadsTouchFewPages` counts the pages
of the status, the Desk, the chart and the keeper from an empty cache and fails above a limit. `candles_bar_idx` holds whole
bars, so the candles of a rule check come from it alone; its stored spreads are extra reads. The first start with these
migrations builds the indexes before the control plane answers. After a stop during file 018, the next start does only that
file again.

In the console:

1. Start a run. The "New research run" picker lists only LLM agents that have a strategy, so it stays empty
   on a stack without an LLM key. `scripts/smoke.sh` registers the private mock agent `smoke-mock` (instrument `SMOKE/TEST`, so no real agent is touched) and runs it. After
   that, start more mock runs through the API:
   `curl -XPOST http://127.0.0.1:3000/api/v1/runs -d '{"agentId":"smoke-mock","source":"demo"}'`. The `"source":"demo"` field uses
   the bundled fixture and does not read the candle store. `smoke-mock` has no stored candles, so the same request without `"source":"demo"` returns 503 with the stale-store error. To freeze what the store holds, register a mock agent on a kept instrument first. A run without `"source":"demo"` freezes the stored candles and the Go paper account.
2. The agent `get_prediction` tool and the console use the Go prediction service. `POST /api/v1/predict` requests a paid advisory prediction when the Go settings
   enable it. Each paid attempt checks the opt-in and the key in the Go settings again, so a change on the Settings page
   also stops the retries of a running request.
   With `reuse: true` (always used by the agent), a valid stored run saves that call.
   `GET /api/v1/predictions` reads stored history for one instrument and timeframe.
   Candles, charts, indicators and quotes come from the Go candle store (see Candle
   keeper). When the store has no fresh bars, the live route of an instrument page reads them from the price provider.
   The paper book comes from the Go paper account. The console reads the book at `GET /api/v1/portfolio` and the signal
   feed at `GET /api/v1/signals`. Every signal read uses the Go store. Each path
   below `/api/v1/engine/` answers 404. `test/engine-inventory.test.mjs` fails when the console or the Go code gets an
   engine call.
3. Open a run to see the audit trail: tool calls, model rounds, the proposal, the safety checks and the market data at the time.
   Each model round names the model and the provider endpoint (without credentials or query) that the gateway resolved for it.
4. Cancel a run from its page. A queued run stops at once. A running one stops at its next heartbeat.

The LLM agent and strategy coaching read the endpoint, model and key from the settings store on every model
call (see Settings store). Each development checkout has its own settings store in its
`platform/.dev/dev/ms.db`. A new store has no key. Enter the provider, the endpoint and the key on the console Settings
page. The console dev server never sees the key. Without a key the LLM agent's runs fail
with `model gateway: not_configured`, and the mock agent runs through `scripts/smoke.sh` or the API.

To open the console from another host name, list it in `MS_ALLOWED_ORIGINS` as comma-separated entries. The
default is `localhost:3000,127.0.0.1:3000`. Each entry is `host:port` (`console.lan:3000`) or an origin
(`http://console.lan:3000`). The control plane drops the scheme and any path, so both forms name the same host.
`dev.sh run api`, which the launchd jobs use, defaults `MS_ALLOWED_ORIGINS` to `localhost` and `127.0.0.1` on `MS_CONSOLE_PORT` (3737 by default) only, so a dev server on port 3000 is not trusted, when the variable is unset.

To open the launchd console over Tailscale and let push links reach it:

- Serve the console on the tailnet: `tailscale serve --bg --https=<port> http://127.0.0.1:3737`.
- Add the tailnet host to `MS_ALLOWED_ORIGINS` in the live env file and keep the loopback entries, for example
  `localhost:3737,127.0.0.1:3737,<host>.ts.net:<port>`. Restart the API job.
- Set `consoleUrl` to `https://<host>.ts.net:<port>` with `PATCH /api/v1/settings` (see [Settings store](#settings-store)),
  so push links open the console. The Settings page has no field for this key.
- When `<port>` is 443, write the host without a port in both places (`<host>.ts.net` and `https://<host>.ts.net`):
  a browser leaves the default port out of the `Origin` header.

The mock agent schedules a 15 second follow-up when the price comes from a forming candle. Start a mock run through the API without `"source":"demo"` to see
the run wait, release the worker and resume as a second attempt.

### Start a new copy

[deploy/README.md](deploy/README.md) describes how to run a copy with Docker or in a cluster.

The api starts in `platform/` and fills a database without instruments: it creates a paper account of 10,000 if none
exists, and adds the instruments of `config/candle-symbols.json`. It never changes a database that has an instrument. If
the list is missing or invalid, the api logs an error, writes nothing and still starts. Repair the file and restart the api.

A copy that takes over a Node paper book runs
`go run ./cmd/ledger-import --book <node book SQLite file> --db <new database file> --commit` before the first api start.
After that start, the account exists and keeps its own balance.

You supply the rest:

1. `MS_WORKER_TOKEN`, `MS_INGEST_TOKEN` and `MS_OPERATOR_TOKEN` in the env file. `dev.sh` creates only the first two.
2. `MS_LOGIN` and an authenticator, when the api listens on an address that is not loopback (see [Login](#login)).
3. A model provider with its key, on the Settings page. The provider `claude-code` needs no key. Pushover keys are optional.
   From then on, the alert filter makes paid calls for the watched pairs ([provider table](../docs/job-owners.md#alerts)).
4. The watched pairs, in the card "Signal alerts per instrument" on the Alerts page, which has a box for each timeframe
   of each instrument of OANDA, and a first strategy on the Strategies page. The pair of a bot has a box in step 5. You
   switch the signal alerts of an Alpaca instrument on with the box on its own page (see
   [Signal alerts of Alpaca](#signal-alerts-of-alpaca)).
   A new copy watches BCO/USD M5. The Desk shows only instruments with a bot or agent until you press "Show all instruments".
   The search box "Find an instrument" also finds an instrument without a bot or agent.
5. The first bot, with "Add bot" on the page Bots, and an agent, with "Add agent for M5" in
   the card "Agents" on the page of an instrument. Both start switched off. Before you switch the bot on, choose its
   strategy and tick "Signal alerts" in its row.
6. The switch for paid bot decisions, "Switch on" beside "Paid decisions" on the page Bots. It is off by default
   and asks for the operator token.

No further switch starts the jobs. With a restored store, read
[A restored or copied store](../docs/job-owners.md#a-restored-or-copied-store) before the first start.

### Login

`MS_LOGIN=<name>:<password>` makes the api ask for a name, a password and a code. The code comes from an authenticator, an
app that shows a new code of six digits every 30 seconds. No setting turns the code off. One copy has one login. While
`MS_LOGIN` is unset or empty, the api asks for none and refuses to start on an address that is not loopback (`MS_API_ADDR`,
`-addr`). When a session is missing or ends, the console shows only a login page. After the login, the same address opens
again. The Settings page has a "Log out" button.

`scripts/dev.sh` passes `MS_LOGIN` to the api, but not to the worker or the console.

- Create a password with `openssl rand -hex 16`. Add the line `MS_LOGIN=<name>:<password>` to the env file of the stack
  and restart the api. The name has 1 to 40 characters of `a-z`, `0-9`, `.`, `_` and `-`, and `local` is not allowed. The
  password has at least 16 characters. The shell reads the env file, so put a value with other characters in single
  quotes. The api refuses to start with an invalid value.
- Set up the authenticator before the first login, as described [below](#set-up-the-authenticator).
- Log in with `POST /api/v1/session`. It returns `{"login": true, "user": "<name>"}`, or 404 while no login is configured.
  The answer sets the cookie `ms_session`, which is valid for 30 days and survives an api restart. This stores it in the
  file `ms-cookie` and reads the settings with it. curl reads the body from the terminal, so the password does not reach
  the shell history. Type `{"user": "<name>", "password": "<password>", "code": "<code>"}`, press Enter and then Ctrl-D:

  ```sh
  curl -c ms-cookie -d @- http://127.0.0.1:8081/api/v1/session
  curl -b ms-cookie http://127.0.0.1:8081/api/v1/settings
  ```

- `GET /api/v1/session` returns the user name and whether a login is configured: `{"login": true, "user": "<name>"}`.
  Without a login it returns `{"login": false, "user": "local"}`.
- `DELETE /api/v1/session` logs out one browser by removing its cookie. It returns `{"ok": true}`.
- To end all sessions, set a new password and restart the api. The authenticator stays. A new authenticator and a new
  recovery code also end all sessions.
- To remove the login, delete the line and restart the api. The api must then listen on loopback. It does not read the
  authenticator then.

A request without a valid session gets 401 with the code `login_required`, also for an unknown path. A wrong name, password
or code gets 401 with `login_failed`, and the api logs one warning without the entered values. The answer does not say which
value is wrong.

#### Set up the authenticator

1. Create a recovery code on the machine of the api. This works while the api runs and while it is stopped. In a container,
   see [Create a recovery code](deploy/README.md#create-a-recovery-code). In a checkout, run this in `platform/`. The name is
   the one of `MS_LOGIN`:

   ```sh
   go run ./cmd/api -db <database file> -recovery-code <name>
   ```

   The command prints 16 characters: letters and the digits 2 to 7. It also removes the present authenticator and ends all sessions.
2. Log in on the phone with the name, the password and the recovery code in the field "Code". Small letters, spaces and
   dashes do not matter.
3. Press "Open the authenticator". When no app opens, or when the authenticator is on another device, enter the key there as
   text. The type is "time-based".
4. Write the next recovery code down. Do not take a screenshot.
5. Enter the first code of the authenticator and press "Finish the setup". This browser is then logged in, and the old
   authenticator, the used recovery code and all other sessions stop working.

Steps 2 to 4 change nothing. When the page closes before step 5, log in with the same recovery code again. It shows the same
key until the api restarts, and then a new key. After a restart, reload the page, log in with the recovery code again and
replace the entry in the app. When the connection fails in step 5, reload the page and log in with the name, the password and
the next code of the new authenticator; when this is refused, the setup is not complete, so log in with the same recovery code
again. When you lost the next recovery code, run the command and set up again.

Each time a recovery code opens the setup, the api logs the warning "the setup of an authenticator was opened". When you did
not open the setup, run the command and set up again. Set a new password as well, which ends all sessions: a stranger
who opened a setup knows the password. Until the api restarts, an open setup keeps its key. A person who saw the key
before you therefore keeps access when you finish that setup.

- Lost phone: log in with your recovery code and set up the new phone. Without the recovery code, run the command first.
- Stolen phone: run the command first. Then restart the api, which ends an open voice session. Then set up a new phone.
- A code works once. The api takes the present code, the one before and the one after. For logins on two devices in the same
  30 seconds, wait for the next code.
- After 10 wrong codes with the right password within 24 hours, each further code gets 429 with `login_limited`, and
  `Retry-After` holds the seconds until 24 hours after the first wrong one. Open sessions and the recovery code still work.
  A wrong name or password does not count. When you did not enter these codes yourself, somebody knows the password: set a
  new one.
- The clocks of the server and the phone must be right to about 30 seconds. With a wrong clock no code works, also not the
  first one of a setup. Correct the clock first.
- The database and its backups hold the key of the authenticator and the session key as plain text, and the recovery code only
  as a hash value. The session key signs the sessions together with the password.

With `POST /api/v1/session`, a recovery code in `code` returns `setup` with `secret`, `link` and `recoveryCode`, and no
cookie. The same body with the first code in `newCode` completes the setup.

#### Ways without the authenticator

- The routes below `/api/v1/operator/` and the two routes for engine events need their token and no session.
- The routes below `/api/v1/runtime/` need the token of the worker and a direct call from the same machine. A request through
  the console or from another machine gets 404.
- `GET /api/v1/health` without a session returns only `ok` and `build`. A direct call from the same machine without a proxy
  header gets the full answer, because the watchdog needs it.
- Who can open a shell on the machine or read the database file needs no login.

Known limits:

- A logout removes the cookie from one browser only. A copied cookie works until its 30 days end or until all sessions end.
- An open event stream ends at most 15 seconds after its session.
- An open [voice session](#voice-conversation) is the exception. It continues after the end of its login until it ends, at
  most 10 minutes after its start, or until a restart of the api. In that time it still answers questions and can switch an
  alert rule or store an inactive draft.
- A false login page can catch the password and a fresh code. Check the address before you log in.
- The browser also sends the cookie to other programs on the same host name with another port. Give a public copy its own
  host name.
- The origin check of the api compares the host and the port and ignores the scheme. An
  [ingress](deploy/README.md#open-a-copy) must therefore redirect HTTP to HTTPS.
- When a session ends while you type in the console, the login loses the text. This can happen once in 30 days.
- The api does not limit attempts with a wrong name or password, because it cannot tell a stranger from you.
- `scripts/smoke.sh` does not work on a stack with a login.

## Engine events

`POST /api/v1/events` takes an engine event, one immutable snapshot, and `POST /api/v1/events/{key}/legacy` takes the
decision that belongs to it. The Node engine sent both until its removal. Now only `scripts/smoke.sh` and
`web/e2e/seed.sh` send them, to create runs. The console shows whether the agent agreed with the decision.

An engine event is late when Go receives it more than 2 bars after its bar closed: `asOf` names the newest complete
bar by its open time, so the event is late once the receive time is past `asOf` + 3 bar durations. The rule is the
same for flips, impulses and reviews. A null or unparsable `asOf`, or a granularity that is not `M<n>` or `H<n>`, is
never late. Go stores `late: true` and `lagMs` only for late events. It measures whole milliseconds from bar close
to receipt before enrichment. The queue writes `taken_at` after enrichment. A late event enqueues no agent run
and returns 202 with `runs` null. Health counts late engine events of the last 24 hours in
`stats.lateEvents24h`.

Go ignores producer values for `late` and `lagMs` and hashes the producer payload before enrichment. A known
event key sent again with the same producer payload returns the first delivery's runs; a different producer payload
answers 409. Position monitor wakes re-ingest their key with a fresh price, so their replays skip the digest check.

## Guarantees and where they are tested

| Guarantee | Test |
|---|---|
| Same event key enqueues nothing new; snapshot and runs commit together | `queue_test.go` ingest idempotency |
| A late engine event is stored with `late: true` and enqueues no run; the limit is 3 bars after `asOf` | `api_test.go` `TestLateEngineEventIsStoredWithoutRuns`, `TestLateEventBoundaryIsThreeBars` |
| A known engine key with another producer payload answers 409; a wake replay keeps its first runs | `api_test.go` `TestChangedEnginePayloadAnswers409`, `ingest_test.go` `TestIngestMonitorReplayWithAnotherPayloadKeepsTheFirstRuns` |
| Snapshots cannot be updated or deleted | `queue_test.go` immutability |
| Concurrent workers never claim the same run | `queue_test.go` concurrent claims |
| A worker that lost its lease cannot complete, heartbeat or overwrite | `queue_test.go`, `runtime_test.go` reassigned worker |
| Duplicate completion is a no-op | `queue_test.go` duplicate completion |
| An agent's `leaseSeconds` budget sets the lease at claim and heartbeat; without it the lease is 30 s | `queue_test.go` agent lease, `runtime_test.go` short lease |
| A taken port fails before any reaper, alert dispatcher, candle keeper, monitor, pullback, strategy review or Alpaca pass; shutdown ends open streams, lets in-flight requests finish and stops the loops before the pool closes | `cmd/api/main_test.go`, `api_test.go` stop streams |
| Cancel discards a racing completion and leaves no proposal | `queue_test.go`, `runtime_test.go` cancel |
| Tool allowlist and budget are enforced at execution, every denial audited | `queue_test.go`, `api_test.go` |
| Instrument scope comes from the snapshot and ignores model arguments | `api_test.go` |
| Forming candles never reach an agent | `api_test.go` |
| With a login, every registered route except the login, health and the token routes answers 401 without a session | `api/login_test.go` `TestEveryRouteWithoutASessionNeedsALogin` |
| The password alone opens and signs no session, a code works once, and 10 wrong codes in 24 hours stop further codes | `api/factor_test.go` |
| Each worker route answers only a direct call from the same machine | `api/factor_test.go` `TestEachRuntimeRouteAnswersOnlyADirectLocalCall` |
| Failure, malformed output, exhausted attempts and expiry all end in a recorded hold | `queue_test.go`, `runtime_test.go` |
| An invalid proposal (wrong-side stop, halted, stale, foreign position) is rejected and stays uncommitted | `domain/decision_test.go`, `queue_test.go` |
| Timed follow-up releases the worker and resumes with a fresh attempt | `queue_test.go` |
| A settings write with an unknown key, a wrong type or a path is refused and stores nothing; secrets read masked | `settings/store_test.go`, `api/settings_test.go` |
| An api start and the history import keep the Go settings, strategies and memories | `cmd/api/main_test.go` `TestStartIgnoresALegacySettingsFile`, `legacy/import_test.go` `TestImportKeepsGoStrategiesAndMemories` |
| An enabled `bot.bots` entry without its watcher pair, and the removal of a watched pair of an enabled flat bot, are refused in the write transaction; `botModelCalls` changes only through its operator route | `settings/store_test.go`, `api/settings_test.go` |
| No request of the Alpaca client leaves for another address than the test system, also after a redirect, and no tracked file holds the address of real orders | `alpaca/client_test.go` |
| An Alpaca key is stored only after the test system accepted it and the operator confirmed its account | `api/alpaca_test.go` |
| Without a connected Alpaca account, the watch loop sends no request and stores nothing | `alpaca/loop_test.go` `TestWithoutAnAccountTheLoopReadsOnlyTheSettings` |
| Without a key, no request asks Alpaca for prices, and health shows no new fault | `api/sources_test.go` `TestAnInstallationWithoutAKeySendsNothing` |
| Only an active US stock or fund that Alpaca confirmed is stored, and at most 16 beside the first funds, which keeps the request limit | `api/tickers_test.go` `TestOnlyAnActiveStockOrFundIsStored`, `TestTheLimitOfAddedMarketsHoldsForTwoRequestsAtOnce`, `TestTwentyAlpacaMarketsKeepTheRequestLimit` |
| A symbol that is used again after a removal shows no bar and no price of the old instrument | `api/tickers_test.go` `TestASymbolThatIsUsedAgainShowsNothingOfTheOldMarket` |
| A slow new source never delays the next sweep of `oanda`, and each of its pairs gets its turn | `marketdata/keeper_session_test.go` `TestSlowNewSourcesNeverHoldUpOanda` |
| A split stores no bar on the new price basis and closes no position, also after a restart; a real jump reaches the stop after its session | `cmd/api/main_test.go` `TestOnlyARealJumpReachesTheStopOfAPosition`, `marketdata/keeper_session_test.go` `TestASplitStoresNoBarOnTheNewBasis` |
| The removal of an instrument closes its open position once, deletes its bars and signals together or not at all, and a running sweep brings nothing back | `api/remove_test.go`, `marketdata/candles_test.go` `TestABarOfANewSourceNeedsItsInstrument` |
| No step of OANDA, prediction or agent run starts for a fund, also with an entry of an older store | `recordedday/new_source_test.go` `TestAWatchedFundStartsNoStepOfOanda`, `api/paper_bot_test.go` `TestBotHookStartsNothingForAFund`, `api/alpaca_bot_test.go` `TestABotOnAFundAndOnAStockDecidesAndBooks` |
| Only a watched `ALP/` pair in M5, M15 or M30 gets a paper bot | `settings/store_test.go` `TestOnlyAWatchedPairOfAlpacaFromM5ToM30GetsABotAndNoneIsTheDefault` |
| A paper bot of Alpaca decides nothing on the last bar of a session, asks no model from 80% of the daily budget on, and keeps its stop | `api/alpaca_bot_test.go` `TestABotDecidesNothingOnTheLastBarOfASession`, `TestTheBotsOfAlpacaStopAtTheirPartOfTheBudget` |
| Three open positions of Alpaca block no position of OANDA, and the reverse | `ledger/ledger_test.go` `TestThePositionsOfOandaAndAlpacaDoNotBlockEachOther` |
| 20 Alpaca flips with a slow model delay no message and no bot of OANDA, in this cycle, in the next one and after a stop, and failed calls leave the filter and the bots of OANDA open | `cmd/api/alpaca_signals_test.go` `TestTwentySlowFlipsOfAlpacaDelayNothingOfOanda`, `TestFailedCallsOfAlpacaLeaveTheFilterAndTheBotsOfOandaOpen` |
| At most 20 Alpaca pairs are watched, also when two requests come at once | `api/sources_test.go` `TestTheSettingsRouteLimitsTheWatchedPairsOfAlpaca` |
| A flip of the last bar of a session gives one message after the close and none in the next session | `alert/alpaca_flips_test.go` `TestAFlipOfTheLastBarOfASessionIsNoNewsInTheNextOne` |
| A difference between our record and the Alpaca account stores one stop and one message, also after a restart, and causes no trade | `alpaca/loop_test.go` `TestEachDifferenceStoresOneStopAndOneMessage`, `TestACrashDuringTheComparisonLosesAndDoublesNothing` |
| A stored Alpaca order is placed once, also after a crash at any point, a late arrival or a restore | `alpaca/send_test.go` `TestACrashNeverDoublesOrLosesTheOrder`, `TestAnOrderThatArrivesLateIsNotDoubled`, `TestOneAccountGetsOneTestOrder` |
| No Alpaca order leaves during a stop or a difference, after an incomplete round, for another or a blocked account, after a disconnect or after its last time | `alpaca/send_test.go` `TestAnOrderWaitsForEachCondition`, `TestAChangeDirectlyBeforeTheOrderStopsIt`, `TestNoOrderLeavesWhileTheDifferenceChanges`, `TestNoOrderLeavesForAnotherAccount`, `TestAnOrderDoesNotLeaveAfterItsLastTime` |
| The route of the Alpaca test order stores nothing without the operator token, without a connected account or during a stop, and no field of a request changes the order | `api/alpaca_test.go` `TestTheTestOrderNeedsATokenAnAccountAndNoStop`, `TestNoRequestChangesTheTestOrder` |
| A failed ledger operation writes nothing | `ledger/ledger_test.go` `TestInjectedErrorLeavesLedgerUnchanged` |
| A repeated ledger idempotency key books nothing twice; a key reused for another position is refused | `ledger/ledger_test.go` `TestSameKeyBooksOnce`, `TestKeyBoundToTarget` |
| A second close of a position is refused by the UNIQUE key and leaves one trade | `ledger/ledger_test.go` `TestSecondCloseRefusedByUniqueKey` |
| A stop touched in a bar between two evaluations fills at that bar's time and price | `ledger/replay_test.go` `TestReplayFillsTheBarBetweenEvaluations` |
| After a restart the stored last judged bar survives; no completed bar is skipped or judged twice | `ledger/replay_test.go` `TestReplayAfterRestart` |
| Importing the Node paper book gives the same cash, equity and open positions, or the report lists each difference (refused, missing, extra or mismatched position, cash, equity) | `ledger/nodebook_test.go` `TestImportNodeReconciles`, `TestImportNodeRefusesNoStop`, `TestImportNodeRefusesTargetNotBeyondEntry`, `TestImportNodeShowsExistingAccountDifferences`, `TestImportNodeDebitsMarginIntoExistingAccount`, `TestImportNodeRefusesMarginAboveCash`, `TestImportNodeRefusesNewPositionIntoHaltedAccount`, `TestNodeBookReadAndRefusals` |
| A dry-run Node book import changes nothing; a second import books nothing new | `ledger/nodebook_test.go` `TestImportNodeDryRunChangesNothing`, `TestImportNodeTwiceBooksNothingNew` |

Run everything:

```sh
(cd platform && go test -p 1 -race -count=1 -timeout 15m ./...)   # every test opens its own SQLite file
```

The Go tests need no database service and no env file. Each test opens a migrated SQLite file under its own
temporary directory. The env files hold only the worker and ingest tokens. The commands find their SQLite file
through `-db` or `MS_DB_PATH`, and `scripts/dev.sh` passes `MS_DB_PATH` to the api.

## Deliberate simplifications

| Epic text | Prototype |
|---|---|
| Chi, pgx, sqlc | stdlib `net/http`, `database/sql` with `modernc.org/sqlite`, hand-written SQL |
| WebSocket | Server-Sent Events over the durable event log, resumable with `Last-Event-ID`. Only the [voice conversation](#voice-conversation) uses a WebSocket |
| Tailwind, shadcn, TanStack Query | plain CSS and `fetch` |
| Awaiting approval state | present in the schema, unused because nothing executes |
| Pi runtime | not built; see the spike findings |
| Checkpoint and resume | reported as unsupported; an interrupted attempt is recorded and a bounded replacement starts fresh |
| Auth | loopback only without a [login](#login), one login with an authenticator per copy, bearer tokens for worker, engine event and operator endpoints, origin guard on browser writes |
| Go port of the portfolio engine | the Go paper ledger is built; see [Paper ledger](#paper-ledger) |

## Console contract

Every `/api/v1` response carries the header `X-MS-Contract: 1`. The console checks the desk, run detail, cancel,
evaluation, shadow comparison, strategy reviews and alert rule list responses at runtime with the Zod schemas in `web/lib/contract.ts`, and the types of those shapes are
inferred from the schemas. A successful response with another or no contract version, a body that is not JSON, a missing
required field, or an unknown run status, agent runtime, `validation.committed`, alert rule `state` or alert rule
`mode` value shows a compatibility error that names the path. The recovery is to rebuild and restart the
console and the api from one commit.
Unknown extra fields and unknown display values such as `comparison` pass. Raise the version in `server.go`
and in `contract.ts` together when a response shape changes incompatibly. The Desk also checks the swing trades
response there, but a failed check shows "Swing trades unavailable: the console cannot load them." without
the path. Endpoints not named in this section are still read unchecked.

OpenAPI and generated clients are not adopted. The console and the api build and deploy from one commit, so
hand-written schemas for the checked shapes cost less than a spec file, a generator and a build step. Revisit
this when a second consumer of the api appears or the checked shapes outgrow `contract.ts`.

The console reads its language from `ms-language` in the browser storage. A missing or unknown value means English, and
Settings has no choice of a language yet. [languages.md](docs/languages.md) describes the fixed words and how to add a text.

## Check a change of the console

Each change of a console page meets this standard, phones that are held sideways included.

1. The layout check in `web/e2e/smoke.e2e.mjs` passes. It measures each page at the widths 320, 390, 559, 768, 901,
   1001, 1440, 1600 and 2200 px with a height of 900 px, and at 844 by 340 and 667 by 320 px, the sizes of a phone in
   landscape. It reports a page that scrolls sideways, a name that is cut off, controls that overlap, and a chart that
   does not fit on the screen together with its toolbar.
2. A person or an agent looks at images of each changed page from the running console, at 390 by 844, 844 by 340,
   1440 by 900 and 1728 by 1000 px, in light and dark.
3. The sizes hold in each design:
   - No text is smaller than 12 px, also in a chart and in a tooltip. `web/lib/contrast.test.mjs` reads each text size.
   - Buttons, tabs, selects, text fields and the title lines of folded sections are at least 40 px high. The search box,
     the market and size buttons, the select and the star of a list row of the Desk, the tabs of Settings, the links of
     the menu and the row "Paper bots" and "Strategies" are at least 44 px high, and the title lines of raw data (`.json`) at least 24 px. The smoke test measures
     them. Text areas, checkboxes, links in the text, buttons that look like a link and the row buttons in the table of
     versions have no smallest height. The star of a tile keeps its own smallest size of 28 by 28 px. In the view "Slim" of
     the Desk "Split", the lines and stars are 28 and 27 px high from 900 px of page width on. Below this width the star of
     each of its tiles has 44 by 44 px.
   - Something that can be pressed is never a pill. In Standard, the bot link and the label "Signal alerts" on the
     instrument page have the corner `--radius`. The bot mark inside a Desk tile or a list row may be round, because the
     mark is only a part of the larger link.
   - A design in `web/app/designs.css` may replace these tokens of `web/app/globals.css`: the colours, the type
     families, `--radius`, `--radius-card`, `--fs-small`, `--menu` and `--price-row`. `--menu` always equals the height of
     the menu in one row, because the copilot beside the page starts there. `--price-row` is the smallest height of the
     price row of a Desk tile. A design with a larger price sets it to the measured height of the row with a price, so that
     nothing moves when the price arrives. A design may also set its own text sizes from 12 px up. It sets no height of a
     control.

A landscape phone is a screen that is at most 500 px high and at least 560 px wide. These places hold the
limits: the media query for landscape phones near the end of `web/app/globals.css`, the query of the login page (`.login`)
in the same file, the query of the bot table in the same file (only the height), the query of `.split-list` and `.split-side` in the same
file (only the height), the query of `.chart-wait` and the bot table in the block for wide screens in the same file (only
the height), `landscapeHeight` in `web/components/EquityChart.tsx`, and the query in `onPhone` in `web/app/strategies/page.tsx`.
The copilot repeats only the height: in `beside` in `web/components/Copilot.tsx`, in the two queries for `.copilot` in
`web/app/globals.css`, and in the query for `.copilot-button` in `web/app/designs.css`.

## The Desk "Split"

"Desk" in Settings, tab "Theme", chooses between the present Desk, "Standard", and a Desk with categories and one list,
"Split (in test)". The browser keeps the choice as `ms-desk` with the value `split`. Without this value, or with blocked
storage, "Standard" shows. `web/components/DeskSplit.tsx` draws the list from the reads of `web/app/page.tsx`, and
`web/lib/desk-order.ts` holds its order, groups, short names and search.

After a failed read of `/desk`, "Standard" and "Split" keep their instruments. The error then has a line of its own with the
time of the last good read: "Signals and closed trades are from 15:26." It names only these values, because the prices, the
candles and the positions have reads of their own and can be newer. Without an earlier good read, the line is absent. During
a lost connection, the system status replaces this error and names no time. The next good read removes the error.

"All instruments" shows each instrument once, in the first section that fits:

1. "Needs you": an open paper position, an agent position that needs attention, "Price data stopped", a paused bot.
2. "New signals, last hour", the newest first. A signal is new for one hour after the start of its bar, whatever its verdict.
3. "Your instruments": the favourites in their order, then the others with a bot or an active agent.
4. One section for each category. Its heading also counts the instruments of the category that stand above it.

- When more than three instruments have only "Price data stopped" as a reason, they stay in their other sections, and one line in
  "Needs you" stands for all of them.
- A position whose instrument is not in the list stands in "Needs you" with a link of its own.
- "Nothing needs you." shows only when the last reads of the instruments, the health, both kinds of positions and the bots
  were good, the connection is there and the system status has no fault. After a failed read of the health, the last known
  price faults stay.
- The box "Mine" limits each category to the favourites and to instruments with a bot, an active agent, an open paper
  position or an agent position that needs attention. For the copilot it is the filter "Only with a bot or agent".
- A [search](#search-for-an-instrument) covers all instruments, also by category and group. Enter waits for the answer of the
  api or its failure, at most 2 seconds, and then opens the first match. Any click on the page ends this wait.
- An OANDA price or an Alpaca trade that is more than 15 minutes old is grey and shows its weekday and time. The
  last price of a [closed market](#price-sources) looks the same.
- From 1180 px of page width, without the copilot, the categories stand beside the list. A narrower page has a select. Below
  700 px the facts of an instrument stand below its name.

The head chooses between four views of the same list. `DISPLAYS` in `DeskSplit.tsx` holds them, one component draws an
instrument in each of them, and the classes `.slim`, `.rows`, `.small-tiles` and `.big-tiles` in `web/app/globals.css`
arrange its parts:

| View | Shows | Height of a line or a tile |
|---|---|---|
| Slim | No candles. As many columns of at least 520 px as fit, two at 1440 px. During a search the columns fill line by line, so that a late match moves no instrument. | 28 px, and at least 44 px below 900 px of page width |
| Rows | 72 candles between the facts and the price, or below the name under 700 px of page width | At least 66 px. From 700 px of page width on a screen of at most 500 px of height, at least 48 px. |
| Small tiles | 48 candles, the price and the marks. Five tiles in a line at 1440 px, two on an upright phone. | From 118 px on in the design Standard, the chart at least 48 px |
| Big tiles | 96 candles and each fact with its name, also closed trades and the agents that are off. Three tiles in a line at 1440 px, one on an upright phone. | The chart has at least 120 px, and 76 px from 700 px of page width on a screen of at most 500 px of height. |

- "Rows" shows first. The browser keeps the view as `ms-desk-view`, apart from `ms-desk-size` of "Standard". An unknown value
  and blocked storage also give "Rows".
- From 1100 px of page width the views are buttons, and below it a select with the label "View". From 700 to 799 px the
  label is hidden and stays the name for screen readers.
- "Candles" holds for "Standard" and "Split" (`ms-desk-gran`). In "Rows" and both tile views, a click and Enter in the search
  open the instrument in this timeframe. "Slim" has no "Candles", and its links name no timeframe. The timeframe of a paused
  bot comes first.
- Only a row or a tile at most 200 px outside the screen asks for candles. `MiniCandles` keeps the newest 96 bars of an answer
  and the last refusal for the page, so a change of the view within 29 seconds sends no request for an instrument with a
  stored answer or refusal. In "Split", a chart also waits for a read that still runs and started less than 29 seconds ago. A
  tile of "Standard" that returns to the screen during its read asks anew. A row of "Rows" and a tile ask with `tile=1` and follow the rules of a tile of "Standard", also for
  the 4 places and the reuse of bars. A row or a tile without the chosen timeframe asks again only when it starts anew, for
  example after a change of the view, and its refusal is more than 29 seconds old.
- A small tile shows each state of "Needs you" that is true, in the order of that section. Without one it shows the first that
  is true: a new signal, the bot, an older signal. Its title names each other fact. `marksOf` in `web/lib/desk-order.ts` decides.
- The tiles of "Needs you" have their own lines. All other sections share one grid, and the heading of a section stands above
  its first tile, also in the middle of a line. A position without its instrument and the line for more than three stopped
  prices are lines above the tiles.
- The tiles in one line have the same height. During a search each tile keeps its own height, so that a late match at the end
  neither moves nor resizes a tile that already shows.
- Only a big tile shows the values of the candle below the pointer.
- Each row and each tile has its final size before its price is known. In "Rows" below 700 px of page width, the chart always
  leaves room at its right side for the time of an old price and for "Market closed" in two lines. In both tile views the
  price and its time have a line of their own, and the marks stand below it. "Slim" keeps the room for a price with its time.
  Only a price with an unusual number of digits can take more room.

Each view stays calm while the operator uses it:

- New values show at once. The order, the sections and the members of "Mine" rest while the pointer is over the list, while a
  finger touches the page, and for 3 seconds after the last key, touch or scroll, or after the pointer leaves the list.
- While a new order waits, "3 need you" already has the new number, and the head shows "Update the order". The new order comes
  with this button, when the rest ends, or with a search or a choice of category, "Mine" or view. A pointer that stays over the
  list holds the order without a limit. A changed star also waits. The button takes the room of the number of bars and, below
  900 px of page width, of the words "Candles" and "View", so that the head gets no new row.
- The order can rest only after the first answer of each read, so that a fault or a position is not missing after a load.
- "Nothing needs you." goes away at once when it is no longer true, and its room stays, so that no row moves. A new text waits
  for the end of the rest. Only a text such as "Positions could not be read" shows at once, and at the top of the page the rows
  move once for it.
- When the page changes around the list, or a row changes its height, the first visible instrument keeps its place on the
  screen, except at the top of the page.
- The way back from the page of an instrument leads to the same category, "Mine" and place. This is only in the memory of the
  page, so a reload shows "All instruments". It also holds after a detour from the instrument over another page to the Desk.

`keepOrder` in `web/lib/desk-order.ts` joins the resting order with the new values, and `Anchor` in `DeskSplit.tsx` keeps the
place and the focus. `keep` keeps the place when a row changes its height without an update of the list.

A new commodity or index needs its group in `GROUPS` in `web/lib/desk-order.ts`. A unit test compares the groups with
`config/candle-symbols.json`.

## Search for an instrument

The box "Find an instrument" finds an instrument by its symbol, its name and the other words that people use for it, in
English and German. "Öl", "cable", "Rohstoffe" and "iphone" each find their instruments. The package `internal/search` holds
the rules, and `internal/search/metadata.json` holds the words. This file is part of the program, so a new version brings a
changed list to each installation. Rules, signals, bots, agents and orders read none of these words.

Each instrument of `config/candle-symbols.json` and each first fund needs an entry in `metadata.json`, which a unit test
checks. The file also has 32 well-known stocks. Their words count on the Desk as soon as the stock is added, and in
the field ["Ticker or company name"](#find-a-stock-or-fund-by-its-name) also before that. The key is the ticker, or the symbol
of an instrument of OANDA. Each field can be empty:

| Field | Content |
|---|---|
| `aliases` | Other names, for example crude, Rohöl |
| `products` | Products and brands, for example iPhone |
| `group` | Group of a commodity or an index, for example Oil |
| `sector`, `country` | Sector of a stock, and country |
| `themes` | Topics, for example OPEC, inflation |

The groups, the 11 sectors, the countries and the markets are fixed values with German words in `internal/search/search.go`.

- Each typed word must begin a word of a field. It can also begin a whole symbol, name or other name without its spaces, for
  example "eurusd" or "sp500". A match inside a word does not count.
- Upper and lower case are the same, and accents are ignored. "Öl", "oel" and "ol" find the same. `&`, `.` and an apostrophe
  are left out, and each other sign separates words.
- The prefix `ALP` and the addition "(AAPL, Alpaca, one exchange)" of a stored name are not searched. The kind of the share at
  the end of a name, for example "Class A Common Stock" or "Ordinary Shares", is also not searched and does not count for the
  length of the name. An addition to the shares, "of Beneficial Interest" or ", each representing ...", is left out with it.
  The api also leaves out these words at the end of the typed text when other words stand before them, so the full name
  "Apple Inc. Common Stock" finds Apple.
  The matches that the Desk itself finds follow the same rule for the kind of the share. "comm" then finds the commodities
  and not each company.

Each typed word counts with the best weight that it reaches, and the sum decides the order:

| Match | Weight |
|---|---|
| The whole ticker, the whole symbol, or its part before the slash | 100 |
| Start of one of these | 80 |
| Name | 70 |
| Other name, or the name of a fund | 60 |
| Product | 50 |
| Market, group, sector, country, or the part of the symbol after the slash | 40 |
| Theme | 30 |

From weight 70 down, a whole typed word adds 5, and a match at the start of the field adds 3. With equal sums a fund comes
last, then the shorter name comes first, then the symbol from A to Z. The weights are constants in `internal/search/search.go`.

`GET /api/v1/search?q=` answers `symbols`, the matching symbols in this order. An empty text and a text above 60 characters are
refused with `400` and `invalid_query`. To recover, type 1 to 60 characters. The route needs the login when one is configured.
The answer also holds hidden instruments, and the Desk leaves them out (see [Hidden instruments](#hidden-instruments)).

`web/lib/instrument-search.ts` runs the box for both layouts of the Desk, so that no instrument moves under the finger:

1. 200 ms after the last change of the text, the box sends the request. The list stays as it is for at most 300 ms more.
2. With an answer in this time, the list changes once. The matches of the api come first, then the matches that only the Desk
   itself finds, for example a part inside a word. In "Standard" the favourites keep their own section.
3. Without an answer in this time, the matches of the Desk show. A later answer adds its other matches at the end, in
   "Standard" at the end of each section. When other instruments show and no favourite does, the section "Favourites" then
   appears below them. A later change of the favourites or of the prices does not move the section.
4. After a failure or 2 seconds without an answer, the matches of the Desk stay, and the line above them also says "Other words
   could not be searched."

`web/components/InstrumentSearch.tsx` uses the same search for the field "Instrument" of "Add bot" and of the strategy wizard.

"No instrument matches." shows only after the answer or the failure. A text above 60 characters causes no request.

## Import the legacy history

`go run ./cmd/import` copies legacy history and the bot map into the platform SQLite store in one transaction. It
changes no settings, strategies and memories, because Go owns them.
Use disposable SQLite files for verification. Pass the engine copy with `-sqlite`, the bot settings with
`-settings` and the destination with `-db` or `MS_DB_PATH`. Stop the api first. The importer takes the stack
lock even for a dry run. The default dry run rolls back imported rows and records the report in `import_runs`.
The importer refuses stores with triggers on `import_runs` because writing the report could change other rows.

Before rollback, each reported table gets row counts, SHA-256 checksums of the mapped columns and UTC time
ranges. For large histories, allow 32 bytes per row hash, the text of the row key and allocation overhead for the
source, the original destination and the staged destination. A failed content check names each differing row by its key
and never prints row content. The text report prints the first 20 keys per table, `-json` prints all of them, and
`import_runs` stores only the counts. A dry run also fails when a Node table holds a column that the import does not
know. The import leaves out predictions of the provider `local` and notes their number. The column check ignores
`predictions.detail` when only these predictions hold a value in it. The content check compares the JSON columns
`context` and `snapshot` by content. It allows unchanged destination-only history. For prompts and
observations it also tracks keys and projected hashes to report retained activation and first sightings separately.
Provider state preserves higher spend and later disable windows. A full dry run compares starting balances and cash in
account units. `-news` limits the run to news, observations and provider state. Use `-json` for the same checks in
JSON. A failed invariant exits the importer with code 3. Investigate any differences before running with `-commit`,
which skips the dry-run comparisons and still requires closed positions and cash consistent with realized profit for a
full import. Correlation windows have no Go table yet and remain unverified. A passing dry run covers only the reported
tables.

## Settings store

Go owns the settings in its SQLite store (`internal/settings`). The api reads no engine settings file, and `MS_SETTINGS`
has no effect. The command that copied `data/settings.json` into the store exists only up to the commit before the
[settings handoff](../docs/job-owners.md#settings-handoff).

- `GET /api/v1/settings` returns the store and its `revision`, with every secret masked. `PATCH /api/v1/settings`
  refuses unknown keys, wrong types, NUL characters, any file or executable path, an enabled `bot.bots` entry whose
  pair is not in the watcher list, and a write that removes the watched pair of an open Go paper position or of an
  enabled flat bot (`bot.enabled` without `bot.bots`).
  An instrument of a [price source](#price-sources) other than `oanda` is refused as the default instrument with `409` and
  `market_without_signals`. [Signal alerts of Alpaca](#signal-alerts-of-alpaca) has the rules for its watched pairs, and
  [Paper bots of Alpaca](#paper-bots-of-alpaca) those for its bots.
  [Write preconditions](docs/write-preconditions.md) holds the exact rule.
  Secret values are opaque tokens and are not scanned for paths. A refused write stores nothing.
  A `PATCH` names the revision it was based on in `baseRevision` and answers `409` when that revision is stale
  (`docs/write-preconditions.md`).
- The checkbox in the card "Alerts and notifications" under **Settings → Notifications** saves `noTradeGateEnabled` through this Go
  `PATCH` with `baseRevision`. It defaults to on. If you disable the gate, check the box again to restore suppression
  for Go alerts and new paper entries.
- The card "Signal values" on the Alerts page saves `freshBars`, `impulseVolMult`, `impulseVolWindow` and
  `impulseCooldownBars`. They apply to all pairs. The card "Model of the alert filter" under **Settings → Models** saves
  `filterMaxCompletionTokens`. In both cards, a blank number returns to the default.
- The console has no control for `NEWSAPI_AI_MODE`, `GNEWS_MODE` and `sentinelSourceFootnotes`. The stored values stay, and
  `PATCH /api/v1/settings` changes them.
- The operator routes need `Authorization: Bearer $MS_OPERATOR_TOKEN`. Without `MS_OPERATOR_TOKEN` they answer 401.
  `PUT /api/v1/operator/bot-model-calls` sets `botModelCalls` (`{"botModelCalls": true}` or
  `false`) and returns the stored value. This Go-only switch gates the paid model calls of the Go bot and reads
  as off when unset. The console `PATCH` cannot write it. The **Paper bots** card offers it as "Paid decisions", and
  `GET /api/v1/health` shows it in `botModelCalls`.
  `POST /api/v1/operator/paper/reset-halt` with the same token clears a halt of the Go paper account and sets its
  peak equity to the current equity. A healthy account stays unchanged. A success answers 200 with `{"ok": true}`,
  also for a healthy account. Without a seeded account it answers 503.
  `POST /api/v1/operator/paper/reset-balance` with the same token closes every open Go paper position and starts the
  account again at its starting balance. The Portfolio page offers it as `Reset paper balance`. The refusals are in
  [Balance reset](../docs/job-owners.md#balance-reset).
- `GET /api/v1/settings` returns `revision` and `settings`. The **Paper bots** card on the page Bots always switches
  each configured bot on or off through the Go `PATCH`, sets its strategy and allocation and resumes a paused bot. Its
  button "Add bot" stores a new bot that is off. Its field "Instrument" and the one of the strategy wizard are the
  [search](#search-for-an-instrument) of the Desk: type a text, then choose an entry of the list. After a failure of the
  search, the matches by symbol and name stay. Both offer M5, M15 and M30 for an Alpaca instrument, and neither
  offers an instrument of `alpaca_all` or `massive`. The row of an Alpaca bot names the assumed
  [cost of a trade](#paper-bots-of-alpaca). Each
  bot links to its decisions on the Evaluation page and to its strategy. Each bot also has the box "Signal alerts" for
  its own pair. An entry of an older store on an M1 pair of Alpaca has it only while the pair is watched.
  The card shows the state of the No-trade gate with a link to its setting. A stored key without a schema entry, such as a
  `jobOwner.*` flag of an older store, is not returned and changes nothing.
- Model calls: every Go model call of the `llm` runtime, grill, autogrill, news triage and the suggested questions goes through the gateway in `internal/runtime` (`gateway.go`). It reads the
  provider from the store on each call (`settings.LLM`, from the keys `OPENAI_*`, `provider`, `models` and
  `model`), so a store change applies on the next call. The OpenAI calls of the alert filter also use this kind of
  gateway, but the filter selects its own primary and fallback from `filterModel`, `provider` and `llmFallbackProvider`
  ([provider table](../docs/job-owners.md#alerts)). `filterModel` is an object with `provider` (`openai` or
  `claude-code`) and `model`. The card "Model of the alert filter" under **Settings → Models** sets it, and no other
  model call reads it. Without it, the filter uses the model of the card "Chat and model". In both cases,
  `llmFallbackProvider` is the second provider after the first provider of the filter. It keeps its own model from
  `models`, and has no effect when both providers are the same.
  [Write preconditions](docs/write-preconditions.md#settings-route) lists the refused choices. The control plane reads the store directly. The worker
  reads `GET /api/v1/runtime/llm-config`, which needs the worker token, answers 404 to a non-loopback peer or a
  proxied request, sends `Cache-Control: no-store` and returns only `configured`, `baseUrl`, `apiKey`, `model`
  and `capReached`. The console proxy does not forward `/api/v1/runtime/`. `MS_LLM_MAX_TOKENS` stays an environment
  variable of both processes.
- Speech input: the microphone of the console chat reads `sttMode`, `sttOpenaiKey` and `sttModel` from the store on each
  recording. `sttMode` is `openai` or `local`. Without it, the api uses OpenAI when `sttOpenaiKey` is set and the local
  command otherwise. `sttOpenaiKey` is a dedicated OpenAI key, separate from `OPENAI_API_KEY`. `sttModel` is the OpenAI
  model and defaults to `gpt-transcribe`. OpenAI ends the earlier default `gpt-4o-mini-transcribe` on 2027-02-26. Until
  that date, `PATCH /api/v1/settings` with `sttModel` set to `gpt-4o-mini-transcribe` brings it back. `MS_STT_BIN` is
  an environment variable of the api: the absolute path
  of a local command that gets the audio file as its only argument and prints the transcript. The Settings page has no
  field for the three keys; `PATCH /api/v1/settings` sets them. Each transcription that OpenAI answers with HTTP 200,
  or that is cancelled or times out before an answer, writes one `model_spend` row with the call site `speech`. Its fixed
  price is 6 USD per million input tokens and 10 USD per million output tokens; `llmModelPrices` does not change it. An
  answer without tokens is recorded as estimated at 1,000 input tokens per minute, from its seconds or else from the size
  of the clip (240,000 bytes per minute). A row that cannot be written is logged and the text is kept. When the spend of
  the current UTC day reaches `llmDailyCapUsd`, the api refuses a paid clip with HTTP 429 before any request. A local
  transcription writes no row and has no limit.
- Deadline and breaker: each call has a 120 s deadline; an earlier caller deadline wins. Each provider endpoint
  has an in-memory circuit breaker. The alert filter and the console chat each have breakers of their own, so failed
  calls of a bot do not stop the filter, and failed calls of the filter do not stop a bot. A breaker opens after 5 consecutive counted failures (transport error, deadline
  expiry, HTTP 429, HTTP 5xx; other 4xx answers, an unparsable reply and caller cancellation do not count). An
  open breaker fails calls at once for 60 s, then admits one probe: a successful probe closes it, a failed one
  reopens it for 60 s. A failed call returns `*runtime.ModelError` with the reason `not_configured`, `timeout`,
  `breaker_open`, `provider`, `cap_reached` or `spend_unrecorded`; its message names only the reason, the endpoint without credentials or query,
  and the HTTP status. Grill and autogrill treat `not_configured` like no model. News triage asks the gateway
  config before it marks a headline pending: with no model configured, it passes headlines through unmarked at
  once, makes no model call, and keeps passing them through for 5 minutes.
- Spend ledger: the gateway records every call that got an HTTP 200 answer, or that timed out or was cancelled by
  its caller after its request was sent and before any status arrived, as one `model_spend` row. Its price comes from
  the first source in [Model prices](#model-prices) that knows the model. A non-200
  answer writes no row, and neither does a call cancelled before its request was sent. A reply without usage, a
  reply with empty or all-zero usage, a 200 reply whose body cannot be read, a 200 reply that does not parse or
  has no choices, a broken stream, or a call that timed out or was cancelled after its request was sent, is recorded as estimated
  at `max_tokens`.
  The worker records through `POST /api/v1/runtime/spend`, with the same worker token and loopback guard as
  `llm-config`. When the spend of the current UTC day reaches `llmDailyCapUsd` (default 5 USD), `capReached` is
  true and the gateway refuses calls with `cap_reached` before any request. A call whose row cannot be written
  fails with `spend_unrecorded` and its reply is discarded. A worker run that fails with either reason is
  marked non-retryable. A failed spend read makes the config source fail, so api model calls answer as
  `not_configured` (fail closed).
- Claude Code runtime: the `claude-code` runtime runs the local `claude` CLI with the operator's own login and
  does not use the gateway. A worker registers it only when the `claude` binary resolves. It has its own
  breaker of the gateway's kind: 5 consecutive failures (caller cancellation does not count) fail calls at once
  for 60 s, then one probe runs and its result closes or reopens it. Each started call writes one `model_spend` row with provider `claude-code`,
  cost 0 and `priced_as` `claude-code`, so the daily cap ignores these rows and never refuses the runtime. A
  reply without CLI usage is recorded as estimated with 0 tokens. A binary that never starts writes no row. A
  row that cannot be written is logged and the reply is kept.

### Model prices

The first source that knows the model gives its price, in USD per million tokens. `model_spend.priced_as` stores the source.

| Order | Source | `priced_as` |
|---|---|---|
| 1 | An own price in the settings key `llmModelPrices`, with the exact name of the model. A price of 0 is allowed. | The name of the model |
| 2 | The public [LiteLLM price list](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json), after the first good read | `litellm` |
| 3 | The copy of this list in the program, `platform/internal/spend/litellm-prices.json.gz` | `litellm` |
| 4 | The careful price: 1.00 for input and 4.50 for output, or the highest own prices when they are higher | `*max*` |

- A key of the list matches when it is the name of the model or ends in `/` and the name. Upper and lower case are equal. The
  highest input price and the highest output price of all matches count, because the list has one price for each provider. When no
  key matches, the first part of the name up to `/` is removed, and the match starts again.
- When the copy also knows the model, the public price counts only from 1/4 to 4 times the price of the copy. This limits the
  effect of a wrong public price on the daily limit. A model that only the public list knows has no such bound.
- An entry counts when its mode is `chat`, `responses` or `completion`, and both prices are from 0.005 to 1,000 USD per million
  tokens.
- The api reads the public list from `raw.githubusercontent.com` one minute after its start and then every 24 hours. The request
  holds no key, no cookie and no name of a model. A model call never waits for it.
- A read that fails, has more than 32 MB or has fewer than 1,000 entries that count keeps the present prices and logs one warning.
  Without internet, the copy counts. After a restart, the copy counts until the first good read.
- Store an own price for a dear model without a known price, else the daily limit stops it too late. Store one also when the
  highest price of the list is too high for your provider. `PATCH /api/v1/settings` replaces the whole table.
- `GET /api/v1/model-price?model=<name>` answers the price that the ledger uses for this name now, for example
  `{"inputPerMTok": 0.3, "outputPerMTok": 1.2, "source": "litellm"}`. `source` is `own`, `litellm` or `careful`. A blank name or
  a name with more than 200 characters gets HTTP 400.
- Under **Settings → Models**, the cards "Chat and model" and "Model of the alert filter" show this price and its source in one
  line below the name of the model. The line follows the name in the field before the save. The text "assumed" beside a new name
  means that no list knows it, for example after a typing error. "Chat and model" shows the line for `openai` and
  `openai-compatible`. The other card shows it when the filter has its own model through that connection.

LiteLLM publishes the list under the MIT license, see [`LICENSE.litellm`](internal/spend/LICENSE.litellm). Write a new copy before
a release, because the bound compares with it. Run this from the root of the repository, then run the Go tests of
`platform/internal/spend`:

```bash
curl -fsSL -o /tmp/litellm-prices.json \
  https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json &&
jq -c 'with_entries(select(.value | type == "object" and (.mode | IN("chat", "responses", "completion")) and ([.input_cost_per_token, .output_cost_per_token] | all(type == "number" and . > 0))) | .value |= {mode, input_cost_per_token, output_cost_per_token})' /tmp/litellm-prices.json |
  gzip -9n > platform/internal/spend/litellm-prices.json.gz
```

## Alpaca test account

The console can connect one test account of Alpaca, which holds test money only. While an account is connected, the api
[watches it](#watch-of-the-alpaca-account). The [page of the account](#page-of-the-alpaca-account) shows it and sends
[one test order](#test-order-at-alpaca) after your confirmation. Without a connected account, the watch loop sends no
request to Alpaca.

To connect the account:

1. Set `MS_OPERATOR_TOKEN` in the env file and restart the api, if the variable is missing.
2. Create a key in the test account. Use a new or never used account. An account with an old order or a position stops.
3. Open **Settings → Providers**, enter the key ID, the secret and the operator token in the card "Alpaca", and press
   "Check key". The api reads the account and stores nothing.
4. If the dialog gives a number, compare it with the Alpaca dashboard. Press "Connect". The api reads the account again
   and stores the key and the account together.

Three locks keep the program away from real money:

| Lock | Rule |
|---|---|
| Address | The client has one fixed address, `https://paper-api.alpaca.markets`. A guard in front of the network refuses every other scheme, host and port. The client follows no redirect and uses no proxy. No setting or variable changes the address. |
| Key | A key is stored only after the test address accepted it in the same request. `PATCH /api/v1/settings` refuses the three values. |
| Account | You confirm the account once. The api stores it only when the key still belongs to the confirmed account. Directly before an order, the api reads the account again. If the key now belongs to another account, no order leaves. |

Limits of the test account:

- A key of a real account does not work at the test address, and the api refuses it.
- One account can be connected at a time. To change it, press "Disconnect" and connect the other one. "Disconnect" removes
  the key and the account from this program. Orders and positions stay at Alpaca. Our record and an open stop stay in the
  database, and they apply again when you connect the same account.
- When you delete the test account at Alpaca and open a new one, the new one needs new keys. Disconnect the old one first.
- The key is stored as plain text in the database and its backups. For a copied database, see
  [A restored or copied store](../docs/job-owners.md#a-restored-or-copied-store).

| Route | Answer |
|---|---|
| `GET /api/v1/alpaca` | `connected`, and in `numberEnd` the last four characters of the account number. `numberEnd` is empty when the number has fewer than five characters. While an account is connected, also the fields of the [watch](#watch-of-the-alpaca-account). The route itself sends no request to Alpaca. |
| `PUT /api/v1/operator/alpaca/key` with `keyId` and `secret` | The `account` with `id`, `number`, `status`, `currency` and `value`. A value that Alpaca did not give is empty. |
| The same route with `accountId` | Stores the connection and answers `revision` and `changed` |
| `DELETE /api/v1/operator/alpaca/key` | Removes the connection and answers `revision` and `changed`. Without a connection, `changed` is empty. |
| `POST /api/v1/operator/alpaca/test-order` | Stores the [test order](#test-order-at-alpaca) and answers `ok`. It reads neither a body nor a query. A repeated request while the order is `waiting` or `known` gives the same answer and changes nothing. The route itself sends no request to Alpaca. |

The operator routes need the operator token. A refused request stores nothing:

| Case | Answer | Recovery |
|---|---|---|
| The key ID or the secret has another form than 1 to 200 visible ASCII characters, or `accountId` is no UUID | 400 `invalid_setting` | Copy the key again. |
| The token is wrong or `MS_OPERATOR_TOKEN` is not set | 401 | Correct the token or set the variable. |
| Alpaca refused the key | 422 `alpaca_key_refused` | Create a key in the test account. |
| Alpaca gave no usable answer within 10 seconds | 502 `alpaca_unreachable` | Try again later. |
| The key now belongs to another account | 409 `alpaca_account_changed` | Check the key again. |
| An account is connected already | 409 `alpaca_connected` | Disconnect first. |
| Test order without a connected account | 409 `alpaca_not_connected` | Connect a test account in Settings first. |
| Test order during a stop | 409 `alpaca_stopped` | Look at both sides, disconnect, and connect a new test account. |

### Page of the Alpaca account

The console shows the account at `/portfolio/alpaca`. While an account is connected, the Portfolio page links to it, and
the link names an open stop. The page reads only `GET /api/v1/alpaca`, every 5 seconds while its tab is visible. It shows
the value, the cash, the positions, the test order, the time of the last complete round, the reason of a failed round, and
an open stop with both sides and its recovery. The copilot sees no data of this page.

"Send test order" opens a dialog that names the order and the end of the account number and asks for the operator token.
Only "Send order" in this dialog stores the order. The console sends the token once and does not keep it. The button is
missing during a stop and while the order is `waiting` or `known`. After a lost answer, the order may be stored, so look at
the state on the page.

Alpaca keeps a market order that arrives outside the trading hours until the next opening. The status `accepted` is then
no fault. Outside Monday to Friday, 9:30 to 16:00 in New York, the page shows such an order as "Accepted. Waits for the
next session." The page knows no holidays, so on a holiday it can show only the status.

### Watch of the Alpaca account

A loop in the api (`internal/alpaca/loop.go`) looks every 5 seconds. Without a connected account, it reads only the
settings. With one, a round reads the account, the newest 500 orders and then the positions, and compares them with our
record in `alpaca_orders`. A round runs in these cases:

- An order of our record is waiting or open. An order is final with the status `filled`, `canceled`, `expired`, `rejected`
  or `replaced`. Every other status counts as open.
- The last complete round saw a difference for the first time.
- The last round is 60 seconds old.

After the answer 429, the loop pauses for 60 seconds.

The account must hold exactly our order, and one long position with its filled quantity. Before our first order, it must
hold no order and no position. Everything else is a difference. Cash is shown and not compared.

A difference counts when two complete rounds in a row show the same one, at least 5 seconds apart. The api then stores one
stop in `alpaca_stops` and queues one message in the same transaction. The program never trades because of a difference.
A stop belongs to its account and has no end. It stays after a restart, a disconnect and a new connection of the same
account. To continue, look at both sides, disconnect, and connect a new test account.

These cases also cause a stop:

- You restore a backup that is older than an order. The restored record does not hold this order, or does not hold that it
  was sent.
- Two installations use the same account. Each one knows only the orders that it sent, so an order of one is a difference
  for the other. When both send the test order in the same moment, neither sees the order of the other in time, and both
  requests have the same ID. Use one test account per installation.
- An order with the state `refused` or `expired` appears at Alpaca later, for example after a timeout. The difference then
  says `none in our record`, although `order` still shows this order.

While an account is connected, `GET /api/v1/alpaca` also answers these fields. The first five come from memory. They are
empty after a start of the api until the next round.

| Field | Content |
|---|---|
| `value`, `cash` | The text of Alpaca, empty when it was not given |
| `positions` | A list of `symbol`, `side` and `qty` |
| `lastRound` | The time of the last complete round, or null |
| `failure` | The reason when the last round failed, else empty. The values above then stay those of the last complete round. The next complete round removes the reason. |
| `order` | Our order, or null: `symbol`, `side`, `qty`, `type`, `timeInForce`, `state`, `sentAt`, `status` as Alpaca sent it, `filledQty`, `averagePrice`, `filledAt` and `reason` |
| `stop` | The open stop, or null: `startedAt`, `difference` with both sides, and `recovery` |

| `failure` | Recovery |
|---|---|
| Alpaca refused the key | Disconnect, and connect the account with a new key. |
| Too many requests | None is needed. The program tries again after one minute. |
| No usable answer | None is needed. The program tries again. A value in another form than a plain decimal is also no usable answer. |
| The key belongs to another account | Disconnect, and connect the account again. |

A stop and a failed round do not appear in health.

### Test order at Alpaca

The order is fixed in the code: buy 1 share of `SPY`, market order, valid for the day. The
[page of the account](#page-of-the-alpaca-account) stores it, and the watch loop is its only sender
(`internal/alpaca/send.go`). The order changes nothing in the own paper book.

The ID of the order is a hash over the `id` of the account. So an account gets one test order, also after a restore, and a
repeated try uses the same ID.

It is not known yet whether Alpaca refuses a second order with the same `client_order_id`. The program itself never sends
a second order while Alpaca shows the first one. The owner tries this once by hand with the command below, and only after
the page shows the first test order as filled. If Alpaca accepts the second order, it buys another share with test money.
The account then differs from our record and stops.

The command runs in bash and zsh. It asks for the key ID and the secret and does not show them. They go to `curl` over
standard input, so they are not in the shell history, the process list or the output. The command takes the ID of the
first order from the order list of the test account and sends nothing without it. Paste the whole block:

```bash
(
  printf 'Key ID: '; read -rs key; echo
  printf 'Secret: '; read -rs secret; echo
  alpaca() {
    printf 'header = "APCA-API-KEY-ID: %s"\nheader = "APCA-API-SECRET-KEY: %s"\n' "$key" "$secret" |
      curl -q -sS --max-time 10 -K - "$@"
  }
  orders='https://paper-api.alpaca.markets/v2/orders'
  id=$(alpaca "$orders?status=all&symbols=SPY" | grep -Eo 'ms-[0-9a-f]{32}' | head -n 1)
  if [ -z "$id" ]; then
    echo 'No test order found, or Alpaca refused the key. No order was sent.'
  else
    alpaca -w '\nHTTP %{http_code}\n' -H 'Content-Type: application/json' "$orders" \
      -d '{"symbol":"SPY","qty":"1","side":"buy","type":"market","time_in_force":"day","client_order_id":"'"$id"'"}'
  fi
)
```

It prints the answer of Alpaca and the HTTP code.

| `state` | Meaning |
|---|---|
| `waiting` | The order is stored, and Alpaca has not confirmed it. |
| `known` | Alpaca has the order. `status` holds its status. |
| `refused` | Alpaca refused the order, and it does not exist there. |
| `expired` | The order was not placed within 2 minutes after it was stored. |

A `refused` or `expired` order can be stored again. It then waits for 2 more minutes with the same ID. A `waiting` or
`known` order does not change when it is stored again.

While an order waits, each round begins with a question to Alpaca for its ID:

1. Alpaca has the order with the same content, and our record holds a time of sending: the order becomes `known`.
2. Alpaca has the order in another way: this is a difference. Another copy of the program sent the order, or our database
   is older than the order.
3. Alpaca does not know the order, but it was sent less than 30 seconds ago: the loop waits, because the request can still
   be on its way.
4. Alpaca does not know the order, and the 2 minutes are over: the order becomes `expired`.
5. Alpaca does not know the order: the loop checks the conditions below, stores the time of sending and sends the order.

Only status 404 with an error body whose `code` begins with 404 means that Alpaca does not know the order. This form
follows the general error format of Alpaca and is not confirmed for an unknown order. Any other answer sends nothing. After an
unclear answer to the order, for example a timeout, the next try also starts with the question, and not before 30 seconds
have passed.

An order leaves only when the round read everything and found no difference, no stop is open, and the account is the
confirmed one, has the status `ACTIVE` or `PAPER_ONLY` and is not blocked. The transaction that stores the time of sending
checks the connection, the stop and the 2 minutes again. Otherwise the order waits, and `reason` names the cause:

| `reason` | Recovery |
|---|---|
| An open stop refuses new orders | Look at both sides, disconnect, and connect a new test account. |
| The account differs from our record | Look at both sides. The order leaves when the difference is gone within the 2 minutes. |
| Alpaca takes no orders for this account | Check the account in the Alpaca dashboard. The order leaves when the account takes orders again within the 2 minutes. |
| A text of the table for `failure` above | The recovery of that table |
| The order was not placed in time | Remove the last cause, which the text names, and send the order again. |
| Another text, with the state `refused` | It is the message of Alpaca, with at most 300 characters and without the key. Correct its cause, then send the order again. When the text says that Alpaca gave no readable reason, look for the cause in the Alpaca dashboard, then send the order again. |

An order that waits keeps its last reason, and a `known` order loses it. When the question for the order or the read of
the account fails, for example with a refused key, or when the key belongs to another account, the order stays `waiting`
also after the 2 minutes, because the program cannot learn whether it exists. It does not leave, and it becomes `known` or
`expired` after the next usable answer. When Alpaca does not know the order and only the order list or the positions fail,
the order becomes `expired` after the 2 minutes.

An order that Alpaca has in another way (case 2 above) also stays `waiting` after the 2 minutes, and a usable answer does
not change this. The recovery is that of the stop: look at both sides, disconnect, and connect a new test account.

## Completed-bar market rules

`domain.Rule` version 1 takes one instrument matching `InstrumentShape`, a
`GranularityDuration` timeframe, 1–4 conditions joined by AND, a `CooldownBars`
from 0 to 10000, a required `ExpiresAt` and mode `once` or `repeat`. `Check`
validates the shape. The caller owns expiry, cooldown and delivery.

Pass `Evaluate` chronological `indicator.Candle` bars for that series, the
target index, the Go summary computed through that bar and the series' flip
and impulse events. It ignores later bars, skips forming history and matches
events by exact candle time. An empty event list means no event occurred.
Only a completed target with at least 15 completed bars including itself can
fire. An empty reason means the result is available. If any condition lacks
required data or history, `Evaluate` returns `waiting for data` even when
another condition fails. A summary timestamp mismatch triggers this wait
only if a condition reads the summary. Disabled news takes precedence.

| Kind | Inputs and boundary |
|---|---|
| `close_beyond` | Close strictly `above` or `below` a positive price level. |
| `price_cross` | `up` requires previous completed close below the level and high ≥ level. `down` requires previous close above it and low ≤ level. |
| `volume_ratio` | `Volume.Ratio20` ≥ threshold in multiples of the preceding 20 bars' mean volume. Requires 21 bars. |
| `rsi` | `RSI14` ≥ or ≤ threshold on the 0–100 scale. |
| `atr_distance` | Signed (close − reference) / ATR14 ≥ or ≤ threshold. Reference is `ema20`, `ema50`, `vwap` or `level` with a positive price. |
| `vwap_distance` | Same signed comparison with VWAP as the fixed reference. |
| `ema_position` | Close strictly `above` or `below` `ema20`, `ema50` or `ema200`. EMA20 is seeded. EMA50 and EMA200 require 50 and 200 completed bars wherever used. |
| `extreme_distance` | `high` or `low` selects `Extremes.HighATR` or `LowATR` ≤ threshold in ATR units over 20 completed bars. |
| `fresh_flip` | `Flip.Signal` matches `buy`, `sell` or `any` (default). |
| `impulse` | Same filter with `Impulse.Direction` up counted as buy and down as sell. |
| `news_escalation` | Accepted but disabled. A rule containing it never fires. |

Use `>=` and `<=` for inclusive comparisons. Volume and extreme thresholds
are nonnegative and their comparator is fixed. ATR units require a positive
ATR14. Only the two level conditions are marked price-only. `ConditionKind`
also identifies which conditions the existing monitor accepts as tripwires.

## Alert rules

`internal/rules` stores the operator's rules in `alert_rules` and is their only writer. The `rules` hook of the
[cycle runner](#cycle-runner) evaluates them and stores each fire in `alert_rule_fires`. While
Pushover is on, each new fire also queues one message for the
[alert delivery](#alert-delivery).

| Route | Effect |
|---|---|
| `GET /api/v1/alert-rules` | `{"ok": true, "rules": [...]}` in id order. Each rule has `id`, the fields below, `muted`, `state`, `reason` and `lastFire`, which is `null` or `{"barTime", "close", "delivery"}`. `mutedByCopilot` is `true` for a rule that the [copilot](#alert-rules-that-the-copilot-switches) muted, else it is absent. |
| `POST /api/v1/alert-rules` | Create a rule. |
| `PUT /api/v1/alert-rules/{id}` | Replace the conditions, mode, cooldown and expiry. The body is a complete rule with the stored instrument and timeframe. The muted flag stays. |
| `PATCH /api/v1/alert-rules/{id}` | Set the muted flag with `{"muted": true}` or `{"muted": false}`. |
| `DELETE /api/v1/alert-rules/{id}` | Delete the rule and its fires. |

```json
{"version": 1, "instrument": "WTICO/USD", "timeframe": "M5", "expiresAt": "2026-01-12T10:00:00Z",
 "mode": "once", "cooldownBars": 5,
 "conditions": [{"kind": "close_beyond", "dir": "below", "level": 91.69}, {"kind": "volume_ratio", "threshold": 1.5}]}
```

- `mode` defaults to `once` and `cooldownBars` to 5. `cooldownBars` is at most 10000. Every other field in the example
  is required. A condition takes `kind`, `dir`, `level`, `reference`, `comparator`, `threshold` and `filter` as its
  kind needs them. `threshold` is required for `volume_ratio`, `rsi`, `atr_distance`, `vwap_distance` and
  `extreme_distance`.
- `expiresAt` is an RFC 3339 time in the future, at most 30 days ahead.
- `state` is `fired` for a `once` rule that ended by its fire. Mute and unmute keep that state. Otherwise `state` is
  `expired` from the expiry on, else `muted` or `active`. A `once` rule that fired before this state existed stays
  `expired`. A fired or expired rule stays in the list, and a `PUT` with a new expiry starts it again unless it is
  muted.
- `delivery` is the status of the message of the last fire: `pending`, `sent` or `failed`. It is empty when that fire
  queued no message.
- A rule for an instrument of a [price source](#price-sources) other than `oanda` is refused with 400 and is not stored.
- `reason` is `pair not watched` when the settings watch no such instrument and timeframe. The rule is stored anyway.
  Otherwise the `rules` hook sets it: `waiting for data`, a disabled condition, an invalid stored field, an impulse
  volume window that is longer than the stored history, or empty.
  Create, replace, mute and unmute clear it, but a mute by the copilot sets `muted by the copilot`. Replace keeps this
  text, and the next mute or unmute that changes the flag clears it. An empty value means that the rule was evaluated, or that no bar has been
  evaluated since that write and the hook found no missing bar.
- At most 10 active rules per instrument and 50 in total are allowed. Muted, fired and expired rules do not count.
- Create, replace, mute and unmute set `evaluated_to` to the current time. A rule then applies only to bars that close
  later. A `PATCH` with the stored muted value changes nothing.
- A write answers `{"ok": true, "id": <id>}`. A refusal answers `{"error": <text>}`: 400 names the invalid field, 404
  means an unknown id, and 409 names the limit.

The routes need no token. The host and origin guards and the [login](#login) of the console routes cover them. No worker tool reaches
them. The copilot changes a rule only through [its own actions](#changes-by-the-copilot).

The chat tool `draft_alert_rule` drafts a new rule, or the change of the stored rule with the number `rule`, and shows it on a
[card](#cards-that-wait-for-a-click). It takes `conditions` and optionally `instrument`, `timeframe`, `mode`, `cooldownBars` and
`expiresAt`. For a new rule, the instrument and timeframe default to the chart
of the page that sends the question. Another page gives no default, so the tool refuses a call without an instrument. A
page that `open_page` opens in the same answer replaces this default: an opened chart becomes the default, and another
opened page leaves none. The mode and cooldown have the defaults above, and the expiry is seven days after the call. For a
change, `conditions` replaces all stored conditions. Each other missing value stays as it is, and only an expiry in the past
becomes seven days ahead. The API and the tool share the decoder `parseRule` in
`internal/api/alert_rules.go` and the writes of `rules.Store`. `parseRule` also refuses an instrument of a
[price source](#price-sources) other than `oanda`.

- A field error goes back to the model, which can correct the call in the same turn. The tool also refuses an instrument
  that is not in the `instruments` table and names the known ones. It refuses `news_escalation`, because a rule with that
  kind never fires.
- A call that breaks the top level of the tool schema ends the turn without a draft. Examples are another `mode`, a
  cooldown out of range, missing `conditions` and an extra argument.
- The conversation stores the question with the name of its page and the reply. The tool itself makes no model call.
- Only an OpenAI or OpenAI-compatible model gets the tool. The Claude Code runtime has no chat tools, so it cannot draft
  a rule.

The card of a rule tells the operator when the pair is not watched, with a link to its chart. It also shows whether phone
messages are on, which needs the Pushover switch and both stored keys. The operator can edit the expiry.

The Alerts page of the console shows the rules in the card Alert rules, below the Recent feed. Each rule shows its conditions in plain words, its state,
reason, expiry and last fire with its delivery, which reads `not sent` when that fire queued no message. A `fired` rule
shows the time at which it ended. Edit changes the price levels, thresholds, mode, cooldown and expiry. On a `fired` or
`expired` rule the button reads "Use again", and an expiry in the past is replaced by one 7 days ahead. Another
condition kind needs the copilot or a direct `PUT`. Another instrument or timeframe needs a new rule from a chat draft or a
direct `POST`. "Add a rule" opens the chart of a
watched pair together with the copilot. The card also shows whether phone messages are on. A rule that the
copilot switched off also shows "Muted by the copilot" until it is switched on again. The list refreshes every 30 seconds
and after each change by the copilot and its Undo, and an open edit form keeps its values. When a refresh no longer holds the rule, its open form and the entered values are
lost. The API has no revision check, so a save replaces each change made while the form was open, except the muted flag.
The save also replaces the expiry that a `once` rule gets when it fires, so it starts that rule again unless it is muted.
One stored rule that the API cannot read fails the whole list with a 500 and a JSON error. The page then names this
possible cause. The feed then names "Alert rules" as not loaded and keeps its other rows.

The feed of the Alerts page shows the last fire of each rule. The row names the pair, timeframe, rule number and close,
links to the instrument at the timeframe, and shows the delivery as `pending`, `sent`, `failed` or `not sent`. Below them it
shows the current condition of the rule, which can differ from the one that fired after an edit. A deleted rule leaves the
feed. While a console tab is open, a new fire also raises one browser notification in each browser that has the signal
preference in Settings on. The notification holds no condition text and no trade side. This needs no Pushover message.
A fire is new for 30 minutes or three bars after its bar opened, whichever is longer.
When one cycle stores two fires of a rule, the feed and the browser show only the newest one, and Pushover sends both
messages.

## Page data of the copilot

`POST /api/v1/chat` takes the name of the page in `page`, which is required. The names are `desk`, `bots`, `settings`, `instrument`,
`portfolio`, `evaluation`, `position`, `strategies`, `runs`, `run`, `coverage`, `alerts` and `catalogue`. `id` is the
number of the run as text on `run`, and optionally the name of the open strategy on `strategies`. `instrument` and
`granularity` belong to `instrument`, both or neither. Every other name, id, chart or field answers 400 before a
conversation or a model call starts.

The browser sends no data of the page. `internal/api/chat_page.go` reads it and puts it as `pageData` beside the question:

| Page | Data |
|---|---|
| `desk`, `bots`, `settings` | faults, number of online workers, queued runs, model spend and cap of today, kill switch, state of each bot; on `desk` also the instruments that are not hidden |
| `portfolio`, `evaluation`, `position` | figures of the paper account, its open positions and newest closed trades, open positions of the agents |
| `strategies` | each strategy with its active version and its use, and the active text of the open one |
| `runs`, `coverage` | newest runs with agent, status, proposal and check result |
| `run` | the same for one run, with at most 1,000 bytes of its proposal text |
| `alerts` | alert rules with their state and last fire, and the follow-through watches |
| `instrument` | no `pageData`: the message holds the chart data. Without a chart, a note says that it could not be read |
| `catalogue` | a note that the page has no data |

- The data of a page is at most 8,000 bytes of JSON. The newest entries stay, and `omitted` counts the others. The end of a
  long text is cut and marked with `[cut]`.
- An unknown run or strategy gets the note `not found`, and the copilot still answers.
- Each function copies named fields. A key, a token, a login, a worker id, a host name, a path, a raw error, a headline, the
  reason of a signal and every other setting stay out. A new field needs the same check: when its source can hold one of
  these, leave it out or send a closed code. So a fault of the feed or the cycles has only its name. The `reason` of an
  alert rule is `pair not watched`, `waiting for data`, `muted by the copilot`, empty, or `cannot fire` for every other
  stored reason.
- The proposal text of an open run is the exception. It goes in as untrusted data and can mention a headline or a signal
  reason, because the operator reads the same text on the page. A fail-safe hold holds a raw error, so its text stays out.
- A question stores its page in `chat_messages.context`. The history for the model names the page or the chart of each
  earlier question. A message without a valid page there, such as an imported one, has no name.
- `web/lib/copilot-pages.ts` maps a path of the console to the page name, the line "Sees ..." and the three fixed questions
  above the message field. The line promises only what the table above lists, so change both together.

### Suggested questions

`POST /api/v1/chat/suggestions` takes the fields of `POST /api/v1/chat` without `message`, with the same checks. It answers
`{"suggestions":[...]}` with three different questions of at most 40 characters each (`internal/api/chat_suggestions.go`). The
model gets the data that a question on this page gets and the last 4 messages of the conversation, all as untrusted data. The
route stores no message. Its model call has the call site `suggestions` in the spend ledger and counts toward the daily cap.

- The route uses the provider of news triage and strategy coaching (`settings.LLM`): the stored `OPENAI_API_KEY` with OpenAI
  or with the OpenAI-compatible endpoint, also when the copilot runs on the Claude Code login. Without such a key the fixed
  questions stay.
- Without a configured model and at the daily cap it answers 503. It also answers 503, without a model call, when the
  selected provider cannot run the copilot (`none`, `anthropic` or `pi`), also with a stored `OPENAI_API_KEY`. A failed call
  and a reply of another form answer 502. The answer and the log line of the route hold no text of the provider. The gateway
  logs a clipped error text, as for each model call.
- The console asks 1 second after the panel opens, the page changes, an answer is complete or another conversation opens. It
  asks once for the same page and the same last answer, also after an error. A closed panel, a running answer, a loading
  chart and voice stop the request. A model call that was already sent still ends, so the spend ledger gets its real usage.
- The fixed questions show until the first reply. An error is not shown, and the present questions stay. A reply that arrives
  while the keyboard focus is on a question is dropped.

### Tool calls of an answer

The model can make tool calls in seven of the at most eight rounds of an answer (`internal/chat/rounds.go`,
`internal/chat/tools.go`). The system text asks it to request all the sources that it needs in one reply.

- Calls that only read run at the same time when they directly follow each other: `market_prediction`, `fxempire_articles`,
  `sentinel_news`, `truthsocial_posts`, `live_rates` and `price_distance`. Every other call waits for the calls before it, and
  the calls after it wait for it. So a read after `open_page` uses the opened chart. A new tool keeps its order until its name
  is in `readTools`.
- The model gets the results in the order of its calls.
- The first 4 calls of a reply run. Each further one gets a refusal that asks for it in the next reply.
- A call has 45 seconds, and `live_rates` has 30. When only this limit ends, or when a read panics, the model reads "tool
  unavailable" for this call and keeps the other results. A panic also writes one line `chat tool panic` with its stack. A
  panic in the shared run of `market_prediction` writes the line `prediction panic` with its stack in place of it. A change
  that reached its limit still counts as the one change of the answer, because it can be stored.
- After a stop, a typed answer ends at once, also while reads run. In a voice answer, the calls that run end first, and no later
  call starts.
- `sentinel_news` answers from the table `news` and asks the free sources at the same time (see [News poll](#news-poll)). It
  starts no Node process and reads no paid source, whatever the stored values of `NEWSAPI_AI_MODE` and `GNEWS_MODE` are. An
  instrument without a query in `config/news-queries.json` gets a refusal that names the instruments with news.
  - `hours` goes up to 336, and the default is 12. For an instrument that nobody watches, older news exists only after earlier
    questions.
  - The 5 newest items that the news triage did not reject come first into the choice. Then come the items with a word of
    `about` (at most 10 words of the question), the items with a word of the query, the others and last the rejected ones. In
    each group, the newest come first. Headlines that differ only in the publisher at the end count once.
  - The answer lists the chosen items with the newest first. It has whole items with at most 240 characters of the summary,
    and at most 7,000 characters of JSON. `leftOut` counts the other items of the period. `escalation` is true when a listed
    item has the flag.
  - `newest` and `oldest` are the times of the listed items, and `lastRead` is the start of the last read of the sources.
    `missing` names each source that failed or did not answer in time. GDELT is in it only when its last finished read failed.
- `fxempire_articles` and `truthsocial_posts` answer from the memory of the api and ask for the latest items at the same time
  (see [News poll](#news-poll)). A question waits at most 3.5 seconds.
  - `missing` names the source, `fxempire` or `truth-social`, when its last read failed or is late. `lastRead` is the start of
    the read that gave the items. After a restart, a question before the first good read gets no items and no `lastRead`.
  - An article has the title, the time, the link, the instrument and at most 300 characters of its text. The answer has only
    whole articles, the newest first, within the 8,000 characters of a result. `hours` goes up to 72.
    `maxItems` counts the articles of the whole answer over all instruments. It goes up to 20 and is 20 by default.
  - `truthsocial_posts` goes back up to 336 hours. A result above 8,000 characters is cut at its end, as for each tool.
- In the script `sentinel_news.mjs` of the skill, GDELT, NewsAPI.ai and GNews start with the other sources and have 3.5 seconds
  each. The other sources have 15 seconds. The sentinel briefing uses the same limits.
- The log has one line `chat step` for each round and each call that ran: `kind` (`round` or `call`), `name` (the tool, or `chat` or
  `voice` for a round), `ms`, `size` (the bytes of the text) and, for a round, `calls`. It holds no question, argument, result
  or error text. After a stop of a typed answer, the calls that still run write no line.

### Text of an answer while it is written

With an OpenAI or OpenAI-compatible model, the text of a typed answer shows while the model writes it (`Gateway.Stream` in
`internal/runtime/gateway.go`). Claude Code and voice give the complete answer. All other model calls ask for no stream.

- The gateway sends `stream` and `stream_options.include_usage` and passes each part of the text on as a `delta` event. It
  collects the parts to one message, and the checks see this message. So no tool call runs from an incomplete answer.
  Fields that a provider adds to a tool call, for example `extra_content`, go back to it unchanged in the next round.
- When a tool call follows, the panel removes the text before it. The stored answer is the text of the last round.
- A stream is complete with `[DONE]` or with a finish reason. For a broken, cut, filtered or refused answer, the panel
  removes the text and shows the error, and nothing is stored. The deadline of 120 seconds covers the complete stream.
- When the provider answers a stream request with HTTP 400, the gateway sends the same request once more without the stream.
  Only the second request can write a row in `model_spend`. A provider that answers with plain JSON works too.
- The token counts come from the last chunk. Without them, and for a stopped or broken stream, the call is recorded as
  estimated at the output limit.
- The collected message and each line of the stream have a limit of 4 MB.
- The conversation scrolls with the text only while the operator is at its end. A new question scrolls to the end again. The
  log has `aria-busy` while the text grows, and a screen reader gets the complete answer once.

### Map of the pages

`internal/chat/pages.json` is the only list of the pages that the copilot can open. The copilot also knows the page
`position`, which it cannot open. One sentence in `internal/chat/pages.go` describes that page. For each page of the list, the
file holds the name, the title, what the page shows, the form of its id, its filters, its forms with their fields and its
actions. An action is the name of a chat tool that makes a draft or a card, or an action of the tool `run_action`. The name of a filter, a form or a field is a
visible label or the accessible name of the control or of its group. `Tab` and `Strategy text` are plain descriptions. So a
name can be missing on the screen, and the system text says so. The file holds no live value and no secret.

- Go embeds the file as `chat.Pages`. The system text of each chat request holds it, about 1,300 tokens, also for a model
  without tools. The text says that only the operator saves a form.
- The running console does not read the file. `pnpm test` compares it with the menu and with `web/lib/copilot-pages.ts`, and
  two Go tests compare its actions with the chat tools and with the actions of the server. Change the file together with a
  page, its filters or its forms.

### Filters and forms that the copilot fills in

The chat tool `fill_form` takes the name of a form and a list of fields with their values. The form `filters` stands for the
filters of the page. The tool stores nothing, and no code presses Save (`internal/chat/fill.go`, `web/lib/copilot-fill.ts`).

- `values` in the map holds the closed lists that never change. The markets, the instruments of the Runs page and the pairs
  of the Evaluation page come from the database. A number passes the check of its setting. The strategy text has at most
  32,768 bytes. The form "Signal values" belongs to the Alerts page. `filterMaxCompletionTokens` stays out of the map,
  because it changes paid calls.
- The server checks all fields before it sends one event, `{"type":"fill","label":...,"fields":[{"field":...,"value":...}]}`.
  A refusal names the valid names or values, or the page to open first, and the model can call again. The tool result does
  not tell whether the console filled in the fields.
- The console finds each control by its attribute `data-copilot`, which holds the name of the map. It sets the value and sends
  the event of a user, so the page keeps the only state. It refuses a password field, a locked field and a value that the
  control does not offer. A field of a new form needs the attribute, a `<form>` with a submit button and the box
  `.save-filled` around that button.
- The fields belong to the page that the copilot saw at the question, or to the page that it opened later in the answer. When
  this page and all the fields are not there within 5 seconds, nothing is filled in, and the conversation shows "Not filled in".
  A question sees no open strategy while the wizard is open, while the strategy loads and when it has no active version. Its
  answer can fill in a strategy text only after it opened that strategy by name.
- A filled field of a form has a dashed frame and the text "Filled in by the copilot, not saved", which also stands beside
  Save. An edit of the field, a press of Save and a new text of the page end the mark. A filter has no mark.
- When the operator typed on the page and a field of the form has no mark, the console asks first. Text of the copilot alone
  asks nothing here, but it counts as typed text when the copilot leaves the page.

### Pages that the copilot opens

The chat tool `open_page` takes the name of a page and an optional id, both as text. Its closed list, its check and its
recovery come from the map above, and so does the check of `page` in `POST /api/v1/chat`, which also accepts `position`. A
browser check opens each page of the map.

- The id is an instrument with an optional timeframe (`XAG/USD` or `XAG/USD M5`), the number of a run, or the name of a
  strategy. Without a timeframe the server takes the default of the instrument page. A number counts as text and `null` as no id.
- The server checks the name and the id and reads the page data. Then it sends the event
  `{"type":"open","page":...,"id":...,"label":...}` in the chat stream. An event holds no address. `pageAddress` in
  `web/lib/copilot-pages.ts` builds it, and an event without a valid one ends the answer with an error.
- The tool result is the page data. For an instrument it is the chart data without the memories, also at most 8,000 bytes,
  and the oldest candles go first. The later tools of the answer take the opened chart as their default, or none after
  another page.
- A wrong name or id opens nothing. The result names the valid ones, and the model can call again. After one opened page,
  every further call of the answer is refused.
- The event acts on the page that is open when it arrives. When the operator typed there, the console asks first. Typing in
  a field of the page sets one flag. A change of the path clears it, and so does the copilot when it opens another strategy
  on the Strategies page.

### Changes by the copilot

`copilotActions` in `internal/api/copilot_actions.go` holds each change that the copilot can make. One builder for each action
reads the state in the given transaction and returns the card, the values of the log row and the change to run. The server
decides whether an action runs at once or needs a click. `draft_alert_rule` and `save_memory` are chat tools of their own. The
chat tool `run_action` takes the name of every other action from the map and its arguments: `switch_alert_rule` and
`delete_alert_rule`, both with `rule`, the number of the rule, `switch_bot` and `switch_pair_messages`, both with `pair`, such as `XAG/USD M5`, and `on`,
`activate_strategy` with `strategy`, the name, and `version`, the number, and `start_check` with `agent`, the id of the agent.

- The change and its row in the table `copilot_actions` are one transaction. A row holds the time, the source `copilot`, the
  action, the object, the old and the new value. The object is the number of the rule, of the memory or of the run, the pair, or the name of the
  strategy. An activation stores both versions, such as `v3` and `v5`, and a check stores the id of the agent as its new value. The new value of a created or changed rule and
  the old value of a changed or deleted rule are the whole rule as JSON, so the row stays readable when the rule is deleted. The new value of a
  deletion is `deleted`. A switch and its Undo store `on` and `off`. No page shows the table.
- One answer makes at most one change, draft or card. A refused call and `fill_form` do not count.
- A refusal changes nothing and shows no card, and the model can call again. An unknown number returns the known rules,
  and an unknown pair the bots or the watched pairs, each with its state. An unknown strategy, version or agent returns the
  strategies that are not archived, the versions of the strategy, or the agents with id, name and pair.

### Cards that wait for a click

A new or an edited alert rule, the deletion of a rule, a new memory, the switch of a paper bot or of the flip and impulse messages of
a watched pair, the activation of a strategy version and the start of an agent check need the click of the operator on a card. A written "yes" confirms nothing.

- The tool call runs the change in a transaction that is always rolled back. A change that the console would refuse gives no
  card, and the model reads the reason. A check has no such trial: its card needs only a known agent.
- After the reply is stored, the chat stream sends the card before `done`: `{"type":"card","id":...,"action":...,"object":...,
  "old":...,"new":...,"notes":[...]}`. `old` and `new` are a text or a rule, and `old` is `null` for a new object. The card of a
  rule draft also has `watched`, which tells whether the settings watch the pair. The card holds nothing from the reply of the
  model. The text of a memory is the checked argument of the tool call. A failed or stopped turn sends no card.
- The system text asks the model for at most three short sentences about a card. The tool result that the model reads is a copy of
  the card with a `note` that nothing is done yet. For an alert rule, the copy differs from the card in two more points:
  - It leaves out `cooldownBars` of an old or a new rule with the mode `once`, because only the mode `repeat` uses it.
  - For a rule draft with a price level, it adds `"lastBar":"2026-12-29T18:55:00Z","levels":[{"level":82,"atrAboveClose":11.7}]`.
    `atrAboveClose` is the level minus the close of the last stored bar, in units of the Wilder ATR of 14 bars, and it is negative
    for a level below the close. The bars are those of the instrument and the timeframe of the rule. Both fields are absent when
    fewer than 15 bars are stored, when the ATR is 0 or when the read of the bars fails. The card appears in each case.
- The click sends `{"id":...,"threadId":...}` to `POST /api/v1/chat/confirm`, for a rule draft also with `expiresAt`. The
  transaction of the change builds the card again and compares it with the shown one. For a rule draft it leaves out the
  new expiry, `watched` and `notes`. For a bot it also compares what the notes depend on: the entry of the bot, its active strategy
  version with the scope, the pause, the halt, the switch for paid decisions and the open positions. For a strategy it also compares the
  highest version, all agents that have the strategy, and all watched pairs whose bot is on and has the strategy, also when no
  active version covers the pair. A flat bot, which names no strategy, counts with the strategy that it has after the activation.
  The pairs of the flat bots that the activation moves from the strategy to another one are compared as a list of their own, and a note names them.
  For a check it also compares the whole configuration of the agent.
- The answer is `{"ok":true,"id":<number of the rule, memory or run>}`, for a pair or a strategy without `id`, or one of these errors:

| Status | Meaning | The card |
|---|---|---|
| 400 | the body is malformed, has an unknown field, or an expiry for an action without one | works again |
| 409 | a refusal that stored nothing, such as the limit of rules, a past expiry or market data that is too old | works again after the correction |
| 404 | the card is older than 15 minutes, the api was restarted, or the conversation was deleted | ends: ask again |
| 412 | the state changed after the card appeared, and nothing was done | ends: ask again |
| 410 | the card was already used | ends: the result is unknown |
| 500 | the write failed | ends: the result is unknown |

- The api keeps the cards in its memory and runs each at most once. Discard sends no request. A reload or another conversation
  removes the card, and a change of the page keeps it.
- An open Alerts page reads its rules again after a click for a rule, a memory or a check, and after a click for a pair the tab reads
  its settings again (`web/components/ActionCard.tsx`). After a click for a strategy, an open Strategies page reads the list again,
  and also the open strategy when no text is typed there.
- `activate_strategy` follows the rules of the activate route and uses the same function.
- `start_check` makes one run for one agent, also for one that is switched off. After the click and before its transaction, the api reads the
  market data as `POST /api/v1/runs` does. The card names the cost by the runtime of the agent and starts nothing by itself.
- `switch_bot` changes only `enabled` of one entry of `bot.bots`. Its card names each open position of the bot, or each reason why a bot
  that is switched on opens nothing. The reasons come from the functions that the bot itself uses. `switch_pair_messages` changes
  only `mutedPairs`.

### Alert rules that the copilot switches

`switch_alert_rule` also takes `on`. It runs during the answer and needs no click.

- After the commit the chat stream sends `{"type":"change","id":...,"label":...,"state":"on" or "off"}`. When the event is
  lost, the change stays, and the Alerts page shows it.
- It refuses a rule that already has the wanted state, a fired or expired rule, a change above the limit of active rules and a
  wrong argument. An argument that the tool does not have ends the answer.
- `POST /api/v1/chat/undo` with `{"id": "<id of the event>"}` reverses the change and adds a row that names the reversed one in
  `reverses`. That column is unique, so an Undo works once, also after a restart of the api. It answers 409 with the reason
  when the change is already undone, the rule was switched again, fired, expired or was deleted, or the limit of active rules
  is reached. An unknown id answers 404.
- Undo of a switch-on mutes the rule without the mark `muted by the copilot`, because the operator clicked. When the operator
  mutes such a rule and unmutes it again, Undo still mutes it, because the rule has the state that the copilot set.

### Voice conversation

`GET /api/v1/voice` opens a WebSocket between the browser and the api (`internal/api/voice.go`). The api opens a second one to
the voice provider Inworld (`internal/runtime/voice.go`). The key, the tools and the limits stay on the server. It is a
WebSocket because the sound of the microphone goes up while the sound of an answer comes down. With POST and Server-Sent Events
it would need ten requests in each second. The button "Voice" of the copilot opens this route (`web/components/Voice.tsx`).

The provider turns the speech into text. `answerQuestion` then stores and answers this text as it does for a typed question, with
the same input, tools, cards and events. The system text for voice has one more part, which asks for a short spoken answer.

- The route needs the [login](#login) and an origin of the console or of `MS_ALLOWED_ORIGINS`. It checks both only when the
  WebSocket opens. After these two checks each failure is an event `error`, because browser code cannot read a refused WebSocket.
- The key is `INWORLD_API_KEY` in the settings. `PATCH /api/v1/settings` stores it, and reads show only a mask.
- One session runs in each api process. A new start ends the older one.
- Three settings tune the detection of speech. The card "Voice" under **Settings → Models** stores them, "Reset" there or `null`
  brings a default back, and `PATCH /api/v1/settings` refuses a value outside its limits:

  | Key | Limits | Default | What the provider gets |
  |---|---|---|---|
  | `voiceSensitivity` | whole number from 10 to 90, in percent | 25 | `vad_threshold` = (100 - value) / 100. A lower value ignores more noise and echo |
  | `voiceSilenceMs` | whole number from 96 to 2,880 | 192 | `min_end_of_turn_silence` = value, and `max_turn_silence` = the larger one of value and 800. The card has steps of 96 ms, because the documentation of the provider counts silence in these steps |
  | `voiceInterrupt` | `true` or `false` | `true` | `interrupt_response` |

  The api reads them at the start and before each answer, so a change counts from the next answer. When they cannot be read,
  voice ends. The first two go out in `providerData.stt`, which restarts the recognition of speech at the provider. So the api
  sends this branch only at the start, after a change, and when the provider did not confirm the session that held it.
- When the provider answers the start with an error or closes the connection, the api opens the session once more without
  `providerData.stt`. Voice then goes on with the values of the provider, the browser gets the event `notice`, and the api does
  not send the branch again in this session. A refused connection, for example after a wrong key, and a provider that says
  nothing cause no second try.

Messages of the browser. A message has at most 64 KiB, and one with an unknown field or type ends the session:

| Message | Meaning |
|---|---|
| `{"type":"start","sampleRate":48000,"tz":...,"page":...,"threadId":...}` | the first message, within 10 seconds. `sampleRate` is from 8,000 to 48,000. `tz` and the fields of the page are those of `POST /api/v1/chat`. Without `threadId`, the first question starts a conversation |
| binary | sound of the microphone, 16-bit mono, in pieces of 100 ms, only after `ready` |
| `{"type":"page","tz":...,"page":...}` | the page changed. The next question carries it. With `"loading":true`, also in `start`, its chart still loads: a question then waits for the next such message without it, for at most 5 seconds, and goes on with the page that is known |
| `{"type":"pause"}`, `{"type":"resume"}` | the microphone stops for a dialog, and starts again |
| `{"type":"stop"}` | ends the present answer and the questions that wait. Each is stored with `(interrupted)`. Voice goes on |

To end voice, the browser closes the connection.

Messages of the api:

| Message | Meaning |
|---|---|
| `{"type":"ready"}` | the provider is ready for sound |
| `{"type":"notice","text":...}` | the provider refused the sensitivity and the silence. The browser shows the text, and voice goes on |
| `{"type":"speech"}` | the operator began to speak. The browser drops the sound that it has not played. It does not come when `voiceInterrupt` is off |
| `{"type":"question","text":...,"page":...,"id":...,"speechInterrupts":...}` | the transcript of a question and the page that its answer uses. The operator can see another page by now. `id` is empty when the page has none. `speechInterrupts` is `voiceInterrupt` for this answer. The answer starts now. `stopped` is `true` when `voiceInterrupt` is off and `stop` already ended this answer, and it is missing in each other case. The browser then stays silent and keeps the microphone on |
| binary | sound of the answer, 16-bit mono with 24,000 samples in each second |
| `thread`, `turn`, `tool`, `open`, `fill`, `change`, `delta`, `card`, `done` | the events of `POST /api/v1/chat` |
| `{"type":"error","error":...}` | the last message: the reason for the end and the recovery. The api closes the connection within 1 second |

- After `speech` and after its own `stop`, the browser drops each sound until the next `question` without `stopped`. One piece can still be on its way.
- The browser plays the answer through an `<audio>` element, so that its echo cancellation knows the sound. When something else
  pauses the element, the browser plays it again. If that fails, voice ends.
- With `voiceInterrupt` off, speech ends no answer. The browser sends silence in place of the sound of the microphone while the
  copilot thinks and speaks, and for 500 ms after the last sound. Speech that began before the question becomes the next question,
  and its answer follows the sound of the answer before. The 20 seconds without speech start after the end of all sound. Only
  `stop` ends an answer.
- With `voiceInterrupt` on, speech ends an answer as `stop` does. Both end the present answer and the questions that wait.
  The text so far is stored with `(interrupted)` at its end, and a card that was already made appears. Each waiting question still
  gets its event `question`, and its stored answer is only `(interrupted)`. The tools that run end first, and the later tool calls
  of that round do nothing. The next question waits for this end.
- The api finds the language of a question by umlauts and two short lists of words, and it uses the voice Johanna for German and
  Dennis for English. A question without a clear language keeps the language of the answer before. The first one is English.
- The session ends after 20 seconds without speech while it listens, after 10 seconds without sound of the microphone, after 10
  minutes, when more sound arrives than the time since `ready` plus 5 seconds allows, when the browser reads too slowly, and when an
  answer to a ping is missing. A ping goes out each 15 seconds. After `pause`, the 20 and the 10 seconds do not count.
- A question with more than 4,000 characters, or a question while 8 are open, also ends the session.
- Speech that the provider cannot turn into text gets no answer. Voice goes on, with the same limits.
- An answer that ends with an error ends the session, because late messages of the provider could end the next answer. A provider
  that reads nothing for 10 seconds ends it too.
- The start stores one row for 600 seconds of listening in `model_spend`. Each response of the provider adds two rows, for the
  language model and for the spoken characters. At the daily limit, or when the spend cannot be read or stored, voice ends.
- When the api stops, it ends the session and waits until the rows of the open response are stored, within its 5 seconds.
- The log has the time from the end of speech to the first sound of each answer (`firstSoundMs`), the cause of an answer that failed
  in the platform, the code of each error message of the provider, the close code when the provider closes the connection, and the
  reason for each end. Speech that begins while an answer runs, waits or still sounds gives one line `voice detection` with its
  length (`speechMs`) and its `result`: `words`, `no words` for an empty transcript or none within 5 seconds, or `open` when the
  session ended before. Speech that begins again before the result belongs to the same line. The result is then
  `no words` as soon as each start of speech in the line has an empty transcript. A transcript is matched to its speech by the
  order of the messages only. An error code of an unexpected form is logged as `unknown`. The log holds no sound, no transcript,
  no key and no message text of the provider.

## Follow-through watches

A watch follows a move after a volume impulse and tells how it continued. The
`watch` hook of the [cycle runner](#cycle-runner)
feeds it in each M1 cycle. A caller of the rules, such as a replay, passes
completed `alert.Signal` rows to `watch.Impulse` in arrival order. An impulse
needs the signal `buy` or `sell`. The caller passes the instrument's M1
`indicator.Candle` bars in time order to `watch.Tick` with its clock, and stores
the signals of a bar before its tick.

A tick decides each completed bar that closes after the opening once, in time
order. A decision reads the newest 500 bars through its bar (`marketdata.SignalWindow`),
so a late tick needs 500 bars through its oldest undecided bar.

The direction of the first impulse is the watch direction and never changes. The
table describes an up watch. A down watch mirrors it. The first matching rule wins.

| Decision | Rule | Result |
|---|---|---|
| `reversal` | Two consecutive closes at least 0.3 ATR beyond the line of the judged alert, or one with a volume ratio of at least 1.5. The bars come after the bar of that alert. | `concluded` |
| `exhausted` | After a confirmation, two consecutive bars each close within the range of the bar before, with a volume ratio below 0.8. RSI14 is at or above 70 on the second bar (at or below 30 for a down watch). | `concluded` |
| `retraced` | The close is at or below the open of the first of the two impulse bars. | `discarded`, silent |
| `confirmed` | The high is above the highest high of the 20 bars before, with a volume ratio of at least 1.5. At most two per watch. | Update |
| `pullback` | After a confirmation, the low reaches the supertrend line and the trend is still up. At most one per watch. | Update |
| `unconfirmed` | No confirmation exists on the first bar that closes 30 minutes or more after the opening. | `discarded`, silent |
| `observe` | No other rule matches. | Silent |

The judged alert is the opening impulse until an M1 flip against the watch
direction was sent (`notified=1`) or passed the filter while its pair was muted.
From the bar of that flip on, the newest such flip is judged. The line of the alert is the M1 supertrend value (10, 3) on the
newest bar whose trend has the direction of the alert, from the bar on which the
alert closed. ATR is ATR(14), and the volume ratio compares with the 20 bars
before. A rule without its inputs does not fire.

Each audit row stores the bar, the decision and its inputs. `watch.Message`
renders the text of an update or a conclusion from the stored watch and row.

`watch.Tick` queues one message for the [alert delivery](#alert-delivery) in the
transaction that stores a decision with a text, while Pushover is on. The kind of the event is `watch-<watch id>`, and its link
opens the instrument on M1. The no-trade gate (`noTradeGateEnabled`) keeps the
message of a bar with a wide spread or a close in a thin hour back. The decision
stays the same, and its inputs name the reason in the optional field `muted`. A
decision that was stored without a message is never sent later. A message needs
no model call. No separate setting turns the watches off.

An update restarts the 90-minute idle timer from the close of its bar. A distinct
impulse restarts the 90-minute idle timer, capped at four hours from opening. A
missing M1 close gets one minute to arrive, then the watch waits for data. The
next fresh tick checks the original deadline. The hard cap always applies. Only the first ten openings per UTC day are admitted.
Run a coincident tick before an impulse so the expiring watch receives its
final bar. If an impulse returns `watch.ErrTickRequired`, its transaction
rolled back. Supply that timestamp's tick and retry the same impulse.

The replay test plays the real WTICO/USD M1 bars of 2026-10-01 from 05:38 to
07:29 UTC (`internal/watch/testdata`, with 500 earlier bars or more as warm-up). It
proves the rules on this one event only. The watch of the 05:39 buy impulse reports
the 06:01 sell flip as invalidated on the bar of 06:08.

`GET /api/v1/watches` lists the newest 20 watches in opening order, with triggers and their signals in arrival order. The
field `events` holds the audit rows of the watch except `observe`, in bar order. Each event adds two fields to its audit
row: `text`, the message, which is empty for `retraced` and `unconfirmed`, and `delivery`, the status of its delivery row
(`pending`, `sent`, `failed`, or empty without a row).
`GET /api/v1/watches/{id}/audit` returns the selected watch's bars, decisions and inputs, also for an older watch.

The Alerts page of the console lists these watches, newest first. The instrument page shows the watches of its
instrument among these 20, and no card when there are none. Each watch shows its direction, state, opening time and
steps: each impulse at the time it reached the watch, and each event at the close of its bar. An open watch shows both
deadlines, a watch that waits for data shows only the latest end, and an ended one shows the reason in plain words.
Under a message stands its delivery: `pending`, `sent`, `failed`, `not sent`, or `muted` with the no-trade reason. The
list is read-only and refreshes every 30 seconds. After a failed read the card shows the error and keeps the last loaded
watches.

The feed of the Alerts page has one row for each event with a text. It shows the newest 10 rows first and the rest after a
press on "Show all". The row shows the start time of the bar, the text and the delivery, and links to the instrument on M1.
While a console tab is open, a new event also raises one browser
notification in each browser that has the signal preference in Settings on, whether or not a Pushover message was queued.
An event is new for 30 minutes after its bar opened. A muted event raises none. When the read fails, the feed names
"Follow-through watches" as not loaded and keeps its other rows.

Known limits:

- A late bar is still decided and its message queued. The dispatcher ends a message whose bar opened more than three
  minutes ago as `failed` with `stale`. With an M1 cadence of more than one minute, most messages are therefore not sent.
- Without a watched M1 pair no M1 cycle runs, and an active watch keeps its state. The next M1 cycle decides the missing
  bars and ends the watch if a deadline has passed.
- A bar is decided once. When the flip hook failed or missed the cycle of a bar, its decision can lack the flip of that
  bar.

## Alert delivery

`internal/alert` delivers alert events. The paper ledger enqueues the drawdown halt notice, the notice of the
stop at equity 0 or lower and the bot pause notice. The pullback recorder, when it is on, enqueues its
[setup and close messages](../docs/research/experiments/pullback/forward-test.md#messages).
The [weekly strategy review](#weekly-strategy-review) enqueues its message, and the
[watch of the Alpaca account](#watch-of-the-alpaca-account) the notice of a stop. The `rules` hook enqueues the new fires of
the [alert rules](#alert-rules) without a model call. The `watch` hook does the same for the updates and conclusions of
the [follow-through watches](#follow-through-watches).
The flip hook enqueues flip and impulse alerts in the transaction that records them, after the LLM filter judges the
flip outside the write lock (`internal/api/flip_judge.go`). The flips of the watched pairs therefore make paid filter
calls, unless the provider settings turn the filter off; `botModelCalls` does not cover them. When the filter is
off, flips go out unfiltered. [Job owners](../docs/job-owners.md#alerts) lists the provider settings. A pair in the setting `mutedPairs` still gets its verdict and its stored signals, but the flip hook
enqueues no flip or impulse alert for it. The other producers do not read `mutedPairs`.

- `alert.Enqueue` writes one `pending` row in `alert_deliveries` per enabled adapter, inside the producer's
  transaction. The only adapter is Pushover, enabled by `PUSHOVER_ENABLED`. It reads `PUSHOVER_TOKEN` and
  `PUSHOVER_USER` from the settings store on every send and never writes them to a log or an error.
- The api runs the dispatcher every 2 s. Each send has a 5 s deadline. A failed send is retried after 10 s and
  then 20 s, and the row ends `failed` after attempt 3. An alert more than 3 bars old ends `failed` with
  `stale` and is not sent. A dispatcher that stops mid-send leaves the row due again after a 30 s lease, so
  such an alert can be sent twice.
- `GET /api/v1/alert-deliveries?alert=<id>` returns `{"alert": <id>, "deliveries": [{"adapter", "status",
  "attempts", "lastError"}]}`, one entry per row. It answers 404 for an unknown id and 400 for a missing or blank
  `alert` parameter. The id is `<instrument>|<timeframe>|<bar time RFC 3339 UTC>|<kind>`, URL-encoded.
- A rule fire has the kind `rule-<rule id>`, so two rules on one bar give two messages. The text is
  `WTICO/USD M5 alert rule 3 fired at close 91.5`, and the link opens the instrument at the timeframe. The fire and its
  row commit in one transaction, which also reads the Pushover flag. A fire that was stored without a row
  never gets one later. A queued message is still sent after a mute, an edit or a delete of the rule. A failed send changes no fire and no later evaluation.
- `POST /api/v1/recheck` takes `{"instrument", "granularity", "tz"}`, all required, with `tz` an IANA zone name.
  It asks the recheck gate about the newest supertrend flip of the view, or the flip at `?signal=<time>`. It
  writes one `rechecks` row and never changes the `signals` or `signal_snapshots` rows. It returns `{"ok": true,
  "verdict", "reason", "at", "promptVersion"}`. It answers 400 for a missing field, a `tz` of `Local` or an
  unknown zone, and an impulse signal; 404 when the view has no flip or `?signal=` names none; and 502 when the model call fails.
- Links use the `consoleUrl` setting, or `http://127.0.0.1:3737` when it is unset. A Pushover message
  leaves out a loopback link. The bot pause notice links to `/settings#bots`, the old address of
  the bots, which the console changes to `/bots`. The drawdown halt notice
  and the notice of the stop at equity 0 or lower link to `/portfolio`. When `consoleUrl` cannot be read, all three use
  the default address, so the pause and each halt still take effect. The notice of an Alpaca stop links to
  `/portfolio/alpaca`.
- `/api/v1/health` lists `filter_failing` in `degraded` when the LLM filter failed for
  every judged flip at the newest three bar close times of all pairs. Flips that close together count once, so one
  short outage does not raise it. Failed flips from an import of a Node database count too, so the condition can
  appear right after the import. Muted, duplicate and backfilled flips, impulses and failures whose stored reason names the daily
  model cap do not count; `model_cap_reached` reports the cap. An answer of the fallback provider is a verdict. The
  condition clears when a flip that closed at or after the oldest of those three close times gets a verdict or is
  sent with the filter off, and 24 hours after the newest failed flip closed.
  Its `detail` names the cause in one fixed sentence, from the stored reason of the newest failed flip. The causes are an
  overloaded provider (HTTP 529), too many requests (429), a refused API key (401 or 403), a fault of the provider
  (another 5xx), another HTTP status with its number, no answer in time, an answer without a verdict, a provider that is
  not set up, and a pause of the calls after five failures in a row. Any other reason reads `The model call failed.`
  When both providers failed, the sentence describes the second one. The stored reason itself never appears in the
  answer. The Desk, the watchdog and the copilot get the same `detail`.
  The watchdog pushes and clears it like its other conditions. After 24 hours, `Pipeline recovered` only means that no
  counted flip closed for a day; the filter can still be broken. A failed read of the signals is logged and raises
  nothing.

## Price sources

Each instrument belongs to one source, and the bars of two sources never mix. `internal/marketdata/source.go` holds the
rules. The program has two sources: `oanda` and `alpaca`, see [Prices of Alpaca](#prices-of-alpaca).

- A source is a `marketdata.Source` with `Info`, `Bars`, `Quote` and `Delay`. `marketdata.Feeds` holds the sources of one key
  owner and chooses the source of each instrument. `cmd/api` creates one `Feeds` and gives it to the keeper, both caches of the
  chart and the live price. The recorder of the daily research and the chat rates keep their own requests.
- The row in `instruments` holds `source` (default `oanda`), `provider_symbol` (the name at the source, NULL means the same
  as `symbol`) and `kind` (`cfd`, `etf`, `stock` or `crypto`, default `cfd`). A trigger refuses an update of `source`: add a
  new instrument. `provider_symbol` can change.
- A new source has a reserved prefix: `alpaca` has `ALP`, `alpaca_all` has `ALA` and `massive` has `MAS`. A new symbol is the
  prefix, a slash and 1 to 16 characters from `A-Z` and `0-9`. `marketdata.NewSymbol` leaves out the other characters of
  the ticker, so `BRK.B` becomes `ALP/BRKB`. `marketdata.AddInstrument` stores the row. It refuses a taken symbol and the
  prefix of another source: choose another symbol.
- A symbol without a reserved prefix goes to `oanda` when it has no row or when its row cannot be read. The read of the row
  takes at most 1 s. A symbol with a reserved prefix, in upper or lower case, is refused in both cases and never reaches
  `oanda`. An instrument whose source the program does not have is refused as well.
- After a refusal, the keeper lists the pair as failing. Without a row, the live and price routes answer 404. With an
  unknown source, the price route answers 502, and the live route answers 503 when no fresh bars are stored. To recover,
  remove the pair from the watched pairs. The keeper log and the 502 answer say so. The pair also stays failing while it
  has a `bot.bots` entry, stored bars or an open shadow position, so remove the entry and the bars and close the position
  as well.
- The keeper serves the pairs of `oanda` first and then the watched pairs of the new sources. A pair of a new source that
  nobody watches gets no request, also when it has stored bars. When it is watched again, the keeper loads the bars since then.
- All new sources together get at most 30 s per sweep. After a slow part of `oanda` they get less, so their time ends 5 s
  before the next sweep is due. A request starts only while 10 s of this time are left. The other pairs wait for the next
  sweep, which starts with the pair that has waited longest. A pair that waits keeps its last
  fault in health, and each sweep judges by its newest stored bar whether it is stale.
- `settings.NoSignals` names the instruments of the new sources by their prefix. `settings.WriteTx` refuses a new default pair
  of them with `settings.ErrNoSignals`, and a watched pair of `alpaca_all` or `massive` as well. This covers the
  settings routes and the cards of the
  copilot, and the pages Bots and Settings show the text. The instrument page offers no agent and no prediction there,
  and says so.
  `noSignals` in `web/lib/api.ts` holds the same prefixes. [Paper bots of Alpaca](#paper-bots-of-alpaca) names the pairs that can have a bot. A bot without a `bots` map and with an
  empty `bot.watchers` trades every watched pair, so it cannot be switched on while such an instrument is watched. The api
  adds no agent there and starts no run, also for a demo snapshot, an engine event or a bot decision. `POST /api/v1/predict` answers 400 with the same text. An alert rule there would
  never fire, so `POST` and `PUT /api/v1/alert-rules` answer 400 with this text, and the copilot shows no card for such a rule. A stored
  rule can still be listed, muted and deleted. Signal alerts, a chart and a price stay possible.
- The `feed` of a bot decision is the source of its instrument.
- `marketdata.Upsert` stores a bar of a new source only while its instrument has a row, so a sweep that still runs brings
  nothing of a [removed instrument](#add-a-stock-or-fund-by-its-ticker) back.

The rules below hold only for new sources. The requests, bars, prices and waits of `oanda` do not change.

- The kinds `etf` and `stock` trade from 9:30 to 16:00 New York, and to 13:00 on a short day. The kind `crypto` trades
  always. `specialDays` in `internal/marketdata/calendar.go` lists the holidays and short days from 2026 to 2029. Every
  other weekday counts as a normal session, also outside these years.
- Update the calendar once per year. The exchange lists the next three years on
  [Holidays and trading hours](https://www.nyse.com/markets/hours-calendars). Add the new year to `specialDays`, its
  number of holidays to `TestEachSpecialDayIsAWeekday`, and its last day to `TestTheCalendarEndsWithItsLastListedYear`.
  Also move the dates in `TestHealthReportsTheEndOfTheCalendar` and in the row "a weekday after the last listed year" of
  `TestCalendar`.
- From 60 days before the end of the last listed year on, `/api/v1/health` lists `calendar_ends` in `degraded` when the store
  has an instrument of the kind `etf` or `stock`. The text names the last day. To recover, install a version with the next
  dates. After the last day, a holiday looks like a day without prices.
- The keeper follows the calendar for each watched pair of a new source. It asks in the first round after a bar
  is due, so 5 s after the end of the bar plus the delay. It asks once more 15 minutes after the close plus the delay, and
  then not until the first bar of the next session is due. After a start of the api, when a pair comes back into the
  sweep, and when a removal deleted the bars of a pair that is watched again, it asks once at any time, which also loads the
  bars that are missing.
- The first load of a pair without a stored bar covers the newest 1,500 session intervals. An interval without a trade has no
  bar, so a pair with a trade in every third interval has the 500 bars of a flip at once. Each later request starts two bars
  before the newest stored bar and brings all bars since then. So it loads an outage of any length that the source answers, and
  a late correction replaces the last stored bars. A stored flip and a booked trade stay. The keeper does not look for older
  corrections or gaps.
- Alpaca adjusts its bars for splits, also the old ones. So the keeper compares the closes of the stored bars of an `etf` or a
  `stock` with the same bars in each answer, before it stores the answer. The price basis has changed when at least two bars
  differ by the same factor within 0.5%, and this factor is more than 1% away from 1. It has also changed when the factor of each
  common bar is 1.4 or more, or when each one is 1/1.4 or less. These factors can differ, because a source rounds the prices of
  a split to cents. This second rule also holds for one common bar. The keeper then stores nothing of this pair, and
  `feed_unreachable` names it. To recover, remove the instrument in Settings and add it again.
  ["Remove"](#add-a-stock-or-fund-by-its-ticker) deletes the stored bars and also takes the pairs of the instrument out of
  the watched list.
- When the running session opens at 1.4 times the close before it or more, or at 1/1.4 of it or less, a split can be missing in
  the older bars of the source. The keeper then stores nothing before the end of this session, and the pair becomes stale. After
  the end, it stores all bars unless the source has changed its older bars. A correction of one bar, a dividend and a smaller
  gap are stored at once.
- When the newest bar is missing in a good answer, the keeper asks once more in the next round, because a source can deliver a
  bar late. It also goes on in the next round when a source cuts a long answer. After an error it asks again in each round,
  also at night, and the pair is failing until the next good answer. The pair is stale while more than 3 of the newest
  bars of the running session are missing. While the market is closed, no pair becomes stale. Each round judges
  this also for a pair that still waits for its turn. Such a pair keeps its last fault until then.
- `Feeds` calculates the start of the wanted number of session bars, and the source returns all bars from there on.
  `Feeds` drops the bars outside the session, off the time grid or without a price above 0, and the bars that are not
  complete. After that, it keeps the newest wanted bars. A bar is complete when its end plus the delay of the source is not
  after now. The method `Delay` of the source names this delay. While the delay is not known, the method returns the
  longest possible delay, and this rule uses it.
- `etf` and `stock` have the timeframes M1, M5, M15 and M30. `crypto` has M1 to M59 and H1 to H23. `Feeds` refuses the others
  without a request.
- A `marketdata.SourceError` has one of the reasons `no_key`, `key_refused`, `plan_missing`, `limit_reached`, `timeout`,
  `unreachable`, `server_error`, `bad_answer` or `unknown_symbol`, and its text is only this reason. `Feeds` turns each
  other error of a source into `timeout` or `bad_answer`, so no text of a provider reaches a route or a log. A request ends
  after 10 s, also for the chart, and after 5 s for the price.
- A Desk tile shows the last complete bars. An instrument page also shows the [unfinished bar](#unfinished-bar-of-an-alpaca-instrument),
  for which it reads the M1 window too. After a good read, they ask again 5 s after
  the next bar is due by the calendar, so a closed market costs one read per pair after a start of the api. After a failed
  read, the page asks again after 8 s and the tile after 2 minutes, and the last good window stays. An answer without a
  usable bar counts as a failed read. Only for M1, the page then asks again 5 s after the next minute is due, at the latest
  after 2 minutes.
- A source can deliver a bar late. When the newest bar that has ended is missing in a good answer, the page and the tile
  show the other bars and ask once more after 2 minutes, or when the next bar is due if that is earlier. An interval
  without a trade therefore costs at most one extra read.
- In a price, `bid`, `ask` and `spread` are `null` when the source does not send them, and the page then shows no spread. A
  price without a time is refused. A price, also a failed one, is asked again only after `SourceInfo.QuoteEvery`, at least
  3 s. The console polls every 2 s, so the next poll gets a slow answer. On the Desk, only an instrument whose price is on
  the screen or at most 200 px above or below it asks for its price. While the market is closed, no request for a price leaves, and the
  price route answers 502 with the code `market_closed`. The page then shows "market closed" with the time of the last
  candle. The field `last` of this answer holds the last price: `mid` is the close of the newest complete M5 bar, and `time`
  is the end of this bar. It comes from the same bars as the M5 chart of a Desk tile, so the polls share its reads. `last`
  is absent while no bar is there, for example during the first read. The Desk shows `last` in grey with its weekday and
  time, and the tooltip says "Market closed, last price" with the full time. Without `last`, it shows "Market closed" in
  small grey letters. The last price moves no candle, and the live price replaces it when the market opens.
- The live and price routes wait at most 0.9 s in all for a source. After this wait, the price route answers 502 with `timeout`,
  and the live route shows the last good window, if any. The read goes on, and the next poll gets its result. At most 4
  window reads of all new sources run at the same time, apart from the 4 places for the tiles of `oanda`.
- While the first window of a pair is still read, the live route answers 503 with the code `candles_loading`. The page and
  the tile keep their loading state and ask again after 2 s. This request joins the running read. When the read fails, the
  route answers `could not be loaded` without a code, and the console shows this at its normal pace.
- For a timeframe that the kind does not have, the live route answers 400 with the code `no_timeframe`. The Desk tile then
  says "This instrument has no H1 candles. M1 to M30 work." and asks no more until another resolution is chosen.

### State of OANDA

The box "OANDA prices" under **Settings → Providers** says how the last check of the prices ended, when it ended and how many
instruments OANDA has. A check is one sweep of the [candle keeper](#candle-keeper). The box reads its state every 30 seconds
while the tab of the browser is visible, and at once when you return to the tab. While its dialog "Switch OANDA off?" is open,
it reads nothing. After a failed read it shows "State unknown".

| Route | Answer |
|---|---|
| `GET /api/v1/sources/oanda` | `id`, `name`, `state` (`ok`, `fault`, `unknown`), `checkedAt`, `failing`, `stale`, `instruments`, the number of instruments, and `instrumentUses`. `instrumentUses` lists each instrument with `symbol`, `name` and its `uses`, each with `symbol`, `use` and `recovery` (see [Hidden instruments](#hidden-instruments)). `failing` and `stale` are lists of pairs with `symbol`, `name` and `granularity`. `checkedAt` is the end of the newest sweep, or null while no sweep has ended since the start of the program or the newest one started before the last [switch](#switch-oanda-off). `offSince` is the time since when OANDA is switched off, or null. `holding` lists the uses that forbid to switch it off, in the form of `uses`. `alertRules` is the number of alert rules for its instruments that have not expired. |

- The route reads only the newest sweep and the store. It sends no request to a provider and does not wait for
  Alpaca. The pairs of other sources are left out.
- `unknown` means that no sweep has ended since the start of the program, that the newest one started before the last switch, or
  that it ended more than 5 minutes ago. In the last case, `failing` and `stale` are still those of this old sweep.
- `fault` means that the newest sweep has an OANDA pair in `failing` or `stale`. Both follow the rules for a pair of
  `feed_unreachable` and `feed_age` in the [candle keeper](#candle-keeper). The keeper tries again by itself.

### Hidden instruments

"Choose instruments" in the box "OANDA prices" opens a list with one checkbox for each instrument of OANDA. Each change is
saved at once. A hidden instrument is left out of the answer of `GET /api/v1/desk`, and so of the Desk and of the lists of
instruments in the console. A list that is already open keeps it until the page is read again. Its page still opens by its
address and shows the stored history. The program requests no prices for it, see [Prices that are off](#prices-that-are-off),
and keeps its history. The realized
result in the head of the Desk still counts its closed trades: `realized`, `trades` and `wins` beside `instruments` in the
answer are the sums over all instruments.

The setting `oandaHidden` holds the choice as a list of symbols, for example `["XAU/USD"]`. It refuses a symbol of another
[price source](#price-sources) and a list of more than 200 symbols. Without a stored list, or with a stored value of a
wrong form, all instruments are shown.

An instrument in use is always shown, also when it is in the list. Its checkbox is disabled, and the box names each use and
what ends it. When the last use of an instrument in the list ends, the instrument is hidden again.

| Use | What ends it |
|---|---|
| Open paper position or open agent position | Wait until its stop or target closes it. |
| Paper bot that is on, also a flat bot | Switch the bot off, then stop watching the pair. |
| Watched pair | Stop watching the pair. |
| Default pair, which the program watches while no other pair is watched | Watch another pair first. |
| Alert rule that has not expired, also a muted one | Delete the rule or wait until it expires. |
| Agent that is on | Switch the agent off. |

The bot does not settle a paper position without a timeframe, and a [balance reset](../docs/job-owners.md#balance-reset)
closes it together with every other open Go position.

A write that newly hides an instrument in use is refused with `409` and `prices_in_use`.
[Write preconditions](docs/write-preconditions.md#settings-route) holds the exact rule.

### Switch OANDA off

The button "Switch off" in the box "OANDA prices" stops the prices of all OANDA instruments. A dialog first names the watched
pairs, the number of alert rules and the agents that are on, because they get no new candles. "Switch on" needs no dialog. The
setting `oandaOff` holds the choice, `true` or `false`. No stored value, or one of another type, means that OANDA is on.

- While a bot of an OANDA instrument is on, or a paper or agent position of one is open, the button is disabled and the box
  names what holds OANDA on. While OANDA is off, no bot of an OANDA instrument can be switched on. Both writes are refused with
  `409` and `prices_in_use`. A bot of an Alpaca instrument does not hold OANDA on, and it can be switched on while OANDA is off.
- After "Switch on", the state is `unknown` until a sweep ends that started after the switch.
- Nothing is deleted. Alert rules wait for data and can expire. Alpaca, the news and the daily index test go on.
- `GET /api/v1/health` has the field `oandaOff`, and the Desk says that OANDA is off. While it is off, health reports no feed
  fault for an instrument without prices. It still reports a fault for an instrument that gets its prices because a position is
  open, and when no sweep has ended for more than 5 minutes.

### Prices that are off

`Feeds.find` in `internal/marketdata/source.go` lets no request to OANDA pass for a hidden instrument without a use, and
while OANDA is off for any instrument without an open position and without a bot that is on. An open position always gets
its prices, also one that opens after the switch. When the settings or the uses cannot be read within 1 second, the request
leaves.

- The candle keeper leaves out such a pair. The pair is neither failing nor stale, and the first sweep after the return asks at
  once.
- The live route, the price, a new prediction and a new run of an agent answer with `prices_off` and a fixed sentence when the
  store has no current bar for them. The HTTP status is the one of an answer without data: 503 for the live route and a run,
  502 for the price, 404 or 503 for a prediction. The tiles of the Desk and the page of the instrument show the sentence.
- A signal from the time of the pause gives no message later, because the dispatcher sends nothing for a bar older than three
  bars.

After the return, the keeper loads up to 2,500 bars from the end and up to 2,500 bars from the start of the pause. The bars between
them stay missing.

| Timeframe | Longest pause without missing bars, for a market that never closes |
|---|---|
| M1 | 3 days 11 hours |
| M5 | 17 days 8 hours |
| M15 | 52 days |
| M30 | 104 days |
| H1 | 208 days |

### Prices of Alpaca

The source `alpaca` gives the prices of the exchange IEX without delay. IEX works in every data plan of Alpaca, and it has
only a small part of the trades. Bars are adjusted for splits. The source uses the key of the
[Alpaca test account](#alpaca-test-account) and reads it for each request, so a new or removed key works without a restart.
Without a key, no request goes to Alpaca. `internal/marketdata/alpaca_source.go` connects the data client in `alpaca.go` to
`Feeds`.

To see the first funds:

1. Run the owner check below before the first use of a key.
2. Connect the test account under **Settings → Providers**.
3. Press "Add first funds" in the card "Alpaca prices". This adds SPY, QQQ, GLD and USO as `ALP/SPY`, `ALP/QQQ`, `ALP/GLD` and
   `ALP/USO`. Nothing is added without this click. The button goes away when all four funds are there.
4. Open a fund by its link in the card. To see a fund on the Desk, enter its ticker in the box
   "Find an instrument" there. The search finds it with any choice of the filters.

A fund has a chart in M1, M5, M15 and M30 and a price. From a Desk tile, the page opens with the
timeframe of the tile. Without a timeframe in the address, and when the fund does not have this timeframe, it opens with M5.
The buttons above the chart choose another timeframe, and the address keeps it, for example
`/instruments/alp-spy?granularity=M15`. The program stores the bars of a fund only while its
[signal alerts](#signal-alerts-of-alpaca) are on.

The price `mid` of an Alpaca instrument is always the last trade, and `time` is the time of this trade. `bid`, `ask` and
`spread` come from the newest quote, so the page shows a wide spread beside the price. They are `null` when a side is missing
or the bid is above the ask. An answer without a trade is a `bad_answer`. When the last trade is older than 15 minutes during
the session, the Desk shows the price in grey with the weekday and time of the trade, and the page says for example
"last trade Wed 21:58" in place of "live · updated". With "Split", an OANDA price that is more than 15 minutes old is also
grey with its weekday and time. For each other price of an open market, the tooltip on the Desk says
"Live price" with the time of the price.

| Route | Answer |
|---|---|
| `GET /api/v1/sources` | `sources`, a list with the source `alpaca`: `id`, `name`, `state` (`ok`, `fault`, `off`), `reason`, `since`, `delay` in seconds, and its `instruments` with `symbol`, `name`, `ticker` and, while a paper position is open, `closing`. The ticker is the name at Alpaca, for example `BRK.B` of `ALP/BRKB`. `reason` is null for `ok`, else one of the reasons above. `since` is null when the start of the state is not known. |
| `POST /api/v1/sources/alpaca/first-instruments` | Adds the four funds in one transaction and answers `instruments`. While the source does not work, it answers 409 with `source_not_working`, stores nothing and names the recovery: connect a key, or try again later. |

- The state is the result of the newest request with the stored key. When none exists, the route asks for
  the price of SPY and waits up to 10 s. It asks again one minute after a fault, and after the reset time when the request
  limit is reached. No answer holds a key or a text of Alpaca, except the checked name and exchange of a
  [stock or fund](#add-a-stock-or-fund-by-its-ticker).
- A refused, unknown or unusable answer for another ticker than SPY is a fault of that instrument only. It ends no fault of
  the source, and after a good state the next read of the state asks for SPY.
- The card reads the state again after each change of the key, and every 30 seconds during a fault or after a
  failed read.
- The whole program shares one data client, which sends one request at a time and keeps the request limit of Alpaca. After a
  timeout or a broken connection, it sends nothing for one minute. A server error or a refused request pauses only the same
  request for one minute. A chart or a price that gives up after its own limit does not end the request, so a service that
  hangs also causes the pause of all requests.
- Two installations with the same key share its request limit.

The owner check sends each field of the data client with your key. It asks only for SPY, QQQ, GLD and USO, so it does not
test a ticker with a dot:

```bash
bash platform/scripts/alpaca-fields.sh
```

It asks for the key ID and the secret, sends up to 19 requests and stores nothing. It shows the HTTP status, the number of rows,
"more pages" and the error code. It shows no key and no price, and the key does not appear in the list of running programs.

| Result | Meaning |
|---|---|
| Each `iex` line and both page lines: HTTP 200 with rows | The fields are accepted. |
| "more pages" on a line `bars` | The window needs more than one page. The client reads up to three. |
| Each line with `sip` or `delayed_sip`: HTTP 403 or 422 | Normal for an account without these feeds. The program does not use them yet, and the first funds need only the `iex` lines. |
| HTTP 400 on any line | A field or value is wrong. Report the line before you add the funds. |

#### Unfinished bar of an Alpaca instrument

`GET /api/v1/instruments/{slug}/live` without `tile=1` ends with the unfinished bar, marked with `complete: false`. The chart
draws it dashed and moves it with the live price. This also holds for a pair whose bars are stored. `liveFromStore` in
`internal/api/live_store.go` builds the bar new for each answer and stores nothing:

- The bar starts at the time of the answer minus 5 s, cut to the timeframe, and exists only when it lies fully inside a session.
- It consists of its finished minutes from the M1 window in memory. The newest trade is added when it lies in the bar and no
  finished minute holds it already.
- Without a finished minute, as always on M1, it opens at the close of the bar before it in the same session, else at the
  trade. Without a minute and a trade, there is no bar.
- While the finished bar before it is late, that bar stays in the chart as a second dashed candle. After the close, the last
  bar of the session stays in the same way.
- When the newest read of the minutes failed, was empty or still goes on, the answer has no unfinished bar.

The browser keeps the highest and the lowest price that it saw in the bar. After a reload, only the finished minutes and the
newest trade count. Signals, alerts, agents, predictions and bots never get this bar.

#### Add a stock or fund by its ticker

While the source works, the card "Alpaca prices" has the field "Ticker or company name". Enter for example AAPL and press
"Find", or type a name and [choose a match](#find-a-stock-or-fund-by-its-name). A dialog shows the ticker, the name and the
exchange. "Add" stores the instrument, and nothing is stored before. The new instrument
has the same charts, the same price and the same [signal alerts](#signal-alerts-of-alpaca) as the first funds, and it can have
[paper bots](#paper-bots-of-alpaca). It has no agents, predictions or alert rules.
The card also writes it into the favourites of the Desk in this browser, so the Desk "Standard" shows it with each filter.
"Split" shows it under "All instruments" and under its category "US stocks" or "Funds", also with "Mine". An open Desk in
another tab can overwrite this entry. To see the instrument then, enter its ticker in the box "Find an instrument" on the
Desk.

"Remove" beside an instrument deletes it after a dialog, also a first fund, also without a key and during a fault. Its page
and its price then answer 404. "Add first funds" brings a removed first fund back. The removal has three steps:

1. The api checks that no bot of the instrument is on and that a pair of another instrument is watched. The default pair
   counts as watched while no other pair is.
2. It closes each open paper position at the last stored close of its pair, with the reason `removed`. A position whose pair
   has no stored bar closes at its last mark. The dialog names the prices.
3. One transaction repeats the checks and makes sure that no paper position is open. It takes the pairs out of the watched
   and the muted list, removes the entries of bots that are off and the leverage of the instrument, and deletes the
   instrument with its candles, spreads, signals, signal snapshots and rechecks.

The card reads the list again before the dialog opens, so the dialog also names a position that was opened later. When this
read fails, an instrument with a known position stays. An instrument without a known position can still be removed, and the
dialog then names no position.

Decisions, trades and chats of the instrument stay. When the program stops between the steps 2 and 3, the position is closed
and the instrument is still there. Press "Remove" again to finish the work. No position is closed twice.

The routes need the login when one is configured, and no operator token. No token is needed, because they send no order to
Alpaca. A removal can close paper positions, which changes the paper balance.

| Route | Answer |
|---|---|
| `POST /api/v1/sources/alpaca/instruments` with `ticker` | `asset` with `ticker`, `name` and `exchange`. Stores nothing. |
| The same with `"confirm": true` | Asks Alpaca again, stores the instrument and answers `ok` and `instruments`. An instrument that exists gives the same answer without a request and stays as it is. |
| `DELETE /api/v1/sources/alpaca/instruments/{ticker}` | Removes the instrument and answers `ok` and `instruments`. An instrument that does not exist gives the same answer. |

An entry of `instruments` also has `closing` while the instrument has an open paper position. It lists the price at which a
removal closes each position.

A ticker has 1 to 5 letters, then optionally a dot and 1 to 3 letters. The api removes outer spaces and accepts small
letters. A refused request changes nothing, with one exception: when a bot is switched on or a position is opened during a
removal, the positions that it closed before stay closed.

| Refusal | Status and code | Recovery |
|---|---|---|
| The ticker has another form | 400 `invalid_ticker` | Write it as Alpaca does, for example AAPL or BRK.B. |
| Alpaca does not know the ticker | 404 `unknown_ticker` | Check the spelling. Some tickers with a dot cannot be added. |
| Not active, no US stock or fund, or traded over the counter (`OTC`) | 422 `ticker_not_supported` | Choose an active US stock or fund of an exchange. |
| Without `confirm`: the instrument exists | 409 `instrument_exists` | Open it in the list. |
| Another instrument has the symbol: `ABC.U` and `ABCU` both give `ALP/ABCU` | 409 `symbol_taken` | Remove the instrument that the text names. |
| 16 instruments are added | 409 `instrument_limit` | Remove one of them. |
| Removal: a bot of the instrument is on, only its pairs are watched, or a position was opened during the removal | 409 `instrument_in_use` | Switch the bot off, watch another pair first, or remove the instrument again. The text names the cause. |
| No connected account | 409 `alpaca_not_connected` | Connect a test account. |
| Alpaca refused the key | 422 `alpaca_key_refused` | Create a key in the test account. |
| Too many requests, or no usable answer within 10 seconds | 502 `alpaca_unreachable` | Try again later. |

At most 16 instruments can be added beside SPY, QQQ, GLD and USO. A visible instrument needs at most 6 prices and one
window in M1 per minute, which is 7 requests. The 20 instruments together need 140 requests per minute, and 160 in the first
minute, which has one more window for each. The keeper adds at most 20 for the watched pairs. An open page on M5, M15 or M30
adds at most one window in M1 per minute, beside the window of its own timeframe. With 20 watched pairs and one open page,
`TestTwentyAlpacaMarketsKeepTheRequestLimit` counts at most 182 requests in 60 seconds. The free plan of Alpaca allows 200.

A name with the word ETF, ETN or Fund puts the instrument into the market "funds" of the Desk, and each other one stands
under "stocks", or "US stocks" with "Split". When a company changes its ticker, its instrument shows no price any more, or later the prices of another
company that gets the old ticker. Remove the instrument and add it again with the new ticker.

#### Find a stock or fund by its name

From 2 characters on, the field "Ticker or company name" shows at most 8 matches with ticker, name and exchange below it. A
click on a match does the same as "Find" with its ticker: Alpaca is asked again, and nothing is stored before "Add". The
button "Find" still takes only an exact ticker. The [rules of the instrument search](#search-for-an-instrument) also decide the
matches and their order here, so "iphone" shows AAPL. Two rules differ. The market of an instrument is not searched here. A
ticker that starts with the whole text comes first, then a company whose name starts with it, then each other match. "micro"
therefore shows Microsoft before a company with the later word "Micro". The field takes no text while the card searches, adds
or removes.

`GET /api/v1/sources/alpaca/names?q=` answers at once with `state` and `matches`, a list with `ticker`, `name` and `exchange`.
`loadedAt` is the time of the list and is missing while there is none.

| `state` | Meaning | The card shows |
|---|---|---|
| `loading` | The first list loads. The card asks again every second while the field has text. | "Loading the list of names…" |
| `ready` | The matches come from the list, also from an old one after a failed load. | The matches, or "No name matches. An exact ticker still works." From an age of 2 days on, also the date of the list |
| `failed` | There is no list. The card shows the same text for an answer that it cannot read. | "Names cannot be searched right now. An exact ticker still works." |

| Refusal | Status and code | Recovery |
|---|---|---|
| The text is empty or too long | 400 `invalid_query` | Type 1 to 60 characters. |
| No connected account | 409 `alpaca_not_connected` | Connect a test account. |

- The list holds the active US stocks and funds of each exchange except `OTC` that have a readable name and a ticker of the
  form above. The api keeps it only in memory. After a restart, the next search loads it again.
- The first search starts the load, and all searches share it. A browser that goes away does not end it. The load ends after
  30 seconds or above 16 MB, and each other request to Alpaca still ends after 10 seconds.
- A search more than 24 hours after the last load starts a new one and answers from the old list. After a failure, a search
  starts the next load at the earliest after one minute.
- A search in 13,000 names must take less than 50 ms. To measure it, run
  `go test ./internal/search -run '^$' -bench Names` in `platform`.

#### Signal alerts of Alpaca

Open the page of a fund or a stock, choose a timeframe and tick "Signal alerts". The keeper then stores the bars of this pair,
and the program records each flip and sends its message after the alert filter. The card "Signal alerts per instrument" on
the Alerts page lists an instrument of Alpaca only while one of its pairs is watched, and has the column M30 only then. The signals
also work while OANDA is switched off.

| Refusal of `PATCH /api/v1/settings` | Status and code | Recovery |
|---|---|---|
| A timeframe other than M1, M5, M15 and M30 | 400 `alpaca_timeframe` | Choose one of these four. |
| Pair 21 of Alpaca, counted over all instruments and timeframes | 409 `alpaca_pair_limit` | Stop watching another Alpaca pair first. |
| A pair whose instrument is not stored, for example from a tab that is older than the removal | 409 `alpaca_instrument_missing` | Add the instrument again in Settings, tab Providers. |

A store that already holds more than 20 pairs, or a pair of a missing instrument, can remove them one by one. While a
[paper bot without a list](#price-sources) of an older store is on, a new Alpaca pair is refused with 409
`market_without_signals`: name the pairs of this bot in `bot.watchers` or switch it off first.

- OANDA comes first. The `alpaca_flips` hook runs after all steps of OANDA in a [cycle](#cycle-runner), so a slow filter delays no message and
  no bot of OANDA. It also ends before the next cycle of OANDA can start, even when its own cycle started late. It asks
  the filter through breakers of its own, so its failed calls leave the filter of OANDA open. The flips that do not fit
  into this time wait for the next cycle. A flip whose filter call is cut off at the end of this time is sent without the
  filter, with a reason that starts with `filter error:`, and only the flips after it wait for the next cycle. A flip that
  is too old then is not stored. In M1, the filter and the message of a waiting flip have only about 10 seconds in the next
  cycle, and a later message ends `failed` with `stale` while the signal stays stored (see
  [Alert delays](../docs/job-owners.md#alert-delays)).
- After a stop or a long cycle, the cycle runner catches up on the older buckets. The `alpaca_flips` hook skips them, because
  the current bucket of OANDA waits for them. The current bucket then handles only the last flip of a pair, and only while
  it is fresh. An older flip and an earlier one of two flips give no message and are not stored. The same applies to a flip
  of the last bar of a session when more than `freshBars` further timeframes have passed since the first bucket after the
  close.
- A flip is fresh while its bar is at most `freshBars` timeframes older than the newest bar, measured in time. A flip of the
  last bar of a session gives its message after the close, and none on the next morning.
- From 80% of the daily model budget on, the filter is not asked. The message still goes out, with the reason
  `filter error: model gateway: cap_reached`. The last 20% stay for OANDA and the copilot. A filter that runs
  through Claude Code has no cost and no such limit.
- The instructions of the filter and the recheck say that the instrument is a US fund or a US stock and no CFD, when it
  trades, and that its volume must be ignored, because it comes from one exchange.
- For the same reason, no volume impulse is recorded, and no follow-through watch starts.
- A removal during a filter call or a recheck leaves no signal, snapshot or recheck behind. The recheck then answers 404.

#### Paper bots of Alpaca

A fund or a stock with the prefix `ALP/` can have a paper bot in M5, M15 and M30 while its pair is watched. The bot trades in
our own paper book, also while OANDA is switched off. It sends no order to Alpaca. A `PATCH /api/v1/settings` or a copilot card
with a bot in M1, or on an instrument of `alpaca_all` or `massive`, is refused with 409 `market_without_signals`: choose M5,
M15 or M30, or another instrument. An entry of an older store on such a pair never runs, and it can be switched off.

- The `alpaca_bot` hook is the last step of a [cycle](#cycle-runner), after `alpaca_flips`. Like that step, it skips a
  catch-up bucket, ends before the next cycle of OANDA can start and calls its model through breakers of its own. When the
  flips leave it no time, the next cycle judges the missed bars for stops and targets, oldest first. With less than 30 seconds
  left for the model call, the bot decides nothing, and the next bar can still use the flip while it is fresh.
- The cost of a trade is an assumption, which the ledger charges once at the entry. A value above 0 in `config/spreads.json`
  wins. Without one, the cost per share is 0.03% of the close of the decision bar for SPY, QQQ, GLD and USO, and 0.1% for
  every other fund or stock, and at least 0.01 dollars. `alpacaSpread` in `internal/queue/booking.go` holds these numbers.
- The leverage is 1 without an own value in `bot.leverage`. The largest trade is the smaller of 10 times `riskPct` and 100
  divided by `maxPositions`, in percent of the account. This is 10% with the default values. An own leverage changes the
  locked money and keeps the size. `allocationPct` still limits the locked money of the instrument, as for OANDA.
- `maxPositions` counts the positions of Alpaca and those of OANDA apart. Both groups share one account, so a trade can still
  be refused for missing free money, and a halt of the account stops both.
- On the last bar of a session, the bot settles its position and decides nothing, because nobody can trade at this close any
  more. The message of a flip is still sent. A flip counts for the bot only while it is
  [fresh in time](#signal-alerts-of-alpaca), so it opens no trade in the next session. A position stays open over night, and
  the next bar judges its stop and target.
- The events of the bot are a flip and the review of a position with a loss. A volume impulse is no event, because the volume
  comes from one exchange.
- From 80% of the daily model budget on, the bot asks no model and logs the reason `The daily budget for Alpaca instruments is
  used up`. Its position keeps its stop and target.
- When Alpaca corrects the close of a bar during the model call, the decision is not booked. The log names the pair, and health
  lists `cycle_hook_error` with `alpaca_bot` until the next cycle finishes without an error.

## Candle keeper

`internal/marketdata` keeps the SQLite `candles` table fresh with the rules below. The api runs it
every minute, 5 s after the whole minute, so a completed bar is stored within its first minute. Every candle read in the api, the
agent tools and the position monitor comes from the store, except the live route of an instrument page.
A read the store cannot answer (the pair is not kept, the granularity is unknown, the newest bar is too old, or the
store read fails) gets the stale-store error
`the candle store is stale for <instrument> <granularity>` (`marketdata.ErrStale`).

- Combos are the `watchers` pairs (or `instrument` and `granularity`, by default BCO/USD M5, when no entry has an
  instrument), the `bot.bots` keys, every stored pair, and the M1 and own pair of every open
  shadow position. Of another source than `oanda`, only the watched pairs count, and a `bot.bots` key alone does not. A closed position's pairs stay stored pairs once seeded. A combo whose granularity is not
  `M<n>` or `H<n>` (D included) is skipped. The keeper reads `watchers`, `instrument`, `granularity`
  and `bot.bots` from the Go settings store on each sweep, so a console change reaches it at the next sweep.
  A pair whose prices are off gets no request, see [Prices that are off](#prices-that-are-off).
- The rules for the seed, the tail, the gaps, the idle mark and `feed_age` below hold for the source `oanda`. A pair of
  another source follows its calendar, see [Price sources](#price-sources).
- A combo with no stored bar seeds 500 bars. A combo whose newest bar opened more than 2 bars ago fetches the
  missing bars plus 2, at most 2500, then repairs up to 3 gaps wider than 3 bars in the fetched window. A seed or
  tail fetch with no complete bar backs the combo off for 30 min; a probe or a gap repair sets no backoff.
  Requests are 250 ms apart. An error is logged per combo and the next tick retries.
- A tail fetch with complete bars but none newer than the stored newest bar, and no bar opened within two bar
  lengths of now, marks the combo idle (closed market or stalled provider). A seed with no bar opened within two
  bar lengths of now marks it idle as well. An idle combo requests its last 5 bars
  only on the ticks at minute 1, 16, 31 and 46, and stores the complete bars it gets. A complete bar newer than
  the stored newest bar, or a bar opened within two bar lengths of now, clears the mark, and that probe then
  repairs up to 3 gaps from the newest bar stored before the probe on.
- The backoff, idle and probe error marks live in memory, so a restart clears them. A restart then re-reads the
  newest stored bar per combo.
- `/api/v1/health` lists `feed_unreachable` in `degraded` when a combo's fetch or store failed or the combo is in
  backoff in the last sweep, when a combo has no usable price source ([Price sources](#price-sources)), when an idle
  combo's last probe failed (until a probe succeeds), when the price basis of a pair has changed
  ([Price sources](#price-sources)), or when the last finished sweep is more than 5 minutes old. It lists
  `feed_age` when a combo that is not idle has a newest bar, stored or fetched, that opened more than 3 bars before the
  tick. A failed gap repair counts for neither. After a restart, health reports neither until the first sweep finishes.
  The watchdog pushes and clears both like its other conditions.
- The position monitor reads its market data from the store while the newest
  stored M1 bar opened within the last 3 minutes (2 for an M1 position), the newest stored bar of the position
  timeframe opened less than 2 bars ago, the store holds at least 120 bars of that timeframe, and the newest M1 bar
  ends no earlier than the newest timeframe bar. The bars are the stored M1 bars and the price is the newest M1
  close. The Supertrend line is the last point of `indicator.SupertrendSeries` over the newest 120 timeframe bars
  and ATR is the `indicator.Summary` `atr14` over the newest 300. Flips
  (Supertrend 10, 3) and volume impulses scan every stored timeframe bar, up to 500, so a fresh flip without a stored
  signal still wakes the agent. The impulse knobs `impulseVolMult`, `impulseVolWindow` and
  `impulseCooldownBars` come from the settings store; a knob that is absent, not a number or out of range
  falls back to 2, 20 or 10. The kill switch comes
  from the Go paper account. A failed read skips the tick, and so does an account
  that is not seeded (`paper account not seeded`).
- The keeper stores a closed bar a few seconds after the minute, one combo after the other. While the M1 or the
  timeframe store lacks only the bar that closed less than 60 s ago, the monitor skips the tick, and a later tick
  reads both stores with that bar. After a session gap the newest stored M1 bar marks the first timeframe close, so
  the tick also skips while the timeframe store lacks that bar. An M1 position has no such mark for its first bar
  after a gap and is held as stale for it. A timeframe store that lags by more than that one bar also skips for up
  to 60 s after each timeframe close, then the tick is stale. A skipped tick logs `monitor feed` at Debug; other
  feed errors log at Warn. Shadow fills are priced from bar OHLC, so the delay changes no fill.
- Otherwise the store is stale for the position (a failed fetch, a closed market, a pair the keeper does not keep,
  or fewer than 120 timeframe bars), and the monitor holds: it judges no bar, so no stop, target, trail, kill switch
  or time stop moves the position, and it raises no `feed_gap`. A `feed_stale` tripwire still fires once the
  position's last judged bar (else its entry) is older than its minutes, even while the M1 store stays fresh; its
  wake carries the newest stored M1 bar's close and no `halted`. An empty M1
  store gives no bar, so no `feed_stale` fires for it; the keeper's health covers that case. The monitor returns to
  the store on the first tick the store is fresh again and then judges the stored bars it has not seen. The monitor needs the
  database; without one every tick fails.
- A monitor pass is clean when the market read and the update of every open position succeeded. A skipped tick, a
  hold-back included, leaves the pass unmarked, and the other positions are still judged. Two cases stay clean: a pass
  without open positions, and a pass that holds a position on a stale store. A failed agent wake does not affect the
  pass, because the stop and target were judged. `/api/v1/health` reports the age of the
  last clean pass as `monitor.lastPassAgeSeconds`, `null` before the first one. It lists `monitor_overdue` in `degraded`
  when that age is more than 2 minutes; before the first clean pass the age runs from the api start. The limit is above
  a single hold-back of 60 s plus one monitor interval of 15 s. Hold-backs that follow each other, of one or several
  instruments, can still raise the condition briefly. The Runs page shows the `Last position check` stat in red
  while the condition is listed. The watchdog pushes and clears the condition like its other conditions.
- The indicator levels added to position monitor wakes read the store while the newest stored bar of the
  granularity opened less than 2 bars ago. The indicator levels are then `indicator.Summary` over the newest 300
  stored bars; otherwise a wake has none.
- The `get_recent_candles` agent tool reads the store while the newest stored bar of the granularity opened less
  than 3 bars ago, so the keeper's few seconds after each close still answer. It answers the stored bars; otherwise
  the tool returns the stale-store error to the model.
- The indicator levels added to an engine event snapshot are `indicator.Summary` over the 300 stored bars up to the
  event's `asOf` bar when the store holds 300 bars up to `asOf` and its newest one opened at `asOf`. Otherwise the
  snapshot has none.
- Every enriched snapshot labels its indicators with `indicatorsSource`: `store` with `indicatorsAsOf` (the newest
  bar used), or `missing`. Older rows can hold `engine-current` with `indicatorsObservedAt`, the time of an engine
  read that may be later than the event. A snapshot that already has indicators keeps them unlabelled. Every
  JSON-object snapshot also carries `envelopeVersion` and `contextStatus`, described in
  [docs/snapshot-envelope.md](docs/snapshot-envelope.md).
- An operator run snapshot reads the store while the newest stored bar of the agent's timeframe opened less than
  2 bars ago and the store holds at least 120 bars of it. The candles are
  the newest 30 bars; `asOf` and `close` come from the newest. The Supertrend line and the axis gate are over the
  newest 120 bars, so the axis gate has no regime or H1 vote. The indicators are
  `indicator.Summary` over up to 300 newest bars, labelled `store` with `indicatorsAsOf`. The flip is the newest
  stored Supertrend flip row of the timeframe at or before the newest stored bar's open time, with its verdict and its
  age in bars over the newest 120 bars; outcome fields are not carried. The quote is the live mid with
  `provisional` true. When the price read fails, the quote is the newest close with `provisional` false.
  Go resolves the active bot strategy from the Go settings and strategy stores. If it resolves,
  `engineStrategy` records its `name`, numeric `dbVersion`, `version` (the first eight lowercase hex characters of the
  prompt's SHA-256 hash) and `resolvedAt` (resolution time in UTC RFC3339).
  The reference omits the prompt. Any console strategy frozen on the run takes precedence. If no bot strategy
  resolves, Go omits `engineStrategy`.
  The portfolio (required) and the trader memories (optional)
  come from the Go paper account and the Go standing rules. The `get_portfolio`
  agent tool reads the same account. An account that is not seeded or cannot be read fails the run and the tool. The
  sentinel block (optional) comes from the Go store.
  Otherwise the run answers 503 with the stale-store error
  and the hint `check the keeper in health`.
- The Desk freshness of each watched pair (watchers or the default pair, bot keys, a bare symbol as M5) is the newest stored bar.
  A watched pair with no stored bar keeps its imported time.
- An instrument of a new source has other rules for the provider reads of the live route, the window in memory and the tiles than
  the bullets below, see [Price sources](#price-sources).
- `/api/v1/instruments/{slug}/live` and the run chart answer from the store with `source` `store` while the newest
  stored bar opened less than 3 bars ago. The live route adds the closed bars the
  keeper has not stored yet and the forming bar from one provider read of the newest 3 bars, kept in memory for 8 s
  per instrument and timeframe and never stored. The run chart prefers the snapshot's own candles (5 or more), else
  it answers the newest 60 stored complete bars and reads no provider. Otherwise the run chart answers 503 with the
  stale-store error and the hint `check the keeper in health`.
- For a pair without fresh stored bars the live route answers with `source` `provider`: one provider read brings 480
  closed bars and the forming one. The api keeps them in memory, for an instrument page for 8 s, and never stores them, so the
  keeper does not sweep a pair because somebody opened its page or the Desk. A failed read is kept for the same 8 s.
  Without a closed bar the route answers 503 with `the candles of <instrument> <granularity> could not be loaded`, and
  with the hint only when the last sweep reports the pair. For a granularity that is not `M<n>` or `H<n>`, the route
  reads no window and answers the stale-store error.
- A Desk tile sends `tile=1` and uses the same bars in memory by its own rule. It asks only while its price is on the
  screen or at most 200 px above or below it. After a successful read, also an empty one, the bars serve the tiles until
  5 s after the next bar starts, and for a bar longer than 5 minutes until 5 s after the next full 5 minutes. So 18
  unwatched instruments near the screen cost 18 reads per minute in M1 and 18 reads per 5 minutes in M5 to H4, for all
  open Desks together. A failed read serves the tiles for 2 minutes.
- At most 4 provider reads for tiles run at the same time. A tile waits at most 10 s for one of these 4 places.
  Without a place it gets the `could not be loaded` answer, nothing is kept, and its next poll tries again. The instrument
  pages and the keeper do not count in this limit.
- The page of an instrument shows `last candle` with its time when the newest bar opened more than 3 bars before the
  answer, for example on a weekend.

## News poll

`internal/news` polls the free news sources into the `news` table. The
api ticks it one minute after the previous tick returned.

- Instruments are the instruments of the `watchers` pairs and the `bot.bots` keys that have a query in
  `config/news-queries.json`, in sorted order. Without a `watchers` entry the default pair counts, as for the keeper.
- An instrument is due when its newest row, poll marker included, was fetched more than 8 minutes ago, or it has no
  row. A tick reads the first 4 due instruments with a 15 s timeout per source, stores the
  items and upserts the instrument's poll marker (`source` `poll-marker`, no `time`). The marker advances also when
  every source fails. A store error is logged and the tick goes on with the next instrument. The poll tries the failed one
  again after at least 2 minutes.
- The poll and the copilot tool `sentinel_news` share the reads. An instrument has at most one running read, and a read that
  ended less than 2 minutes ago counts as the latest. All requests to GDELT keep 5 seconds between them.
- A read stores twice: first when all sources except GDELT have ended, or after 3.5 seconds, and then the rest. A question
  waits for the first store only, so later items are there for the next question.
- A read asks Google News (`when:`) and GDELT (`timespan`) for the time since their last good read of the instrument plus 1
  hour, rounded up to hours. After a restart, or when that is more than 12 hours, it asks for 12 hours. A failed read or
  store does not move this time. The other feeds always give their complete list. From every source, the read stores the
  undated items and those of the last 12 hours, unless the link is stored for the instrument, or the headline with a time in
  the last 12 hours.
- A read takes at most 10 items of each source, and each of its two stores takes at most 30. The items above these limits are
  not stored, and a later read finds them only while they are in its window.
- A stop of the api ends the running reads, and the poller waits for them. A question that stops does not end its read.
- The poller also keeps the articles of FXEmpire of the last 72 hours and the posts of Truth Social of the last 14 days. They
  stay in memory only, and never go into the table `news`. It reads both after the start and every 30 minutes, apart from the
  ticks, also when the queries file does not load.
  - A read that ended less than 5 minutes ago counts as the latest. A read has at most 2 minutes. A failed read writes the log
    line `news source failed` and keeps the last good items. A read without any article or post counts as failed.
  - FXEmpire is read with `skills/fxempire-analysis/scripts/fxempire_articles.mjs`, so the api needs `node`. The script gets
    only `PATH` and, when the api has `HTTPS_PROXY` or else `https_proxy`, that proxy as `HTTPS_PROXY`
    together with `NODE_USE_ENV_PROXY=1`. Node follows `HTTPS_PROXY` with this variable from version 22.21 on.
  - The archive of Truth Social is asked with `If-None-Match`, so an unchanged archive is not loaded again.
- `/api/v1/instruments/{slug}/news` and the news notice of the event stream read the dated rows from the store, in
  the item shape of the removed Node engine with a millisecond `time`. An empty store answers 200 with no items; a failed store read
  answers 500.
- The operator run builds its `sentinel` block from the store: the newest 5 dated rows of the last 24 hours, in the
  shape that `newsContextFor` of the removed Node engine returned, and no `sentinel` key without rows. `traderMemories` come from the
  Go standing rules. Each failure omits only its own field.

To import the archived Node news into a new store: stop the api, run `go run ./cmd/import -news` as a dry run, then again
with `-commit`, start the api, and check that the api log has no `news poll off` line.

## Cycle runner

`internal/scheduler` runs the decision cycle per granularity with the cadence of the removed Node engine and keeps one
row per granularity in the table that migration 002 adds, as its cursor and health record. The api starts it with
six hooks in this order: `rules` (`internal/rules/evaluate.go`), `flips` (`internal/alert/flips.go`), `watch`
(`internal/watch/hook.go`), `bot` (`BotHook` in `internal/api/paper.go`), `alpaca_flips` and `alpaca_bot`. The last two are
`flips` for the [pairs of Alpaca](#signal-alerts-of-alpaca) and `bot` for [its paper bots](#paper-bots-of-alpaca). The other
four see only the pairs of OANDA. The runner ticks 50 seconds past the
minute, giving the keeper 45 seconds to store closed M1 bars as it works through pairs in sequence. A slower sweep can
still miss a cycle. The offset leaves bucket boundaries, cycle deadlines and health thresholds unchanged.

- A scheduler bucket spans one cadence interval, which can differ from the candle length. On the first tick
  without a matching cursor or after a cadence change, the runner waits for an in-phase minute and runs only
  the current bucket. A busy granularity waits for a later tick while other granularities can run.
- With a matching cursor, the runner processes due buckets oldest first within the newest 12 buckets,
  including the current one. It logs older skipped buckets. A bucket with no in-phase minute never runs.
  After a restart, a finished bucket stays finished, even after a hook error or deadline. If the stored
  cursor shows an unfinished bucket within that window, the runner retries it before later buckets.
  Hooks may run more than once for an unfinished bucket.
- The `rules` hook evaluates the active [alert rules](#alert-rules) of the watched pairs. It
  reads the store only and makes no network call. One write transaction per instrument stores the fires, their
  [delivery rows](#alert-delivery), `evaluated_to` and `reason` together.
  - It takes each stored bar that closed after `evaluated_to` and by the cycle start, and that opened at most three
    bars before the tick, oldest first. With a cadence longer than one bar, a bar that opened more than three bars
    before the tick is never evaluated.
  - The conditions compare unrounded indicator values. Without 500 bars, a rule with `fresh_flip` or `impulse` waits
    for data. A VWAP condition waits when no stored bar is older than the UTC day of the evaluated bar. When the bar
    that closed last is missing, each rule waits for data.
  - `fresh_flip` matches the supertrend flip also when the filter suppresses its alert. `impulse` ignores the impulse
    cooldown and the no-trade gate. When `impulseVolWindow` needs more bars than the store holds, an `impulse` rule
    does not match and its reason is `the impulse volume window is longer than the stored history`.
  - The first fire of a `once` rule sets its expiry to the tick time and its state to `fired`. A `repeat` rule stays
    silent while a bar opened at most `cooldownBars` bar lengths after the last fired bar.
  - The hook ends after 5 seconds, also while it waits for the write lock, so the later hooks keep most of the cycle
    deadline. When another process holds the database, an abandoned evaluation can keep the write lock of this process
    up to the SQLite busy timeout of 10 seconds. A failed instrument or an unreadable rule does not stop the others.
    The hook still reports the error.
- For each watched pair of the cycle's granularity, the `flips` hook
  reads the newest 500 stored bars up to the bar that closed in the last bar length before the cycle start, with
  supertrend period 10 and multiplier 3. A fresh last flip (at most `freshBars` bars back, default 1) is recorded in
  `signals` once, with the win rate; a flip of the same signal within 3 bars of one of the pair's newest 10 stored
  flips gets the verdict `duplicate`. A pair without 500 bars is skipped until a later cycle, and so is a pair of OANDA
  without that bar. A [pair of Alpaca](#signal-alerts-of-alpaca) is skipped for a missing bar only when its last stored
  bar is more than `freshBars` bars older than that bar. The hook sends each new tradeable flip to
  the LLM filter, unless the [provider settings](../docs/job-owners.md#alerts) turn the filter off. For a pair that is
  not in `mutedPairs`, it enqueues the flip alerts that the filter does not suppress, and the impulse alerts.
  [Alert delivery](#alert-delivery) describes the paid filter calls.
- The `watch` hook feeds the [follow-through watches](#follow-through-watches). It works only in the M1 cycle.
  It reads the store only and makes no network call. It runs after `flips`, because a
  watch judges the flips of the bar, and before `bot`, whose slow reply can use up the cycle deadline. Its clock is
  the cycle start.
  - First it ticks each active watch with the newest 740 stored M1 bars that closed by the cycle start and by the hard
    deadline of the watch. A watch whose pair left `watchers` is still ticked.
  - Then it passes the stored volume impulses of each instrument with a watched M1 pair to the watch, by close time and
    then by the shorter timeframe. It takes each impulse of any timeframe once, when its bar closed by the cycle start
    and opened at most three of its bars before it. An impulse that another cycle stores later is taken by the next M1
    cycle. Folded and muted impulses count too.
  - The hook ends after 5 seconds like the `rules` hook, also while it waits for the write lock. A failed instrument
    does not stop the others, and the hook still reports the error. The next cycle decides the missing bars.
  - After a stop of the api, the hook decides the missing bars. If no bar ends the watch and its hard deadline has
    passed, the watch ends as `lifetime`.
- The `bot` hook returns at once for a catch-up bucket, whose end is not
  after the run time. For each watched pair of the cycle's granularity whose Go `bot.bots` entry is enabled, it takes
  the bar that closed before the cycle start. It settles that bar (replay of the open positions, combo mark, drawdown
  kill switch, bot loss limit) and stops on a halted account or a [paused bot](../docs/job-owners.md#bot-pause). A
  disabled combo of a watched pair settles the bar in the same way while it has an open position, so the position
  keeps its stop and target. It decides nothing and logs the reason `disabled`.
  For an enabled combo, a bar that already has a decision is booked again, which repeats nothing. Else the hook needs a
  flip, impulse or review event, an active strategy whose `instruments` scope holds the combo, and `botModelCalls` on.
  It then captures the paper snapshot, makes one model call and books the decision with the
  sizing rule of the removed Node engine. A decision needs no queue agent; an enabled agent of the combo still gets one run. Each skip is
  logged with its reason (`bot skips the bar`). An enabled combo of the cycle's granularity whose pair is not watched
  logs the reason `not watched`. The spreads come from `config/spreads.json`; the hook fails when the
  file does not load.

- A cycle start clears only the finish time. The row keeps the outcome of the last finished cycle until the
  next cycle finishes.
- When the api runs the runner (`Config.Cycles`), `/api/v1/health` reads the rows of the watched granularities
  and lists these conditions in `degraded`. Each condition names its granularities.
  - `cycle_deadline`: the last finished cycle passed its deadline.
  - `cycle_hook_error`: a hook of the last finished cycle failed. The detail names the hooks.
  - `cycle_overdue`: no cycle started for more than 2n + 2 whole minutes, where n is the cadence of the last
    cycle. After a cadence change the limit grows by the new cadence. A cycle that has not finished more than n + 1
    whole minutes after its start also counts.
- `cycle_deadline` and `cycle_hook_error` last until the next cycle finishes with another outcome. `cycle_overdue`
  clears when a cycle starts and finishes on time. A watched granularity with no row raises nothing. A failed
  read is logged and raises nothing. The watchdog pushes and clears these conditions like its other conditions.
- No hook refreshes the higher timeframes. Go computes them from the base bars.

## Strategy store

`internal/strategy` holds the Go strategy rules. Go is the only writer of strategies.

- A strategy version from the engine keeps the engine row id in `engine_id`. A negative `engine_id` marks a version that
  the engine deleted. No legacy `strategyId` resolves to such a version.
- Run ingest freezes only the highest active, unarchived version of the strategy name of an agent. Without such a version
  the active bot strategy governs, so an inactive draft never reaches a run.
- A console save may carry a `spec`. An invalid spec, an unknown field or a NUL character included, answers `400` with
  the field path and stores nothing. An absent or `null` spec keeps the previous version's spec.
- Two differences from Node are accepted. Invalid Unicode in a saved spec becomes U+FFFD. A legacy `strategyId` above
  2^53 is dropped from the resolved bot config.

## Paper ledger

`internal/ledger` is the Go paper ledger in SQLite (`ledger_*` tables in `migrations/sqlite/001_schema.sql`). Open, close,
partial close, fill, mark, halt, halt reset and balance reset (`ResetBalance`) each run in one transaction and take an idempotency key: a repeated key
books nothing, and a failed operation writes nothing. A capped Open refused by the caps or the cash, an Open of
the bot on a pair that is not watched any more, and Skip book
nothing and journal one skip entry with the reason under their key. Such an Open returns `ErrRefused`, also on replay. A key is bound to its operation and target position, so a key
reused for another position is refused. A mark also pauses a bot above its [loss limit](../docs/job-owners.md#bot-pause)
in the same transaction. The resume of a pause (`ResumePause`) runs in its own transaction under a key with the pause ID.
Seed takes no key; it creates the single account row once (`ON CONFLICT DO
NOTHING`). Fills use the shared fill function (`internal/fill`). A second
close of a position is refused by the UNIQUE key on `ledger_trades.position_id`. Replay (the
`last_judged_at` column in `migrations/sqlite/001_schema.sql`) judges every stored candle of a position's instrument and granularity after its last judged
bar (first the bar that contains the entry), up to the newest completed bar the caller names, and stores the newest
judged bar in the same transaction. A stop touched between two evaluations fills at that bar's time and price, and a
restart neither skips nor re-judges a bar. A bar that opened before the entry is judged with the entry price as its
open, so the gap rules cannot fire on it, and a fill on it is dated at the entry time. A bar that opens exactly at the
entry time is judged with its own open, so a gap fill can fire on it. The caller replays only once every bar
up to that bar is stored, and before any partial close of that position, and its idempotency key names the position
and that bar.

`go run ./cmd/ledger-import --book <node book SQLite file>` copies the Node paper book (account and open positions)
into the ledger and prints a JSON reconciliation report: Node and Go cash, equity and open positions, and one line
per difference. It takes the control-plane stack lock first, so it refuses with exit 1 while an api runs on that
database, also for a dry run. It reads a private copy of the file and writes nothing to it. Without `--commit` it
is a dry run that rolls back; the report shows the would-be result. It exits 3 when the report lists a difference. With `--commit` the
import writes even when the report lists a difference, and the report's `committed` field shows the write. A new
account takes the Node cash and the Node peak equity (`bot_state.peak_equity`, unset when Node has none), and an
unreadable or non-finite peak refuses the import. An existing account keeps its own peak. Into an existing account,
each newly booked position's margin is taken from Go cash, as Open does, and a position whose margin exceeds that
cash is refused; a remaining cash difference shows in the report.
A halted existing account refuses each position not imported before, as Open does. A
position with no stop, a stop not on the loss side of the entry price, a target not beyond the entry price, a
non-positive number, an unparseable time, an unknown side, or an empty or space-padded instrument is refused and listed
in the report unchanged. Each position is booked once under the idempotency key
`node-import:position:<node id>:<entry time>`, so a second import books nothing new. An imported position has no
last judged bar, so its first replay starts at the bar that contains its entry.

### Preview of a paper trade

`GET /api/v1/paper-preview?instrument=WTICO/USD&granularity=M5&side=long&entry=70.06&stop=69.65` answers how large the next
paper trade of a pair can get, how much money it locks, which limit decides this and what the trade loses at the stop. `side`,
`entry` and `stop` come together or not at all. Without them, `plan` is null. The bot of the pair can be off or missing: a pair
without an entry in `bot.bots` gets the default terms. The route opens no trade, stores nothing and reads no price. It needs
the login when one is configured. `ledger.Preview` uses the size calculation of the booking in one read-only transaction, which
never takes the write lock of the store.

`entry` is the price at which the trade opens, with the spread in it: the ask for a long, the bid for a short. The ledger price
is the entry without the assumed spread of the paper book, which `plan.spread` shows. For a fund or a stock without an own
value in `config/spreads.json`, this spread is calculated from the entry.

| Field | Meaning |
|---|---|
| `at` | Time at which the account was read |
| `equity`, `freeCash` | Value of the account with the open results, and the money that no trade locks |
| `openPositions`, `maxPositions` | Open positions that count against the maximum. OANDA and Alpaca count apart. |
| `size`, `locked`, `leverage` | Largest trade, and the money it locks, which is the size divided by the leverage |
| `limit`, `limitPct` | The limit that decides the size, in percent of the account: `trade` for `riskPct`, `instrument` for `allocationPct`. For a fund or a stock, `limitPct` of `trade` is the share calculated from `riskPct`, `maxPositions` and the leverage, which can differ from the `riskPct` of the settings. |
| `lockedOnInstrument` | Money that the open trades of the instrument lock already |
| `lossPerPercent` | Loss for each 1% that the price moves against the trade, without costs |
| `refusal` | Null, or the first rule that refuses the trade now, in the order of the booking: `halted`, `positions`, `trade`, `instrument`, `cash` |
| `plan.loss`, `plan.lossPct` | Loss when the trade closes at the stop, with spread and commission, in account money and in percent of `equity` |
| `plan.canCloseBeforeStop` | True when this loss without the commission is as large as `locked` or larger. The ledger can then close the trade earlier, at the end of a bar. |

The loss is an estimate. A price that jumps over the stop loses more. With the refusal `cash`, the answer keeps `size`, `locked`
and the limit, and the bot can still open a smaller trade. With every other refusal, these fields are null. `lossPerPercent` and
`plan` are null with each refusal.

| Error | Status and code | Recovery |
|---|---|---|
| A field is missing, unknown, repeated or wrong, or the stop is on the wrong side or inside the spread | 400 `plan_refused` | Correct the field that the text names |
| The pair cannot have a paper bot | 400 `pair_unsupported` | Choose an Alpaca instrument in M5, M15 or M30, or an OANDA instrument in M1, M5, M15 or H1 |
| No paper account exists | 409 `no_paper_account` | Stop the api. Import a Node paper book into this database with `go run ./cmd/ledger-import --book <file> --db <database file> --commit`, or start the api with a new, empty database file and keep the old file ([Start a new copy](#start-a-new-copy)). A restart with the present file creates no account, because the file already has instruments. |

The preview leaves out the rules of the bot itself (off, paused, no strategy, paid decisions off), the check that the pair is
watched, and the target, which changes neither the size nor the loss. A bot can also choose a smaller size. The ledger checks
every rule again when a bot trades.

## Paper evaluation

Open **Portfolio → Evaluation** (`/evaluation`) for a read-only snapshot from `GET /api/v1/evaluation`.
The scoreboard counts recorded paper trades across the whole account, one row per strategy name and version.
It counts from the newest balance reset, so a trade that closed before or in that reset is left out. A
trade belongs to the version in the snapshot of the bot decision that opened it. A manual, imported or otherwise
unlinked trade stays unattributed. The select `Instrument and timeframe` picks the instrument and timeframe of the
cards below it, and the page address keeps the choice. The page shows the pair of its address also when that pair has no
bot. The link "Last decision" or "Decisions" in the header of an instrument page, and "Decisions" below the name of a
bot on the page Bots, open the card `Bot decisions` of that pair. It lists no bar without a decision. The cards of
a pair are `Baselines`, `Bot decisions`, `Bot against alert filter` and `Result by market condition`. Even when the scoreboard is empty, `Bot decisions` can
show Go proposals alongside halts and resets. When the ledger refused a decision, its entry shows the stored reason
after `Not carried out:`, for example `max 3 concurrent positions`.

The card `Agents against the paper bots` shows how each agent compares with the paper bot and which threshold it does
not meet. It covers all instruments and compares technical behavior only. `GET /api/v1/evaluation/shadow` computes it on
each read and stores nothing. For a database file, this command prints the same numbers and verdicts:

```sh
go run ./cmd/shadow-report --db <file>
```

The command prints `failed` for a number of days or events that is too low. The card shows `not reached yet` there,
because more time can still pass it. The [decision record](../docs/decisions/0003-shadow-comparison-thresholds.md) holds
the definitions and the thresholds.

The Strategies page shows the rows of the selected strategy in its `Paper scorecard` card:

- `Trades` counts closed trades. Each part of a partial close is one trade.
- `Days` (`days`) counts the distinct UTC entry days.
- `Mean R after costs` (`meanR`) is the mean of the realized profit divided by the initial risk, which is the
  distance from the entry price to the stop times the units. The entry price includes the spread. The ledger books
  no financing, so R leaves it out. A trade without a usable stop has no R and does not count in the mean. Without
  any R the value is `null`, shown as `—`.
- The range in parentheses (`meanRInterval`) is the 95% interval of the mean. It comes from 1000 rounds of a
  moving-block bootstrap with blocks of 5 entry days, so trades of neighbouring days stay together.
- `Mean R of random entries` (`baseline.meanR`) shows what the same trades would return without the timing of the
  strategy. Each trade gets 100 random twins with its instrument, granularity, side, spread, and stop and target
  distance. A twin enters at the close of a random stored bar that closes in the same UTC hour, between the first
  entry and the last close of the version. The newest stored bar is no entry. From the next bar on, the twin closes
  by the fill rules of the ledger. A twin that is still open at the newest stored bar closes at the close of that bar.
- `Excess R` (`baseline.excessR`, `baseline.excessRInterval`) is the mean of the R of each trade minus the mean R of
  its twins, with its own 95% interval.

A twin of a trade that closed at its stop or target runs until its own stop or target. The twin of any other trade also
closes after as many bars as the trade was held. This bar cap replaces a close that the model decided, which no replay
can repeat. It leaves a small bias: the model chose its close for its own trade, while the twin closes at a fixed bar
count. The twins also do not match the volatility at the entry.

The comparison has three more limits. Twins of stopped or targeted trades have no bar cap, so in a trending window they can
hold longer than their trade. Open positions are not scored. Near 20 entry days the interval rests on few blocks, so it can
be too narrow and `Beats random entries` can appear by chance.

The sentence below the table reads the interval of the excess. Above 0 the version beats random entries, below 0 it loses
to them. When the interval includes 0, the trades show no difference yet. The sentence then names the number of trades
(`baseline.tradesNeeded`) that would show an excess of the observed size with 80% power at the 5% level. The number
counts all trades of the version, including the ones it has. It is `null` when the excess is 0. The card leaves the
number out when the version already has that many trades.

The intervals and the comparison need 20 entry days with an R. Below that, `meanRInterval` and `baseline` are `null`.
`baseline` is also `null` when a trade has no stored bar to draw from, no R, or no known granularity or spread. The
same applies when no bar is stored for the time that a trade with a bar cap was held. An unusable price in a stored bar
since the first entry of any version sets `baseline` to `null` for every version that traded that pair. The unattributed
row never has either value. The API computes both on each read with a fixed seed, so the same trades and bars give the
same numbers.

Each version in `GET /api/v1/strategies/{name}` has a `kind`: `spec` when it stores a spec, else `prompt-only`.

The console uses the saved `instrument` and `granularity`, falling back to `WTICO/USD` and `M5` respectively.
API callers can override either query parameter. A positive `strategy` ID filters only decisions in the audit.
Freshness applies to the selected candles. The API sets `stale` to `true` when the newest candle is more than
three bars old and to `null` when there is no candle or the bar duration is unknown.

### Weekly strategy review

The api reviews the paper strategies once a week (`internal/evaluation/review_job.go`). A
review calls no model, books no trade and changes no strategy, bot or setting.

- A review is due every Saturday at 06:00 UTC. The api checks at its start and then every hour, and it stores one review
  for each due time. The first start makes a review at once. After an outage of several weeks it makes one review, for
  the newest due time. An error is logged, and the next check tries again.
- The table `strategy_reviews` has one row per review: the due time, the time of the review, the time of the newest
  balance reset and the entries as JSON. Each entry has the verdict, its reason, the numbers of the review time and the
  numbers that gave the verdict. No row changes later, so each stored verdict can be checked from its own row.
- With `PUSHOVER_ENABLED` on, each new review queues one message in the same transaction. With it off, the review is stored
  without a message and gets none later.

The message has the count of each verdict. Below it is each strategy whose verdict differs from the newest earlier review
of the same version, so a new version is no change. Pushover messages are cut at 1024 characters, which can remove the
last changes.

```text
Weekly strategy review: 1 keep, 2 watch, 0 retire, 3 too early
Trend v3: too early, now watch
```

`GET /api/v1/strategy-reviews` returns `reviews`, every stored review, newest first. Each has `dueAt`, `reviewedAt`,
`balanceResetAt` (`null` without a balance reset) and `entries` as stored. Without a review the array is empty.

The Strategies page shows them in its `Weekly review` card:

- The newest review of the selected strategy: its verdict, reason, version, pairs and numbers, and the date from which
  its trades count. `retire` shows as `Retire (proposal)`.
- `Decided at`: the checkpoint and the numbers that gave the verdict, with the 99% interval of the excess R. A verdict
  without a decision has no such row.
- `Earlier verdicts`: the date, version and verdict of each older review. A strategy that the newest review does not
  cover keeps them.

`Paper scorecard` reads one 95% interval on each load, so its sentence can differ from the verdict. The verdict counts.

### Strategy review rule

`internal/evaluation/review.go` gives each paper strategy one verdict from its scorecard.
A review covers the active version of each strategy that an enabled bot uses on a watched pair inside the scope of the
strategy. A strategy on several pairs gets one verdict for all of them, so a good pair can hide a bad one.

The rule decides at three checkpoints: the first review with a comparison and at least 60, 120 and 240 entry days of the
version. It reads the 99% interval of the excess R over random entries, from the same 1000 bootstrap rounds as the scorecard.

| Verdict | Rule |
|---|---|
| `too early` | No checkpoint is decided yet. The reason says whether entry days or the comparison are missing. |
| `retire` | The whole interval is below 0. This is a proposal, and the bot continues. |
| `keep` | The whole interval is above 0 and the mean R after costs is above 0. The strategy continues on paper unchanged. |
| `watch` | Every other result, also an interval above 0 without a profit after costs. |

- Between checkpoints the verdict and its deciding numbers stay. After a gap, only the newest reached checkpoint is decided.
- A review without a comparison decides nothing, and an earlier decision stays. After checkpoint 240 is decided, the
  version gets no further decision.
- A new version starts without a decision. A version that is activated again keeps its own trades and decision.
- A balance reset ends each earlier decision, because its trades no longer count.

A version without an edge gets a false `retire` or `keep` in about 1 of 20 cases over all three checkpoints. The simulated
rate is 4% to 7%, because the bootstrap interval is somewhat too narrow. A weekly decision from the 95% interval would give
a false verdict to about every second version. The rate counts for each version, so false verdicts add up over several
strategies and versions.

The rule finds only large differences. With 1 trade a day it finds a true excess of 0.3 R in about 80% of the cases and
0.2 R in about 43%, so most strategies stay at `watch`. The first decision takes at least about three months. No verdict
recommends a promotion or a larger size.

The review gives no verdict to unattributed trades or to the pullback forward test, whose protocol is in
https://github.com/mfittko/market-signals/issues/323.
