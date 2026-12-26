# Run a copy in containers

One image holds the api, the worker, the console and the backup. The container argument selects the process: `api`,
`worker`, `console`, `backup` or `restore <backup folder>`. The image is not published, so you build it.

## Build and check

Build from the root of a normal clone. The build reads the `.git` folder and takes only the committed files of the
checked-out commit from it. It fails in a worktree, where `.git` is a file.

```sh
docker build -f platform/deploy/Dockerfile -t market-signals:local .
platform/deploy/check.sh market-signals:local
```

`check.sh` needs `docker`, `git` and `jq`. It starts its own copy on an empty volume without a network, checks it in
about a minute and removes it.

## Start a copy

The api, the worker and the console must share one loopback address, as in a pod. The worker gets the model key only over
loopback, and the console calls the api at `127.0.0.1:8080`. The worker and the console therefore use the network of the
api container, and the api container publishes the port of the console.

Put these lines in an env file outside the repository, with your own values. See [Login](../README.md#login) for the
rules of the name and the password. Docker reads the file without a shell, so write each value without quotes.

```sh
MS_LOGIN=<name>:<password>
MS_WORKER_TOKEN=<token>
MS_INGEST_TOKEN=<token>
MS_OPERATOR_TOKEN=<token>
MS_ALLOWED_ORIGINS=127.0.0.1:3100
TZ=Europe/Berlin
```

Put the line with `MS_WORKER_TOKEN` in a second env file for the worker as well. The worker needs no other secret.

```sh
docker run -d --name ms-api -p 127.0.0.1:3100:3000 --env-file <file> -v ms-db:/app/platform/.dev \
  -v ms-backup:/backup:ro market-signals:local api
docker run -d --name ms-worker --network container:ms-api --env-file <worker file> market-signals:local worker
docker run -d --name ms-console --network container:ms-api market-signals:local console
docker run -d --name ms-backup --network none --restart on-failure -e TZ=Europe/Berlin -v ms-db:/app/platform/.dev \
  -v ms-backup:/backup market-signals:local backup
```

Open `http://127.0.0.1:3100` and log in. [Start a new copy](../README.md#start-a-new-copy) lists what to set next.

- `MS_LOGIN` is required. Without it the api ends with an error, because it listens on every address of the container.
- `MS_ALLOWED_ORIGINS` is the host and port in the address bar of the browser. With another value the api refuses the
  login.
- Without `TZ`, alert times are in UTC.
- The processes run as the user 1000, who must be able to write to the volume of the database and to the volume of the
  backups.
- One api runs per volume. A second one refuses to start and names the holder. Stop the first one, then start it again.
- The console logs `fatal: ambiguous argument 'HEAD'` once at its start, because the image holds no commit. This has no
  effect. The console got its commit in the build.
- The worker and the console use the network of the api container. After a restart of the api container, restart them as
  well: `docker restart ms-worker ms-console`. When you create the api container again, create them again as well.

## Back up

The argument `backup` copies the database into a new folder below `/backup` when it starts and then every 24 hours. It
runs beside the api and needs no secret. [backup.sh](../scripts/backup.sh) makes and checks each copy. It keeps the
copies of the last seven days and always the newest one.

- When a copy fails, the process ends with an error, and `--restart on-failure` starts it again. This also happens when
  the backup starts before the api has created the database.
- Give the api and the backup the same `TZ`. The name of a folder is a local time, and the api calculates the age from
  it.
- The health answer shows the age of the newest copy in `backup.ageSeconds`. The value is null while there is no copy.
- A copy holds the provider keys as plain text.
- A backup that is killed leaves a folder without the file `.ms-backup`. A restore refuses this folder, and nothing
  removes it. Remove it by hand.
- Volumes on the same disk are lost together. Copy the backups to another place as well.

## Restore

A restore replaces the database with one copy. It does not ask before it does this.

```sh
docker run --rm --network none -v ms-backup:/backup:ro --entrypoint ls market-signals:local /backup
docker stop ms-api
docker run --rm --network none -v ms-db:/app/platform/.dev -v ms-backup:/backup market-signals:local \
  restore /backup/<folder>
docker start ms-api
docker restart ms-worker ms-console
```

- The restore refuses while an api runs, while the backup makes a copy or while another restore runs. It also refuses a
  folder without the file `.ms-backup`. A refused restore does not change the database.
- The restore needs write access to the volume of the backups, because SQLite creates temporary files beside the copy
  while it checks it.
- The restore is complete when it prints `restored.` and ends without an error.
- When a restore is killed or fails in the middle, the api and the backup refuse to start on this database. Run the
  restore again with the same folder or with another one.
- The database from before the restore stays on its volume in `/app/platform/.dev/.pre-restore-<time>.<letters>/`. Each
  restore adds such a folder, and nothing removes them. Remove them by hand when you do not need them any more.
- After a power loss of the host during a restore, the database that the restore kept can be incomplete. Keep the backup
  folders until the api runs again.
- For a new copy from a backup, use the name of a new volume in place of `ms-db`.
