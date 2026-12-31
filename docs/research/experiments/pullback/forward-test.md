# Forward test of the daily index pullback (PB1)

This page holds the review protocol of the forward test and the steps that switch the recorder on. The protocol was written before the first recorded trade. The background is in https://github.com/mfittko/market-signals/issues/323.

[spec.json](spec.json) is the authority for the rule. It stays unchanged during the test. A change to it restarts the record under a new experiment name.

## Review protocol

- Start: the value of `MS_PULLBACK_START`. Only trades after it count. They are never mixed with history.
- Date: after 6 months or 80 closed trades, whichever is later.
- Statistic: the log return of a trade before costs, minus the matched drift. The mean is per trade over all indices.
- Matched drift: the mean daily log return of the same index over all forward days whose previous close was above the 200-day average, times the bars held.
- Range: the 95% range from 1,000 bootstrap draws clustered by the ISO week of the entry, as in [swing43](../../registry/campaigns/swing43/).

| Result | Verdict |
|---|---|
| The whole range is above zero | Pass |
| The whole range is below zero | Drop the rule |
| Any other range | Track another 6 months |

The review also reports the mean after costs, the worst trade and every stop exit. These three figures do not change the verdict.

## Record

The journal is the only record of the test. The api checks the 7 indices at its start and then every hour. It appends one attempt per setup and one outcome per closed trade. A setup inside an open trade of the same index becomes a `hold` with the reason `busy` and does not count as a trade. An outcome holds the net R, the exit kind, the exit time, `entryPrice` and `exitPrice`.

## Messages

A new trade queues one Pushover message, and so does its close. A `busy` hold queues none.

- The setup message gives the nominal open of the next daily bar in the time zone of the machine. After a Friday setup that is Sunday 17:00 New York. On an exchange holiday the entry is the open of a later bar.
- The close message gives the simple price change in percent. The figure after costs uses the same costs as the net R in the journal.
- A setup or a close that the api first sees more than 24 hours late is journaled without a message. The api ignores a daily bar until the feed marks it complete. If the feed completes the Friday bar only at the Sunday reopen, a Friday setup or close is journaled and sends no message. The time at which the feed completes the Friday bar is not verified yet; step 4 of [Switch the recorder on](#switch-the-recorder-on) checks it.
- While `PUSHOVER_ENABLED` is off, the journal is written and no message is queued. Switching it on later sends nothing for the past.
- A failed queue write can lose a message, but it loses no journal row. The api then logs `pullback journal` with an error that contains `pullback messages:`.
- A failed journal write that leaves the journal intact is repeated at the next hourly check. A partial write can damage the journal; step 7 of [Switch the recorder on](#switch-the-recorder-on) gives the recovery. The repeat sends no second message unless the feed revises the bars before that check. A revision can move the exit or remove the setup after its message was queued.
- [Alert delivery](../../../../platform/README.md#alert-delivery) describes the retries of a queued message.

## Switch the recorder on

Only the owner does these steps. Run the commands from `platform/` of the main checkout. A copy in containers has a fixed journal path and needs only the start, see [Run a copy in containers](../../../../platform/deploy/README.md#back-up).

1. Check that the running api contains this page's version of the recorder. Both commands must print the same commit, and the checkout must contain this file:

   ```sh
   curl -s http://<api-host>/api/v1/health | jq -r .build.commit
   git rev-parse HEAD
   ```

2. Check that messages are on. This query prints no values. It must print three rows that end in `1`:

   ```sh
   sqlite3 -readonly .dev/ms.db "SELECT key, CASE key WHEN 'PUSHOVER_ENABLED' THEN value IN ('true', '\"1\"')
     ELSE json_extract(value, '\$') <> '' END FROM settings WHERE key LIKE 'PUSHOVER_%'"
   ```

   If a row is missing or ends in `0`, correct the Pushover values under **Alerts and notifications** on the Settings page of the console. The console saves them in the store at once. Then repeat this query.
3. Choose the journal path. It must be absolute and stable, and its folder must exist. Do not use a temporary folder or a worktree. Use `data/pb1.jsonl` of the main checkout: `platform/scripts/backup.sh` copies this file, so the daily backup covers it. The backup does not cover a journal at another path, so include such a file in your own backup.
4. On a Saturday before 16:00 New York, check whether the feed marks the Friday daily bar as complete. This is the request that the recorder sends for one index. It needs no credential:

   ```sh
   curl -sS --fail -G https://p.fxempire.com/oanda/candles/latest \
     -H 'accept: application/json,*/*' -H 'user-agent: Mozilla/5.0 (market-signals; supertrend)' \
     --data-urlencode instrument=SPX500/USD -d granularity=D -d count=250 -d price=M \
     -d dailyAlignment=17 --data-urlencode alignmentTimezone=America/New_York |
     jq -r '.candles[-3:][] | "\(.time[:19] + "Z" | fromdate | strftime("%a %F %R UTC")) complete=\(.complete)"'
   ```

   The time is the open of a bar, so the Friday bar is the line that starts with `Thu` and the date of this week's Thursday.

   - `complete=true`: a Friday setup or close can send its message.
   - `complete=false`, or no such line: repeat the command shortly before 16:00 New York. If the result is the same, expect the feed to complete the bar only at the Sunday reopen. A Friday setup or close is then journaled and sends no message.

   Both results allow the switch-on. The check covers one index and one weekend.
5. Add both variables to `platform/.dev/env` of the main checkout. Quote a path that contains spaces. The start is an RFC 3339 time. Set it to the time of the switch-on or later, because an earlier start records past setups:

   ```sh
   MS_PULLBACK_JOURNAL="<main checkout>/data/pb1.jsonl"
   MS_PULLBACK_START=<YYYY-MM-DDTHH:MM:SSZ>
   ```

   Do not change either value during the test.
6. Restart the api. The first command can return before the job is gone. Run the second command when `launchctl print gui/$(id -u)/com.market-signals.platform-api` finds no such service:

   ```sh
   launchctl bootout gui/$(id -u)/com.market-signals.platform-api
   launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.platform-api.plist
   ```

7. Confirm the switch-on. The newest `pullback journal on` line must carry the time of this restart, the journal path and the start:

   ```sh
   grep 'pullback journal' .dev/api.launchd.log | tail -5
   ```

   A `pullback journal off:` line names the wrong value. If this restart wrote no line, one of the two variables is missing. If an error line `pullback journal` after the `on` line names an index, that index failed and the next hourly check tries it again.

   An error with `journal line` or `the last line has no line end` means that the journal is damaged. No later check repairs it. Copy only this file to the same path, from the newest backup that was made before the damage. The daily backup also copies a damaged journal and removes backups that are older than seven days, so do this within seven days. Do not use `backup.sh restore` for this, because it also replaces the database. The error text advises a new journal at a new path; do not follow that advice during the test.

The journal file appears with the first setup, which can take days or weeks. This query lists the queued messages:

```sh
sqlite3 -readonly .dev/ms.db "SELECT alert_id, status, last_error FROM alert_deliveries WHERE alert_id LIKE '%|pullback-%'"
```

Keep the api running. The feed returns 250 daily bars and the rule needs 200 of them, so an outage of several weeks can lose setups and closes. An api build from before the two price fields refuses a journal that holds them, so do not go back to such a build during the test.
