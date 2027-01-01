# LaunchAgent setup

The live stack runs as user LaunchAgents on macOS. `platform/scripts/switch-launchd.sh up` writes their plists to
`~/Library/LaunchAgents/` and loads them. The jobs run from the main checkout and only while you are logged in. The
[README](../README.md#2-install-under-launchd) describes `up` and its checks.

| Job | Runs |
|---|---|
| `com.market-signals.platform-api` | the control plane, kept alive |
| `com.market-signals.platform-worker` | the worker, kept alive |
| `com.market-signals.platform-web` | the console on port 3737, kept alive |
| `com.market-signals.platform-backup` | `backup.sh scheduled`, every day at 03:30 |
| `com.market-signals.platform-rotate-logs` | `rotate-logs.sh`, every day at 04:00 |
| `com.market-signals.platform-watchdog` | `watchdog.sh`, every 5 minutes |

Each job writes its log to `platform/.dev/<name>.launchd.log`, for example `platform/.dev/api.launchd.log`.

```sh
platform/scripts/switch-launchd.sh status                                        # read-only
launchctl bootout gui/$(id -u)/com.market-signals.platform-api                   # stop one job until the next login or up
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.market-signals.platform-api.plist   # start it again
```

## Remove the old LaunchAgents

The Node engine (`com.market-signals.signal-server`) and the old five-minute watcher (`com.market-signals.supertrend`)
are retired. `up` does not install, start, stop or change them. `status` lists each one as `retired` while its job is
loaded or its plist exists.

These are owner steps. Do them only after a version of `up` that does not need the engine plist is deployed. An older
`up` refuses to run without that plist. Run the commands from the main checkout.

1. Pull `main` and deploy it:

   ```sh
   MS_ALLOW_LIVE_SWITCH=1 platform/scripts/switch-launchd.sh up
   ```

   Continue only when `up` ends without an error and its last status shows each installed old job with `retired`.
2. Unload both jobs. For a job that is not loaded, `launchctl` prints an error, which you can ignore:

   ```sh
   launchctl bootout gui/$(id -u)/com.market-signals.signal-server
   launchctl bootout gui/$(id -u)/com.market-signals.supertrend
   ```

3. Remove the plists and the copies that earlier versions of `up` kept in `.ms-backup`:

   ```sh
   command rm -f ~/Library/LaunchAgents/com.market-signals.signal-server.plist \
     ~/Library/LaunchAgents/com.market-signals.supertrend.plist \
     ~/Library/LaunchAgents/.ms-backup/com.market-signals.signal-server.plist \
     ~/Library/LaunchAgents/.ms-backup/com.market-signals.supertrend.plist \
     ~/Library/LaunchAgents/.ms-backup/com.market-signals.supertrend.plist.disabled
   rmdir ~/Library/LaunchAgents/.ms-backup
   ```

   If `rmdir` reports that the folder is not empty, list it with `ls -A ~/Library/LaunchAgents/.ms-backup`. Remove each
   other copy of the two plists and run `rmdir` again. When you repeat this step, `rmdir` can report
   `No such file or directory`. You can ignore that error.
4. Check that `platform/scripts/switch-launchd.sh status` names neither job.

The files in `data/` stay. `data/settings.json` still holds `backupDir`, and the daily backup no longer copies the Node databases.
