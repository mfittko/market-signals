# Move the live copy to a cluster

This page moves one live copy from a Mac to a cluster. Rehearse the move first. Only the owner runs these steps.

The rehearsal needs the outside check: a service that sends a message to the phone when the calls of the container `heartbeat`
stop. [Create the outside check](README.md#create-the-outside-check) first. Until it exists, do not start the rehearsal.

## Rules

- Do one command or one click at a time, and compare its result. When the result differs and the step names no other action,
  stop there and change nothing more.
- "No pod" means that `kubectl get pods` prints `No resources found`. A pod that is ending still counts.
- "Recipe" means the program that installs the copy in your cluster. It owns the name space, the secret, the address, the
  install and `--uninstall`. Its README describes them.
- "File pod" means the pod `market-signals-restore`. It holds both volumes and only sleeps. It starts no api.
- Steps with "live data" in the title touch the real database or start the real copy.
- A killed or failed restore must end with `restored.` from the same folder. Only then restore another folder, because a
  restore leaves a file unchanged when its folder does not hold it.
- The folders of this page hold keys as plain text, except the folder of the rehearsal.
- At some outside services, the next call ends a pause. A copy calls until it stops, so look at the check again after each
  stop that follows a pause. The steps say when.

Nothing in the program stops a second copy on another machine. These checks do:

| Start | Check directly before it |
|---|---|
| Rehearsal 6, first install | The database volume is new, so the copy has no key and no bot |
| Rehearsal 12, after the restore | Rehearsal 10 showed two settings and 0 enabled agents |
| Rehearsal 15, after the stop of 15 minutes | No other database was restored since Rehearsal 10 |
| Move 10, start of the live copy | On the Mac no job is loaded, port 8080 is closed and no process holds `ms.db` |
| Back to the Mac before the start | No pod, and the api container never started with the live data |
| Way back 6, start of the Mac | No pod of the copy |
| Way back after the loss of the cluster | The provider confirms that the machine is off or its disk is gone |

## Each new terminal

Do this in each new terminal window on the Mac. First start a plain shell:

```sh
bash --norc
```

Then set the values. Write each path in full, starting with `/`, without `~`. Keep this block with your values in a note:

```sh
set -u -o pipefail
export KUBECONFIG="<file with the access to your cluster>"
space="<name space>"
login="<login name of the cluster copy>"
url="https://<address of the cluster copy>"
repo="<main checkout>"
backups="<backupDir of data/settings.json>"
work="<new folder outside the checkout, for the copies of this page>"
safe="<protected folder for the weekly copy of the live data, outside the work folder>"
files="ms.db notes.md pb1.jsonl"
cd "$repo" && commit="$(git rev-parse HEAD)" && echo "$commit"
```

Expected: the full commit of the main checkout. A pull changes it. Rehearsal 6, Move 1 and Way back 1 therefore tell you to
write the commit of the copy down. In each later terminal of the same part, also run `commit="<that commit>"`.

Some steps set `from`, `name` or `dir`. In a new terminal, run the newest of these lines again. Without it, a command ends
with `unbound variable` and changes nothing.

## Rehearsal

It takes 24 hours on trading days. The Mac stays live. Read "Before the rehearsal" in the README of your recipe first.

### Rehearsal 1: Choose a backup and read its settings

```sh
from="$(ls -d "$backups"/2*/.ms-backup | tail -1)" && from="${from%/.ms-backup}" && echo "$from"
```

Expected: the newest backup folder, from today or yesterday. Otherwise correct `backups`.

```sh
sqlite3 "file:$from/ms.db?immutable=1" "SELECT key, value FROM settings WHERE key IN ('sttMode', 'notesFile', 'consoleUrl')
  OR (key <> 'models' AND value LIKE '%claude-code%'); SELECT 'sttOpenaiKey', count(*) FROM settings WHERE key = 'sttOpenaiKey';
  SELECT 'agent', id, runtime, 'enabled', enabled FROM agents"
```

Expected: no `claude-code` on a setting or an enabled agent, and `sttOpenaiKey|1` with no `sttMode` of `local`.

- `claude-code`: choose another provider on the Settings page, or switch the agent off. The image has no such program.
- `sttMode` is `local`, or `sttOpenaiKey|0`: speech input needs a key in Settings. Without one it stops with the move.
- `notesFile`: write its path down for Move 6.
- `consoleUrl`: write this address of the Mac down for Way back 7.

### Rehearsal 2: Read the names in the env file

It prints names, and values only for the two lines of the forward test.

```sh
grep -oE '^ *(export )?(MS_PULLBACK_[A-Z]+=.*|[A-Za-z_0-9]+=)' platform/.dev/env
```

Expected: no `MS_LLM_MAX_TOKENS`, no `NEWSAPI_AI_` and no `GNEWS_`. Write both `MS_PULLBACK_` values down.

- `NEWSAPI_AI_` or `GNEWS_`: store the values with `PATCH /api/v1/settings`. The console has no control for them.
- `MS_LLM_MAX_TOKENS`: stop and tell the agent.

### Rehearsal 3: Look at the journal

```sh
ls -l "<value of MS_PULLBACK_JOURNAL>"
```

Expected: the file. After "No such file", read the path that the api uses:

```sh
zgrep -h 'pullback journal on' platform/.dev/api.launchd.log* | sort | tail -1
```

Expected: a line with exactly the path of the first command. The api creates this file with the first setup, so there was no
setup yet. Then run `files="ms.db notes.md"` here and in each new terminal, until the file exists. With another path or no
line, stop and tell the agent.

### Rehearsal 4: Make the folder to send

```sh
name="${from##*/}" && dir="$work/rehearsal/$name" && echo "$dir"
```

```sh
rm -rf "${dir:?}" && (umask 077 && mkdir -p "$dir" && cd "$from" && cp -p $files .ms-backup "$dir/") && ls -A "$dir"
```

Expected: `.ms-backup` and the names in `files`, nothing else. Never add `settings.json`, which can hold keys. An error names
a file that the backup does not hold. When the Mac keeps it at another path, add it with `cp -p "<path>" "$dir/pb1.jsonl"` or
`cp -p "<path>" "$dir/notes.md"`.

### Rehearsal 5: Remove the keys

Check that `$dir` is the folder of Rehearsal 4. The command deletes settings.

```sh
echo "$dir" && sqlite3 -bail "$dir/ms.db" <platform/deploy/rehearsal.sql
```

Expected: the folder below `rehearsal`, then `delete` and `done`. Without `done`, the file can still hold keys. Then begin
again at Rehearsal 4.

The rehearsal does not test the prices of Alpaca, because this command deletes the key and the watched pairs of Alpaca.

### Rehearsal 6: Install an empty copy

Check before the start: the volumes are new.

```sh
kubectl -n "$space" get pvc
```

Expected: `No resources found`. Otherwise do not install. Find out which copy the volumes belong to.

Read the commit of the Mac:

```sh
curl -s http://127.0.0.1:8080/api/v1/health | jq -r .build.commit
```

Expected: the value of `$commit`. Write it down. Otherwise check out the commit that the Mac runs, and set the values again.

Hand over to the recipe: install the version `$commit` with the heartbeat address and the start of the forward test from
Rehearsal 2. Expected: an address that shows the login page. Otherwise follow the README of the recipe.

### Rehearsal 7: Stop the copy

Hand over to the recipe: run its `--uninstall`. Then look:

```sh
kubectl -n "$space" get pods
```

Expected: `No resources found`. Otherwise wait a minute and repeat the command. The volumes stay. The outside check can send a
message about this stop, and one about the start in Rehearsal 12. Both are right.

### Rehearsal 8: Fill the volume

Create the file pod:

```sh
sed -e "s|:0\{40\}\$|:$commit|" -e 's|^      args: .*|      command: [sleep, infinity]|' platform/deploy/restore.yaml |
  kubectl -n "$space" create -f - &&
  kubectl -n "$space" wait --for=condition=Ready pod/market-signals-restore --timeout=300s
```

Expected: `condition met`. Otherwise read `kubectl -n "$space" describe pod market-signals-restore`.

Send the folder:

```sh
(cd "$dir" && COPYFILE_DISABLE=1 tar --no-xattrs -cf - $files .ms-backup) |
  kubectl -n "$space" exec -i market-signals-restore -- sh -c \
  'rm -rf "/backup/$0" && mkdir "/backup/$0" && tar xf - -C "/backup/$0" && ls -A "/backup/$0"' "${name:?}"
```

Expected: `.ms-backup` and the names in `files`. Otherwise run the command again.

Restore it:

```sh
kubectl -n "$space" exec market-signals-restore -- /app/platform/deploy/entry.sh restore "/backup/$name"
```

Expected: the last line is `restored.`. Otherwise wait a minute, because the first run can still work in the pod. Then run the
same command with the same folder again until it prints this word.

### Rehearsal 9: Compare the files

```sh
sums="$(cd "$dir" && shasum -a 256 $files)" && diff <(echo "$sums") \
  <(kubectl -n "$space" exec market-signals-restore -- \
  sh -c 'cd /app/platform/.dev && sha256sum ms.db && cd data && sha256sum *') && echo "$sums" && echo equal
```

Expected: the last word is `equal`. Otherwise `<` marks the sent file and `>` the file on the volume. Send and restore the
folder again.

### Rehearsal 10: Read the restored database

```sh
kubectl -n "$space" exec market-signals-restore -- sqlite3 /app/platform/.dev/ms.db \
  "SELECT 'setting', key FROM settings ORDER BY key; SELECT 'enabled agents', count(*) FROM agents WHERE enabled = 1"
```

Expected: exactly these three lines. With another result, do not start the copy. Do Rehearsal 4 and 5 again, then continue
at "Send the folder" in Rehearsal 8. The file pod and the volumes stay.

```text
setting|cycleMinutes
setting|watchers
enabled agents|0
```

### Rehearsal 11: Create a recovery code

```sh
kubectl -n "$space" exec market-signals-restore -- /app/platform/deploy/entry.sh recovery-code "$login"
```

Expected: one line with 16 characters and one line with the login name. Write the code down and take no screenshot. With
another name, correct `login` and repeat the command. [Create a recovery code](README.md#create-a-recovery-code) lists the
refusals.

### Rehearsal 12: Start the rehearsal copy

Check before the start: Rehearsal 10 showed two settings and 0 enabled agents, and nothing was restored after it.

```sh
kubectl -n "$space" delete pod market-signals-restore
```

Expected: `deleted`, or `NotFound` after a repeated command. Otherwise repeat the command.

Hand over to the recipe: install the version `$commit` again. Expected: the copy is ready. Write down the time for the
transfer and for the start. Otherwise follow the README of the recipe.

### Rehearsal 13: Read health after 24 hours

```sh
kubectl -n "$space" exec deployment/market-signals -c api -- node -e 'fetch("http://127.0.0.1:8080/api/v1/health")
  .then((r) => r.json()).then((h) => console.log(h.build.commit, JSON.stringify([h.degraded, h.backup])))'
```

Expected: `$commit`, an empty list `[]` and an `ageSeconds` below 93600. With `feed_unreachable` or `feed_age`, the price
source can refuse the address of the cluster. Do not move. For another entry, read the log of the container `api`.

### Rehearsal 14: Use the phone

Open the address of the copy. Try the name and the password without a code first. Expected: the login is refused.

Log in with the recovery code and [set up the authenticator](../README.md#set-up-the-authenticator). Then watch a live price
of OANDA for 10 minutes. Expected: it moves without a reload. Otherwise do not move, and tell the agent what you saw.

### Rehearsal 15: Test the outside check

Look at the check at the outside service. Expected: it is not paused, and its last call is at most 2 minutes old. Otherwise
press "Resume" when it is paused, or follow the first step of the test in
[Create the outside check](README.md#create-the-outside-check).

Stop the copy for 15 minutes:

```sh
kubectl -n "$space" scale deployment/market-signals --replicas=0
```

Expected: one message on the phone about the stop, about 10 to 11 minutes after the last call.

Check before the start: no other database was restored since Rehearsal 10. Then start the copy:

```sh
kubectl -n "$space" scale deployment/market-signals --replicas=1
```

Expected: one message about the recovery. When a message is missing, correct the outside check and repeat this step.

### Rehearsal 16: Bring a backup to the Mac

This copy goes into the work folder. Never put it into `$safe`, because [The cluster is lost](#the-cluster-is-lost) restores
the newest folder there. Find the newest backup:

```sh
name="$(kubectl -n "$space" exec deployment/market-signals -c backup -- sh -c 'cd /backup && ls -td 2*/.ms-backup | head -1')" &&
  name="${name%/.ms-backup}" && dir="$work/rehearsal/cluster/$name" && echo "$dir"
```

Expected: a folder below `rehearsal/cluster`, from today or yesterday. Otherwise read the log of the container `backup`.

Copy it:

```sh
(umask 077 && mkdir -p "$work/rehearsal/cluster" && kubectl -n "$space" exec deployment/market-signals -c backup -- \
  tar cf - -C /backup "${name:?}" | tar xf - -C "$work/rehearsal/cluster") && ls -A "$dir"
```

Expected: `.ms-backup`, `ms.db` and the files that the copy has. Otherwise run the command again.

Compare it:

```sh
sums="$(cd "$dir" && shasum -a 256 *)" && diff <(echo "$sums") \
  <(kubectl -n "$space" exec deployment/market-signals -c backup -- sh -c 'cd "/backup/$0" && sha256sum *' "$name") &&
  echo "$sums" && echo equal
```

Expected: the last word is `equal`. Otherwise copy it again.

Check the database:

```sh
sqlite3 "file:$dir/ms.db?immutable=1" 'PRAGMA integrity_check'
```

Expected: `ok`. Otherwise the way back does not work. Do not move, and tell the agent.

## Move

Move while the markets are closed, and only after a complete rehearsal. The copy is offline from Move 5 to Move 10.

### Move 1: Compare the commits

```sh
curl -s http://127.0.0.1:8080/api/v1/health | jq -r .build.commit; echo "$commit"
kubectl -n "$space" exec deployment/market-signals -c api -- node -e \
  'fetch("http://127.0.0.1:8080/api/v1/health").then((r) => r.json()).then((h) => console.log(h.build.commit))'
```

Expected: the same commit three times. Write it down. Otherwise update one side first and begin again here.

### Move 2: Pause the outside check

Press "Pause" for the check at the outside service. Expected: it shows that the check is paused. Otherwise it sends a message
during the move, which you can ignore. The rehearsal copy still calls, and at some services a call ends the pause. Move 3
therefore looks at the check again.

### Move 3: Stop the rehearsal copy

Hand over to the recipe: run its `--uninstall`. Then look:

```sh
kubectl -n "$space" get pods
```

Expected: `No resources found`. Otherwise wait a minute and repeat the command.

Look at the outside check directly after this. Expected: it is paused. Otherwise a last call ended the pause. Press "Pause"
again within 10 minutes after the stop. It then stays paused, because no copy calls it.

### Move 4: Empty the folder of the notes and the journal

Create the file pod:

```sh
sed -e "s|:0\{40\}\$|:$commit|" -e 's|^      args: .*|      command: [sleep, infinity]|' platform/deploy/restore.yaml |
  kubectl -n "$space" create -f - &&
  kubectl -n "$space" wait --for=condition=Ready pod/market-signals-restore --timeout=300s
```

Expected: `condition met`. Otherwise read `kubectl -n "$space" describe pod market-signals-restore`.

Empty the folder:

```sh
kubectl -n "$space" exec market-signals-restore -- \
  sh -c 'cd /app/platform/.dev && rm -rf data && mkdir data && ls -A data && echo empty'
```

Expected: only `empty`. Otherwise repeat the command.

### Move 5: Stop the Mac (live data)

```sh
for job in watchdog api worker web backup rotate-logs; do
  launchctl disable "gui/$(id -u)/com.market-signals.platform-$job"
  launchctl bootout "gui/$(id -u)/com.market-signals.platform-$job"
done
```

Expected: no output. An error of `bootout` does not matter, because the next command decides. `disable` also prevents a start
at the next login. Then look:

```sh
platform/scripts/switch-launchd.sh status | grep platform-; lsof -nP -iTCP:8080 -sTCP:LISTEN; lsof platform/.dev/ms.db*; echo checked
```

Expected: six lines with `not loaded:`, then `checked`, and nothing else. Otherwise wait a minute and repeat the second
command. When it still differs, follow [Back to the Mac before the start](#back-to-the-mac-before-the-start).

### Move 6: Make the last backup (live data)

```sh
(umask 077 && platform/scripts/backup.sh "$work/last")
```

Expected: `backup written to`. Otherwise correct the cause and repeat the command.

```sh
dir="$(ls -d "$work"/last/2*/.ms-backup | tail -1)" && dir="${dir%/.ms-backup}" && name="${dir##*/}" && echo "$dir"
```

Expected: the folder that the backup printed. Otherwise do not go on.

Look for the journal again, because the first setup can have created it after Rehearsal 3:

```sh
ls -l "<value of MS_PULLBACK_JOURNAL>"
```

Expected: the file. Then run `files="ms.db notes.md pb1.jsonl"`. "No such file" is right only when Rehearsal 3 showed the same.

Only when this file exists and is another one than `data/pb1.jsonl`, add the journal:

```sh
cp -p "<value of MS_PULLBACK_JOURNAL>" "$dir/pb1.jsonl"
```

Only when the Mac has the setting `notesFile`, add the notes:

```sh
cp -p "<value of notesFile>" "$dir/notes.md"
```

Look at the files to send:

```sh
(cd "$dir" && ls -l $files .ms-backup)
```

Expected: `.ms-backup` and the names in `files`, with `pb1.jsonl` when the journal exists. Otherwise add the missing file.

### Move 7: Send and restore (live data)

Send the files. The command never sends `settings.json`:

```sh
(cd "$dir" && COPYFILE_DISABLE=1 tar --no-xattrs -cf - $files .ms-backup) |
  kubectl -n "$space" exec -i market-signals-restore -- sh -c \
  'rm -rf "/backup/$0" && mkdir "/backup/$0" && tar xf - -C "/backup/$0" && ls -A "/backup/$0"' "${name:?}"
```

Expected: `.ms-backup` and the names in `files`. Otherwise run the command again.

Restore them:

```sh
kubectl -n "$space" exec market-signals-restore -- /app/platform/deploy/entry.sh restore "/backup/$name"
```

Expected: the last line is `restored.`. Otherwise wait a minute, because the first run can still work in the pod. Then run the
same command with the same folder again until it prints this word.

From now on, the volume holds the live data. An install starts a copy that trades and sends alerts.

### Move 8: Compare the files (live data)

```sh
sums="$(cd "$dir" && shasum -a 256 $files)" && diff <(echo "$sums") \
  <(kubectl -n "$space" exec market-signals-restore -- \
  sh -c 'cd /app/platform/.dev && sha256sum ms.db && cd data && sha256sum *') && echo "$sums" && echo equal
```

Expected: the last word is `equal`. Otherwise do not start the copy. Follow
[Back to the Mac before the start](#back-to-the-mac-before-the-start).

Only when the Mac has the setting `notesFile`, delete it in the cluster:

```sh
kubectl -n "$space" exec market-signals-restore -- sqlite3 /app/platform/.dev/ms.db \
  "DELETE FROM settings WHERE key = 'notesFile'; SELECT changes()"
```

Expected: `1`. Otherwise read the name of the setting again. The alert filter then reads `data/notes.md`.

### Move 9: Create a recovery code (live data)

```sh
kubectl -n "$space" exec market-signals-restore -- /app/platform/deploy/entry.sh recovery-code "$login"
```

Expected: one line with 16 characters and one line with the login name. Write the code down and take no screenshot. Without
this line, the live data does not start. With another name, correct `login` and repeat the command.

### Move 10: Start the live copy (live data)

Delete the file pod:

```sh
kubectl -n "$space" delete pod market-signals-restore
```

Expected: `deleted`, or `NotFound` after a repeated command. Otherwise repeat the command.

Check before the start: nothing runs on the Mac.

```sh
platform/scripts/switch-launchd.sh status | grep platform-; lsof -nP -iTCP:8080 -sTCP:LISTEN; lsof platform/.dev/ms.db*; echo checked
```

Expected: six lines with `not loaded:`, then `checked`, and nothing else. Otherwise do not install, because the Mac can have
written new data. Run the first line of the command in Move 1 again. When the Mac shows another commit than `$commit`, write
it down and run `commit="<that commit>"`. Then begin again at Move 4. When the Mac shows no commit, follow
[Back to the Mac before the start](#back-to-the-mac-before-the-start).

Hand over to the recipe: install the version `$commit`. Expected: the copy is ready. From now on, only the cluster trades and
sends alerts. For every other result, follow [The install fails](#the-install-fails).

### Move 11: Start the outside check

Press "Resume" for the check at the outside service. When a call already ended the pause, there is nothing to press. Expected:
the check is not paused, and a call arrives within 2 minutes. Otherwise read the log:

```sh
kubectl -n "$space" logs deployment/market-signals -c heartbeat --since=2m
```

`no call` names the fault of the copy, which Move 13 also shows. `the call failed` names the fault of the outside service or
of the address. When the command prints nothing, the calls go to another address. Correct the address in the recipe. Then do
the check of Move 10 again and install the version `$commit` again.

### Move 12: Log in and set the address of the links (live data)

Open the address of the copy. Log in with the recovery code and
[set up the authenticator](../README.md#set-up-the-authenticator). Expected: the Desk. Otherwise follow the linked section.

Set the address:

```sh
kubectl -n "$space" exec deployment/market-signals -c api -- sqlite3 -cmd '.timeout 10000' /app/platform/.dev/ms.db \
  "INSERT INTO settings (key, value, revision) SELECT 'consoleUrl', json_quote('$url'), max(revision) FROM settings_revisions
  WHERE true ON CONFLICT (key) DO UPDATE SET value = excluded.value; SELECT value FROM settings WHERE key = 'consoleUrl'"
```

Expected: the new address in quotes, without a slash at the end. Otherwise correct `url` and repeat the command. New
messages then open the new console. Links in old messages stop working.

### Move 13: Check the copy

Read health:

```sh
kubectl -n "$space" exec deployment/market-signals -c api -- node -e 'fetch("http://127.0.0.1:8080/api/v1/health")
  .then((r) => r.json()).then((h) => console.log(h.build.commit, JSON.stringify([h.degraded, h.backup])))'
```

Expected: `$commit`, an empty list `[]` and an `ageSeconds`. Otherwise read the log of the container `api`.

Check the forward test:

```sh
kubectl -n "$space" logs deployment/market-signals -c api | grep -E 'pullback journal (on|off)'
```

Expected: `pullback journal on` with the start of Rehearsal 2. Otherwise the copy records nothing. Correct the start in the
recipe. Then do the check of Move 10 again and install the version `$commit` again.

Read the last closed trade of the Mac, in UTC:

```sh
sqlite3 "file:$dir/ms.db?immutable=1" "SELECT close_time, instrument, side, round(realized, 2) FROM ledger_trades ORDER BY close_time DESC LIMIT 1"
```

Open the Portfolio page. Expected: the same trade is the last closed one. Otherwise follow [Way back](#way-back).

Open the page of the Alpaca account. Expected: no stop. Otherwise follow
[Watch of the Alpaca account](../README.md#watch-of-the-alpaca-account).

Ask the chat one question. Expected: an answer. Otherwise check the provider and its key on the Settings page.

Start one voice conversation. Expected: an answer that you hear. Otherwise check the key of the voice service in Settings.

### Move 14: Copy the first backup to a protected place

Run the commands of [Copy a backup to another place](#copy-a-backup-to-another-place). Expected: `equal`. Otherwise copy it
again.

### Move 15: Wait for the market

After the market opens, wait for the first candle, the first alert and the first bot decision. Press the link of the alert on
the phone. Expected: it opens the instrument. Otherwise repeat the second command of Move 12. When candles, alerts or
decisions are missing, read health as in Move 13. When you cannot correct it, follow [Way back](#way-back).

Only when the Mac showed prices of Alpaca, check them after the exchange in New York opens. Open Settings, tab Providers, and
press an instrument with many trades in the card "Alpaca prices", for example "S&P 500 fund". Expected: its page shows
`live · updated` with the present time. Otherwise read the first sentence of the card. When it names a missing or refused key,
follow [Alpaca test account](../README.md#alpaca-test-account). Otherwise wait 2 minutes and look again. When the page still
shows another text, tell the agent.

## Back to the Mac before the start

Use this only when the api container of the cluster never started with the live data.

Delete the file pod when it exists:

```sh
kubectl -n "$space" delete pod market-signals-restore --ignore-not-found
```

Check before the start: no pod.

```sh
kubectl -n "$space" get pods
```

Expected: `No resources found`. Otherwise do not start the Mac.

Start the Mac (live data):

```sh
for job in api worker web backup rotate-logs watchdog; do
  launchctl enable "gui/$(id -u)/com.market-signals.platform-$job"
  launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/com.market-signals.platform-$job.plist
done
```

Expected: no output. An error for a job that is still loaded is right. Then look:

```sh
platform/scripts/switch-launchd.sh status
```

Expected: six lines with `loaded:` and `console: answering`. Otherwise wait a minute and repeat the command. When a job
still does not run, use `MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up`.

The folder of the last backup is void now, because the Mac writes new data. After Move 7, the cluster volume still holds the
live data, so do not install there.

Look at the outside check. Expected: it is paused. Otherwise press "Pause", because no copy calls it until the next try. Move
11 resumes it.

Before a new try, run the first line of the command in Move 1 again. Expected: the value of `$commit`. When the Mac shows
another commit, write it down and run `commit="<that commit>"`. Without a commit, do not begin. A new try begins at Move 4
and makes a new backup.

## The install fails

"Not ready" can also mean that the api runs and trades. First read the state of the container `api`:

```sh
kubectl -n "$space" get pod -l app=market-signals -o jsonpath='{range .items[*].status.containerStatuses[?(@.name=="api")]}{.state} last={.lastState} restarts={.restartCount}{"\n"}{end}'
```

Write down the line. The container started when the line holds `running` or `terminated`, or when `restarts` is above 0. It
never started when the line holds only `waiting`, with `last={}` and `restarts=0`. Every other answer is not clear.

Hand over to the recipe: run its `--uninstall`. Then look:

```sh
kubectl -n "$space" get pods
```

Expected: `No resources found`. Otherwise wait a minute and repeat the command.

Look at the outside check directly after this. Expected: it is paused. Otherwise the copy called it before the stop. Press
"Pause" again within 10 minutes after the stop.

When the container never started, follow [Back to the Mac before the start](#back-to-the-mac-before-the-start). When it
started, or when the answer is not clear, follow [Way back](#way-back).

## Way back

This works for 14 days. In this time, give the cluster copy no update that holds a migration.

### Way back 1: Pause the outside check

Press "Pause" for the check. Expected: it is paused. Otherwise it sends a message, which you can ignore. The copy still calls,
and at some services a call ends the pause. Way back 2 therefore looks at the check again.

Read the commit of the cluster copy:

```sh
image="$(kubectl -n "$space" get deployment market-signals -o jsonpath='{.spec.template.spec.containers[?(@.name=="api")].image}')" &&
  commit="${image##*:}" && echo "$commit"
```

Expected: a full commit. Write it down. When the copy is already uninstalled, the command prints `NotFound`. Then run
`commit="<full commit of the cluster copy>"` with the version that you installed last, from Move 1 or from a later update.

### Way back 2: Stop the copy

Hand over to the recipe: run its `--uninstall`. Then look:

```sh
kubectl -n "$space" get pods
```

Expected: `No resources found`. Otherwise wait a minute and repeat the command. The Mac starts only after this check.

Look at the outside check directly after this. Expected: it is paused. Otherwise a last call ended the pause. Press "Pause"
again within 10 minutes after the stop. It stays paused, because the Mac does not call it.

### Way back 3: Bring the data to the Mac (live data)

Create the file pod:

```sh
sed -e "s|:0\{40\}\$|:$commit|" -e 's|^      args: .*|      command: [sleep, infinity]|' platform/deploy/restore.yaml |
  kubectl -n "$space" create -f - &&
  kubectl -n "$space" wait --for=condition=Ready pod/market-signals-restore --timeout=300s
```

Expected: `condition met`. Otherwise read `kubectl -n "$space" describe pod market-signals-restore`.

Make a backup:

```sh
kubectl -n "$space" exec market-signals-restore -- /app/platform/scripts/backup.sh /backup
```

Expected: `backup written to`. The database is damaged only when the output holds `failed its integrity check`, `malformed` or
`not a database`. Then go on. The next command finds the newest older backup, and up to 24 hours of changes are lost. After
every other error, for example a full volume, stop and tell the agent.

Find the newest backup:

```sh
name="$(kubectl -n "$space" exec market-signals-restore -- sh -c 'cd /backup && ls -td 2*/.ms-backup | head -1')" &&
  name="${name%/.ms-backup}" && dir="$work/back/$name" && echo "$dir"
```

Expected: the folder that the backup printed, or the newest older one when the database is damaged. Otherwise do not go on.

Copy it:

```sh
(umask 077 && mkdir -p "$work/back" && kubectl -n "$space" exec market-signals-restore -- \
  tar cf - -C /backup "${name:?}" | tar xf - -C "$work/back") && ls -A "$dir"
```

Expected: `.ms-backup`, `ms.db` and the files that the copy has. Otherwise run the command again.

Compare it:

```sh
sums="$(cd "$dir" && shasum -a 256 *)" && diff <(echo "$sums") \
  <(kubectl -n "$space" exec market-signals-restore -- sh -c 'cd "/backup/$0" && sha256sum *' "$name") &&
  echo "$sums" && echo equal
```

Expected: the last word is `equal`. Otherwise copy it again.

Only when the database is damaged, replace the older notes and the older journal in this folder with the present ones:

```sh
kubectl -n "$space" exec market-signals-restore -- tar cf - -C /app/platform/.dev/data . | tar xf - -C "$dir" && ls -l "$dir"
```

Expected: no error, and the files that the copy has with their last times. Otherwise run the command again. While it fails,
do not do Way back 8, because it deletes these files in the cluster.

### Way back 4: Restore on the Mac (live data)

```sh
platform/scripts/backup.sh restore "$dir"
```

Type `restore`. Expected: `restored.`. The Mac has no mark for an incomplete restore, so do not go on without this word. Run
the same command again with the same folder until it prints this word.

### Way back 5: Prepare the checkout (live data)

```sh
git fetch origin && git switch --detach "$commit" && git rev-parse HEAD
```

Expected: the commit that you wrote down in Way back 1. Otherwise run `commit="<that commit>"` and then the command again.

Open the env file:

```sh
nano platform/.dev/env
```

Set `MS_PULLBACK_JOURNAL` to the full path of `data/pb1.jsonl` in the main checkout and save. Then look:

```sh
grep '^MS_PULLBACK_' platform/.dev/env
```

Expected: the new path and the same start as in the cluster. Otherwise correct the file.

Only when the database was damaged or the cluster is lost, create a recovery code now. The restored backup can be older than
the last setup of the authenticator. Its old codes then work again, and the codes of the present authenticator do not. Skip
this when the Mac asks for no login:

```sh
(cd platform && go run ./cmd/api -db .dev/ms.db -recovery-code "<login name of the Mac>")
```

Expected: one line with 16 characters and one line with the login name of the Mac. Write the code down and take no screenshot.
With another name, correct it and repeat the command. Without this code, do not start the Mac.

### Way back 6: Start the Mac (live data)

Check before the start: no pod of the copy.

```sh
kubectl -n "$space" get pods
```

Expected: only the file pod `market-signals-restore`, which starts no api. Otherwise do not start the Mac.

Enable the jobs:

```sh
for job in api worker web backup rotate-logs watchdog; do launchctl enable "gui/$(id -u)/com.market-signals.platform-$job"; done
```

Expected: no output. Then start them:

```sh
MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up
```

Type `y`. Expected: six lines with `loaded:` at the end and no error. `up` itself compares the commit of health. Otherwise
follow the message and run the command again.

When you created a recovery code in Way back 5, log in with it and
[set up the authenticator](../README.md#set-up-the-authenticator). Then go on with Way back 7.

Otherwise the Mac has the backup that Way back 3 made. With the same login name, the authenticator of the cluster copy works
on the Mac too. When you did not set up an authenticator in Move 12, log in with the recovery code of Move 9
and [set up the authenticator](../README.md#set-up-the-authenticator). When the Mac asks for a login with another name than the
cluster, create a code for that name:

```sh
(cd platform && go run ./cmd/api -db .dev/ms.db -recovery-code "<login name of the Mac>")
```

Expected: one line with 16 characters and one line with the login name of the Mac. With another name, correct it and repeat
the command. Then [set up the authenticator](../README.md#set-up-the-authenticator).

### Way back 7: Set the address of the links back (live data)

```sh
sqlite3 -cmd '.timeout 10000' platform/.dev/ms.db \
  "UPDATE settings SET value = json_quote('<old address of the Mac>') WHERE key = 'consoleUrl'; SELECT changes()"
```

Expected: `1`. Otherwise run the command again. New links open the console of the Mac.

### Way back 8: Delete the live database in the cluster (live data)

First compare the Mac with the backup of Way back 3:

```sh
for db in "file:$dir/ms.db?immutable=1" platform/.dev/ms.db; do
  sqlite3 "$db" "SELECT (SELECT max(close_time) FROM ledger_trades), (SELECT max(time) FROM candles)"
done
```

Expected: both times in the second line are at least as new as in the first line. Otherwise delete nothing and tell the agent.

```sh
kubectl -n "$space" exec market-signals-restore -- \
  sh -c 'cd /app/platform/.dev && rm -rf ms.db ms.db-wal ms.db-shm .pre-restore-* data && ls -A'
```

Expected: no `ms.db`, no `.pre-restore-` folder and no `data`. Otherwise repeat the command. A later install starts an
empty copy that trades nothing. The backups stay.

### Way back 9: Delete the file pod

```sh
kubectl -n "$space" delete pod market-signals-restore
```

Expected: `deleted`, or `NotFound` after a repeated command. Otherwise repeat the command.

### The cluster is lost

The newest copy in `$safe` is then the way back. The changes after it are lost.

Check before the start: the provider of the machine confirms that it is off or that its disk is gone. "Not reachable" is not
enough, because the copy can still trade and send alerts. Without this answer, do not start the Mac.

```sh
dir="$(ls -d "$safe"/2*/.ms-backup | tail -1)" && dir="${dir%/.ms-backup}" && echo "$dir"
```

Expected: the newest weekly copy.

Only when no copy in `$safe` ended with `equal`, for example because Move 14 did not succeed, use the folder of Move 6:

```sh
dir="$(ls -d "$work"/last/2*/.ms-backup | tail -1)" && dir="${dir%/.ms-backup}" && echo "$dir"
```

Expected: the folder of Move 6. Otherwise do not go on.

Then run `commit="<full commit of the cluster copy>"` with the version that you installed last, from Move 1 or from a later
update. Do Way back 4 to 7. Skip the look at the pods in Way back 6, because the provider gave the answer.

When the machine comes back, do Way back 2 first, create the file pod as in Way back 3, and then do Way back 8 and 9.

A backup that is older than an order at Alpaca causes a stop of the test account after its restore. The recovery is a new
test account.

## Tasks after the move

### Change the notes

Read the present notes into the file `notes.md` in the work folder. This replaces an older file there:

```sh
kubectl -n "$space" exec deployment/market-signals -c api -- cat /app/data/notes.md >"$work/notes.md"
```

Expected: no output. Only `cat: /app/data/notes.md: No such file or directory` means that the copy has no notes yet, and the
empty file is then right. After another error, stop. Change the file, then send it:

```sh
kubectl -n "$space" exec -i deployment/market-signals -c api -- \
  sh -c 'cat >/app/data/notes.new && mv /app/data/notes.new /app/data/notes.md && cat /app/data/notes.md' <"$work/notes.md"
```

Expected: the new text. Otherwise run the command again. The alert filter reads the file for each alert, without a restart.

### Copy a backup to another place

Do this once a week and before each update. Find the newest backup:

```sh
name="$(kubectl -n "$space" exec deployment/market-signals -c backup -- sh -c 'cd /backup && ls -td 2*/.ms-backup | head -1')" &&
  name="${name%/.ms-backup}" && dir="$safe/$name" && echo "$dir"
```

Expected: a folder name from today or yesterday, and after an install the time of its start. Otherwise read the log of the
container `backup`.

Copy it:

```sh
(umask 077 && mkdir -p "$safe" && kubectl -n "$space" exec deployment/market-signals -c backup -- \
  tar cf - -C /backup "${name:?}" | tar xf - -C "$safe") && ls -A "$dir"
```

Expected: `.ms-backup`, `ms.db` and the files that the copy has. Otherwise run the command again.

Compare it:

```sh
sums="$(cd "$dir" && shasum -a 256 *)" && diff <(echo "$sums") \
  <(kubectl -n "$space" exec deployment/market-signals -c backup -- sh -c 'cd "/backup/$0" && sha256sum *' "$name") &&
  echo "$sums" && echo equal
```

Expected: the last word is `equal`. Then delete the older copy in `$safe`. Otherwise copy it again and keep the older one.

### Look at the newest alert delivery

Do this once a week, because the heartbeat does not see a failed message.

```sh
kubectl -n "$space" exec deployment/market-signals -c api -- sqlite3 /app/platform/.dev/ms.db \
  "SELECT created_at, alert_id, status, attempts, last_error FROM alert_deliveries ORDER BY created_at DESC LIMIT 1"
```

Expected: `sent`, and a time that fits your last alert. With `failed`, read the error at the end of the line.
[Alert delivery](../README.md#alert-delivery) explains it.

## Removal on the Mac, after the 14 days

Do this only when you do not need the way back any more. All steps are live data, and nothing brings the files back. The
checkout, the development stack and the research files stay.

First copy a new backup to the protected place as in [Copy a backup to another place](#copy-a-backup-to-another-place).
Without `equal`, delete nothing.

Look again that nothing runs on the Mac:

```sh
platform/scripts/switch-launchd.sh status | grep platform-; lsof platform/.dev/ms.db*; echo checked
```

Expected: six lines with `not loaded:`, then `checked`. Otherwise do not go on.

Delete the six plists:

```sh
for job in api worker web backup rotate-logs watchdog; do rm -f ~/Library/LaunchAgents/com.market-signals.platform-$job.plist; done
```

Expected: no output. Otherwise read the error.

Delete the live env file, the live database, the replaced files and the old settings:

```sh
rm -rf platform/.dev/env platform/.dev/ms.db platform/.dev/ms.db-wal platform/.dev/ms.db-shm platform/.dev/.pre-restore-* data/settings.json
```

Expected: no output. Otherwise read the error.

Delete the folders of the rehearsal, of the last backup and of the way back:

```sh
echo "$work" && rm -rf "${work:?}"/rehearsal "${work:?}"/last "${work:?}"/back
```

Expected: only the work folder. Otherwise correct `work`.

List the old backups of the Mac:

```sh
ls -d "$backups"/2* tmp/backups/2*
```

Expected: only backup folders. Delete each one in the Finder and empty the trash. Do the same with each older `backups.tar`.
The newest copy in `$safe` stays. Exactly this one backup remains, and each weekly copy replaces it.
