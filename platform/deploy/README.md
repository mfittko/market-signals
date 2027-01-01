# Run a copy in containers

One image holds the api, the worker, the console, the backup and the heartbeat. The container argument selects the process:
`api`, `worker`, `console`, `backup`, `heartbeat` or `restore <backup folder>`. `recovery-code <login name>` is a command
that you run in a container ([Create a recovery code](#create-a-recovery-code)). You can run a copy with Docker or
[in a cluster](#run-a-copy-in-a-cluster).

## Get the image

CI publishes the image of each push to main as `ghcr.io/mfittko/market-signals:<full commit>`, for amd64 only. It
publishes only an image that passed `check.sh` in the same run, and only after all other CI jobs passed.

The first push creates a private package. The owner of the repository makes it public once: open the package
`market-signals` on GitHub, then "Package settings", "Change visibility", "Public". GitHub does not allow a public
package to become private again. Until this step, a pull without a login fails.

The Docker commands below use the name of a local build, `market-signals:local`. Give the published image this name:

```sh
docker pull ghcr.io/mfittko/market-signals:<full commit>
docker tag ghcr.io/mfittko/market-signals:<full commit> market-signals:local
```

For another processor or for a commit that is not on main, build the image.

### Build and check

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

[Create a recovery code](#create-a-recovery-code). Then open `http://127.0.0.1:3100`, log in with this code and
[set up the authenticator](../README.md#set-up-the-authenticator). Until then, every login is refused.
[Start a new copy](../README.md#start-a-new-copy) lists what to set next.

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

## Create a recovery code

The command prints a recovery code for the [setup of an authenticator](../README.md#set-up-the-authenticator). It also
removes the present authenticator and ends all sessions. `<name>` is the login name in `MS_LOGIN`. With Docker:

```sh
docker exec ms-api /app/platform/deploy/entry.sh recovery-code <name>
```

In a cluster:

```sh
kubectl -n <space> exec deployment/market-signals -c api -- /app/platform/deploy/entry.sh recovery-code <name>
```

Run it in these cases:

- for a new copy, after its first start
- after the first update to a version that asks for a code. The bots, the alerts and the routes with a token work without
  the setup.
- after each restore of a backup from before the last setup or the last run of this command, and before the api starts.
  Without the command, the old phone, its cookies of the last 30 days and the old recovery code work again. The api cannot
  see that its database is older.
- after a restore of a database without an authenticator. The copy stays closed until you run the command.
- for a stolen phone, and for a lost phone without a recovery code. For a stolen phone, restart the api afterwards, because
  an open voice session continues until then.

While the api is stopped, run the command in a container that only sleeps. In a cluster, use the pod in step 5 of
[Restore a copy in a cluster](#restore-a-copy-in-a-cluster). With Docker:

```sh
docker run -d --name ms-recovery --network none -v ms-db:/app/platform/.dev --entrypoint sleep market-signals:local 900
docker exec ms-recovery /app/platform/deploy/entry.sh recovery-code <name>
docker rm -f ms-recovery
```

- Never use the command as the argument of a container or in the `args` of a pod, because the log would then hold the code.
- The command refuses a missing database, a database of an older version and another name than the one in `MS_LOGIN`. Start
  this version once, or use the right name. When `MS_LOGIN` is not set in the container, the command cannot check the name
  and prints it on the error output. Compare it with the name in your secret.
- During a restore, and after one that did not finish, the command refuses. Run the restore again until it prints
  `restored.`.

## Back up

The argument `backup` copies the database into a new folder below `/backup` when it starts and then every 24 hours. It
runs beside the api and needs no secret. [backup.sh](../scripts/backup.sh) makes and checks each copy. It keeps the
copies of the last seven days and always the newest one.

Each copy also holds these two files, when they exist. In a container, the folder `/app/data` is on the volume of the
database.

- `data/notes.md`: the trader notes, which the alert filter reads
- `data/pb1.jsonl`: the journal of the [forward test](../../docs/research/experiments/pullback/forward-test.md). The api
  writes it only when `MS_PULLBACK_START` is set, for example in the env file of the api. The backup does not cover a
  journal at another path.

These rules apply to the backup:

- When a copy fails, the process ends with an error, and `--restart on-failure` starts it again. This also happens when
  the backup starts before the api has created the database.
- When old copies cannot be deleted, the new copy stays and the process goes on. The log of the backup then holds a line
  that starts with `error:`. Correct the cause, or delete old copies by hand, because the volume fills.
- Give the api and the backup the same `TZ`. The name of a folder is a local time, and the api calculates the age from
  it.
- The health answer shows the age of the newest copy in `backup.ageSeconds`. The value is null while there is no copy.
- A copy holds the provider keys and the key of the authenticator as plain text.
- A backup that is killed leaves a folder without the file `.ms-backup`. A restore refuses this folder, and nothing
  removes it. Remove it by hand.
- Volumes on the same disk are lost together. Copy the backups to another place as well.

## Restore

A restore replaces the database with one copy. It also replaces the notes and the journal when the copy holds them.
Otherwise it leaves them unchanged. It does not ask before it does this.

```sh
docker run --rm --network none -v ms-backup:/backup:ro --entrypoint ls market-signals:local /backup
docker stop ms-api
docker run --rm --network none -v ms-db:/app/platform/.dev -v ms-backup:/backup market-signals:local \
  restore /backup/<folder>
docker start ms-api
docker restart ms-worker ms-console
```

- When the backup is from before the last setup of the authenticator or the last run of the command `recovery-code`,
  [create a recovery code](#create-a-recovery-code) after the restore and before `docker start ms-api`.
- The restore refuses while an api runs, while the backup makes a copy or while another restore runs. It also refuses a
  folder without the file `.ms-backup`. A refused restore does not change the database.
- The restore needs write access to the volume of the backups, because SQLite creates temporary files beside the copy
  while it checks it.
- The restore is complete when it prints `restored.` and ends without an error.
- When a restore is killed or fails in the middle, the api and the backup refuse to start on this database. Run the
  restore again with the same folder until it prints `restored.`. Only then restore another folder, because a restore
  leaves a file unchanged when its folder does not hold it.
- The replaced files stay on the volume of the database in `/app/platform/.dev/.pre-restore-<time>.<letters>/`. Each
  restore adds such a folder, and nothing removes them. Remove them by hand when you do not need them any more.
- After a power loss of the host during a restore, the database that the restore kept can be incomplete. Keep the backup
  folders until the api runs again.
- For a new copy from a backup, use the name of a new volume in place of `ms-db`.

## Run a copy in a cluster

[base/](base/copy.yaml) describes one copy: one pod with the api, the worker, the console, the backup and the heartbeat, one
volume for the database, one volume for the backups and one service for the console.
[example/](example/kustomization.yaml) shows the values of a copy: the name space, the version of the image, the allowed
hosts and the time zone. Each copy has its own name space, so all other names stay equal. In the commands below,
`<space>` is this name space.

You need `kubectl`, `git`, a cluster with an amd64 node and block storage for the two volumes. To move a live copy from a Mac
to a cluster, follow [Move the live copy to a cluster](move.md).

### Create the outside check

The outside check is a service outside the cluster that expects a call each minute. It sends a message to your phone when
the calls stop, also when the whole cluster is offline. The container `heartbeat` makes these calls. It reads health each
minute and calls only when all of these are true:

- Health answers.
- The newest backup is at most 26 hours old.
- The list `degraded` holds nothing except `calendar_ends` and `model_cap_reached`.

Choose a service with these properties:

- It does not run in the same cluster.
- It gives each check its own secret `https` address, which counts a call with `GET`.
- It sends a push message to the phone when no call arrives for about 10 minutes, and another one when the calls come back.
- It has a button that pauses a check.
- A paused check ignores calls until you press "Resume". At some services the next call ends the pause, and only an option
  prevents this. Switch this option on. Without it, a planned stop can cause a false message.

Create one check for each copy. When the service has one value, set the limit to 10 minutes. When it has a period and a grace
time, set the period to 1 minute and the grace time to 10 minutes. The message then comes about 11 minutes after the last
call. Everyone who knows the address of the check can fake a call, so keep it like a password. It becomes the value of
`MS_HEARTBEAT_URL` in the secret of the copy.

Test the check when the copy is ready. A new copy makes its first call after its first backup.

1. Look at the check. Expected: a new call each minute. Otherwise read the log. It names the reason for each missing call and
   never holds the address. When the command prints nothing, the calls go to another address than the one of this
   check.

   ```sh
   kubectl -n <space> logs deployment/market-signals -c heartbeat --since=2m
   ```

2. Press "Pause" and wait 2 minutes. Expected: the check is still paused. Otherwise a call ends the pause at this service, so
   look for the option. Then press "Resume" when the check is still paused.
3. Stop the copy for 15 minutes. Expected: one message, about 10 to 11 minutes after the last call. Otherwise correct the
   time values or the push message of the check.

   ```sh
   kubectl -n <space> scale deployment/market-signals --replicas=0
   ```

4. Start the copy. Expected: one message that the calls are back.

   ```sh
   kubectl -n <space> scale deployment/market-signals --replicas=1
   ```

Press "Pause" before you stop a copy for more than 10 minutes, for example for a restore. Look again after the stop, and
press it again when a last call ended the pause. Press "Resume" after the start.

The heartbeat does not see these faults:

- Pushover refuses the alerts. Look at the newest [alert delivery](../README.md#alert-delivery) once a week.
- The journal of the forward test is damaged.
- The Alpaca test account has a stop.
- The console or the entry from outside is down.
- Only `calendar_ends` or `model_cap_reached` is in `degraded`. The health answer shows them, and no message comes.

Each other condition stops the calls while it lasts. A second fault in this time brings no second message. For example,
`filter_failing` can last up to 24 hours after the last failed answer of the alert filter.

For a copy with Docker, the heartbeat is optional. Put the line with `MS_HEARTBEAT_URL` in its own env file. Restart this
container together with the worker and the console, because it also uses the network of the api container.

```sh
docker run -d --name ms-heartbeat --network container:ms-api --env-file <heartbeat file> market-signals:local heartbeat
```

### Create a copy

1. Create a folder outside this repository. Copy `example/kustomization.yaml` and `restore.yaml` into it.
2. Set the values in `kustomization.yaml`. Replace `../base` with
   `https://github.com/mfittko/market-signals//platform/deploy/base?ref=<commit>`. Use the same full commit for `ref` and
   for `newTag`, so that the files fit the image.
3. Look at the storage classes with `kubectl get storageclass`. When the default class is a network file system, or
   when there is no default, add the name of a block storage class to `kustomization.yaml`. You cannot change the class
   of a volume later.

   ```yaml
   patches:
     - target: {kind: PersistentVolumeClaim}
       patch: |-
         - {op: add, path: /spec/storageClassName, value: <class>}
   ```

4. Put `MS_LOGIN`, `MS_WORKER_TOKEN`, `MS_INGEST_TOKEN`, `MS_OPERATOR_TOKEN` and `MS_HEARTBEAT_URL` in an env file with the
   mode 600, one `<name>=<value>` in each line and without quotes. See [Login](../README.md#login) for the rules of the name
   and the password. Create a token with `openssl rand -hex 32`. `MS_HEARTBEAT_URL` is the address of the
   [outside check](#create-the-outside-check).
5. Create the name space, the secret and the copy. The last command ends when the copy is ready.

   ```sh
   kubectl create namespace <space>
   kubectl -n <space> create secret generic market-signals --from-env-file=<env file>
   kubectl apply -k <folder>
   kubectl -n <space> rollout status deployment/market-signals
   ```

- A container does not start while its key is missing in the secret. An empty `MS_LOGIN` stops the api.
  With an empty or invalid `MS_HEARTBEAT_URL`, only the heartbeat stops, but the copy does not get ready.
- The backup can restart a few times until the api has created the database.
- A change of the hosts or the time zone in `kustomization.yaml` restarts the copy at the next `kubectl apply -k`. A
  change of the secret needs `kubectl -n <space> rollout restart deployment/market-signals`.
- The api and the backup read the time zone from the same place, because the age of a backup depends on it.
- The copy records the forward test only when `kustomization.yaml` sets `MS_PULLBACK_START`. The log of the api then says
  `pullback journal on`. See [Back up](#back-up) for the file.

### Open a copy

```sh
kubectl -n <space> port-forward service/market-signals 3100:3000
```

In a new copy, first [create a recovery code](#create-a-recovery-code) for the setup of the authenticator. Open
`http://127.0.0.1:3100` and log in. [Start a new copy](../README.md#start-a-new-copy) lists what to set next. Bots and
Pushover messages stay off until you switch them on. The alert filter makes paid calls for the watched pairs as soon as a
model provider is set. The port forward ends with the pod, so start it again after an update.

This repository has no ingress file. An ingress must provide:

- HTTPS and an own host name for each copy, which is also in `MS_ALLOWED_ORIGINS`. It must redirect HTTP to HTTPS and
  pass this host name on in the `Host` header.
- request bodies of 26 MiB and answers that take 180 seconds
- an event stream without buffering
- a limit for the number of requests. The api limits wrong codes, but it does not limit wrong passwords.

### Update a copy

A copy from before the heartbeat needs the key `MS_HEARTBEAT_URL` in its secret before its update. Without it, the container
`heartbeat` does not start and the copy does not get ready. [Create the outside check](#create-the-outside-check) and add the
key to the env file of the secret. This file must hold all keys, because the command replaces the secret:

```sh
kubectl -n <space> create secret generic market-signals --from-env-file=<env file> --dry-run=client -o yaml |
  kubectl -n <space> replace -f -
```

Then update the copy:

1. Make a backup directly before the update, and write down the folder that it prints. A way back can need it.

   ```sh
   kubectl -n <space> exec deployment/market-signals -c backup -- /app/platform/scripts/backup.sh /backup
   ```

2. Set the new commit for `ref` and `newTag` in `kustomization.yaml`, and in the image of `restore.yaml`.
3. Apply the files. The old pod stops before the new one starts, so the copy is offline for a short time.

   ```sh
   kubectl apply -k <folder>
   kubectl -n <space> rollout status deployment/market-signals
   ```

4. When the old version did not ask for a code at the login, [create a recovery code](#create-a-recovery-code) and set up
   the authenticator.

### Go back to an older version

When the older version does not ask for a code at the login, close the entry to the console first, for example the ingress.
That version opens with the name and the password alone, also when an authenticator is set up.

When the older version has no container `heartbeat`, pause the outside check after the change, because no call arrives.

An older api starts on the database of a newer one and logs a warning, but it does not know the newer tables and columns.
List the migrations between the two versions in a clone of this repository:

```sh
git log --oneline <old commit>..<new commit> -- platform/migrations/sqlite
```

- When the list is empty, set the old commit for `ref` and `newTag` and run `kubectl apply -k <folder>`.
- When the list has an entry, the way back is a restore of the backup that you made directly before the update. Follow
  [Restore a copy in a cluster](#restore-a-copy-in-a-cluster) with this folder. In its last step, set the old commit
  first. The copy loses every change since that backup.

Do not use `kubectl rollout undo`. It starts the older api without the restore.

### Restore a copy in a cluster

The rules of [Restore](#restore) apply here as well.

1. Choose the folder of the backup. Set it, and the version of the image, in `restore.yaml`.

   ```sh
   kubectl -n <space> exec deployment/market-signals -c api -- ls /backup
   ```

   When the api does not run, first do step 2. Then replace the line `args` in `restore.yaml` with
   `command: [ls, /backup]` for one run of steps 3 and 4.
2. Stop the copy and wait until its pod is gone. The last command must list no pod of the copy.

   ```sh
   kubectl -n <space> scale deployment/market-signals --replicas=0
   kubectl -n <space> wait --for=delete pod -l app=market-signals --timeout=120s
   kubectl -n <space> get pods
   ```

   Do not skip the wait. The restore refuses while an api runs, but it sees this through a file lock, which works only
   between processes on the same node. An api on another node could still write to the database that the restore
   replaces. When the wait ends with a timeout, find out why the pod still exists. Remove a pod with `--force` only when
   its node is switched off, because the command does not stop the processes.
3. Run the restore and read its result.

   ```sh
   kubectl -n <space> create -f <folder>/restore.yaml
   kubectl -n <space> wait --for=jsonpath='{.status.phase}'=Succeeded pod/market-signals-restore --timeout=300s
   kubectl -n <space> logs market-signals-restore
   ```

   The restore is complete when the wait succeeds and the log ends with `restored.`. Otherwise look at the state with
   `kubectl -n <space> get pod market-signals-restore`. Let a running restore end. After an error, follow the message, do
   step 4 and run this step again.
4. Remove the pod of the restore.

   ```sh
   kubectl -n <space> delete pod market-signals-restore
   ```

5. Skip this step when you go back to a version that does not ask for a code at the login. That version opens with the
   name and the password alone, so keep the entry to the console closed.

   When the backup is from before the last setup of the authenticator or the last run of the command `recovery-code`,
   create a recovery code now, before the api starts. The [reason](#create-a-recovery-code) is that the old phone, its
   cookies and the old recovery code would work again. Replace the line `args` in `restore.yaml` with
   `command: [sleep, "900"]` for one run of these commands. Do not write the command for the recovery code into this file,
   because the log of the pod would then hold the code.

   ```sh
   kubectl -n <space> create -f <folder>/restore.yaml
   kubectl -n <space> wait --for=condition=Ready pod/market-signals-restore --timeout=300s
   kubectl -n <space> exec market-signals-restore -- /app/platform/deploy/entry.sh recovery-code <name>
   kubectl -n <space> delete pod market-signals-restore
   ```

   The expected result is one line with 16 characters and one line with the login name, which must be the name in
   `MS_LOGIN`. A database of an older version has no place for the code, and the command says so. Then do step 6 first and
   run the command in the container `api`. A version that asks for a code refuses every login until then.
6. Start the copy. This command sets the number of pods back to one. To go back to an older version, set the old commit
   for `ref` and `newTag` first.

   ```sh
   kubectl apply -k <folder>
   kubectl -n <space> rollout status deployment/market-signals
   ```

The pod of the restore runs in UTC, so the time in the name `.pre-restore-<time>.<letters>` is in UTC.

### Copy the backups to another place

```sh
(umask 077 && kubectl -n <space> exec deployment/market-signals -c backup -- sh -c 'cd /backup && tar cf - 2*' >backups.tar)
```

This brings them back to a copy, also to a new one:

```sh
kubectl -n <space> exec -i deployment/market-signals -c backup -- tar xf - -C /backup <backups.tar
```

The next backup removes the copies that are older than seven days, and each start of the pod makes a backup. Restore such
a copy directly after this step, and keep `backups.tar`.

### Remove a copy

This removes the secret and the claims of the two volumes. With the reclaim policy `Delete`, it also removes the database
and the backups. Copy the backups to another place first when you still need them.

```sh
kubectl get pv
kubectl delete namespace <space>
```

The first command shows the reclaim policy of each volume. With the policy `Retain`, both volumes stay, and they hold the
provider keys as plain text. Remove each one with `kubectl delete pv <volume>`, and then remove its disk in the storage
system.

### Known limits

- The volume of the database must be block storage for one node. SQLite in WAL mode does not work on a network file system.
- After the loss of a node, the copy waits until the cluster frees the volume. This can need a manual step.
- An update stops the copy for a short time. When the new api does not start, the copy stays offline.
- A backup volume on the same disk does not survive the loss of the disk.
- The backups hold the provider keys and the key of the authenticator as plain text for seven days.
- Each start of the pod makes one more backup, which also stays for seven days. Set the sizes of the volumes in
  `kustomization.yaml` with a patch when 5 GiB for the database or 20 GiB for the backups do not fit. Do this before you
  create the copy. Later, a volume can only grow, and only when its storage class has `allowVolumeExpansion: true`.
- While the backup keeps failing, for example on a full volume, the pod is not ready. The console stays online, but
  `rollout status` does not end or ends with an error. Read the reason with
  `kubectl -n <space> logs deployment/market-signals -c backup`.
- Other pods of the cluster can reach the api at the address of the pod. The api asks them for the login, or for the
  token on the routes of the engine events and the operator. It refuses them each route of the worker.
- The pod has no limits for memory and CPU.
- The message about a failed backup comes only when the newest copy is older than 26 hours. The list in
  [Create the outside check](#create-the-outside-check) names the faults that bring no message.
