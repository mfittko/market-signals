# Run a copy in containers

One image holds the api, the worker and the console. The container argument selects the process: `api`, `worker` or
`console`. The image is not published, so you build it. A copy has no backup yet.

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

The three containers must share one loopback address, as in a pod. The worker gets the model key only over loopback, and
the console calls the api at `127.0.0.1:8080`. The other two containers therefore use the network of the api container,
and the api container publishes the port of the console.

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
docker run -d --name ms-api -p 127.0.0.1:3100:3000 --env-file <file> -v ms-db:/app/platform/.dev market-signals:local api
docker run -d --name ms-worker --network container:ms-api --env-file <worker file> market-signals:local worker
docker run -d --name ms-console --network container:ms-api market-signals:local console
```

Open `http://127.0.0.1:3100` and log in. [Start a new copy](../README.md#start-a-new-copy) lists what to set next.

- `MS_LOGIN` is required. Without it the api ends with an error, because it listens on every address of the container.
- `MS_ALLOWED_ORIGINS` is the host and port in the address bar of the browser. With another value the api refuses the
  login.
- Without `TZ`, alert times are in UTC.
- The processes run as the user 1000, who must be able to write to the volume of the database.
- One api runs per volume. A second one refuses to start and names the holder. Stop the first one, then start it again.
- The console logs `fatal: ambiguous argument 'HEAD'` once at its start, because the image holds no commit. This has no
  effect. The console got its commit in the build.
- The other two containers use the network of the api container. After a restart of the api container, restart them as
  well: `docker restart ms-worker ms-console`. When you create the api container again, create them again as well.
