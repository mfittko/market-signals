# One image for the api, the worker, the console, the backup and the heartbeat. The container argument selects the process,
# see entry.sh.
# Build from a normal clone, because the build restores the committed files from the .git folder:
#   docker build -f platform/deploy/Dockerfile -t <image> .

FROM golang:1.26.3-trixie AS source
WORKDIR /src
COPY .git .git
# /app gets the committed files that the processes and backup.sh read at run time, and the license of the price list in the api
RUN git reset --hard && mkdir /app && cp -r --parents config skills \
  docs/research/experiments/pullback/spec.json platform/go.mod platform/scripts platform/deploy/entry.sh \
  platform/deploy/heartbeat.mjs platform/internal/spend/LICENSE.litellm /app/

FROM source AS go
WORKDIR /src/platform
# -buildvcs=true fails the build instead of leaving out the commit that health reports
RUN CGO_ENABLED=0 go build -buildvcs=true -o /out/ ./cmd/api ./cmd/worker

FROM node:26.15.1-trixie AS console
RUN npm install -g pnpm@10.34.10
COPY --from=source /src /src
WORKDIR /src/platform/web
ENV CI=true
RUN pnpm install --frozen-lockfile && pnpm build && pnpm prune --prod && rm -rf .next/cache

FROM node:26.15.1-trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata sqlite3 lsof git \
  && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=source /app ./
COPY --from=go /out/ bin/
COPY --from=console /src/platform/web/package.json /src/platform/web/next.config.ts platform/web/
COPY --from=console /src/platform/web/node_modules platform/web/node_modules
COPY --from=console /src/platform/web/.next platform/web/.next
# backup.sh finds its root through git, so /app is a repository without a commit. The user of the processes does not
# own it, so git needs the exception. That user owns only the folders of the database and of the backups.
# The link puts the notes and the journal on the volume of the database; entry.sh creates its target.
RUN git init -q && git config --system safe.directory /app && install -d -o 1000 -g 1000 platform/.dev /backup \
  && ln -s platform/.dev/data data
# the backup writes to this folder, and the api reads the age of the newest copy from it
ENV MS_BACKUP_DIR=/backup
# the api keeps the journal of the forward test here, but only when MS_PULLBACK_START is set as well
ENV MS_PULLBACK_JOURNAL=/app/platform/.dev/data/pb1.jsonl
USER 1000:1000
ENTRYPOINT ["/app/platform/deploy/entry.sh"]
