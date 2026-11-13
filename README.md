# EHO Center

A local application for bulk messaging in MAX. The repository currently contains two divergent copies: `EHO_Center/` has the newer frontend, while `DAN 2/` has newer server code. They remain separate Go modules until the consolidation phase, so run commands from the chosen directory.

## Requirements

- Go version declared in `go.mod` (currently `1.27`).
- Docker for container builds.

## Build and run

From the repository root, select a copy and build it:

```powershell
Set-Location '.\DAN 2'
go build ./...
```

Use `EHO_Center` instead for the frontend copy. Both copies read `DB_PATH` and require `DB_PASSWORD`; the default database path is `db/eho.db`. They can read these values from a local `.env` file or from the process environment. Copy `.env.example` to `.env` and replace placeholders before running locally. Never run with live or previously used bot tokens before the owner rotates them.

## Environment variables

The root `.env.example` contains placeholders. Both copies require `MAX_BOT_TOKEN` and `DB_PASSWORD`; the other settings have validated defaults. `ADMIN_USERNAME` defaults to `admin`. If `ADMIN_PASSWORD` is unset or left as `CHANGE_ME`, startup creates a random password in the ignored local file `.admin-bootstrap-password` and requires changing it before using other APIs. Read that file locally and delete it after changing the password. Do not commit or share `.env` files.

## Broadcast queue and reliability

Both copies use the same delivery pipeline:

- `POST /api/send-message` stores the broadcast and its per-chat targets in the encrypted database and returns `{ "success": true, "id": <broadcast id>, "count": <chats> }` immediately. Messages are then sent by a background worker pool sized by `SEND_CONCURRENCY`.
- `POST /api/schedule-message` validates the local date/time, stores it in UTC (`RFC3339`), and queues the broadcast when the scheduler claims it. The scheduler runs every `SCHEDULER_INTERVAL`, recovers jobs stuck in `sending`/`running`, and never sends messages itself.
- `POST /api/broadcast/cancel` stops an active broadcast, `POST /api/broadcast/retry` re-queues only targets that failed, and `POST /api/broadcast/status` returns the broadcast with its per-chat results. All three accept `{ "id": <broadcast id> }` and enforce ownership.
- Progress is pushed over `/api/events` (SSE) with `id`, `current`, `total`, `failed`, and `status`; the frontend shows «Отменить» and «Повторить ошибки» buttons for the active broadcast.
- MAX API calls go through one `internal/maxapi` client with request timeouts, retries with exponential backoff and jitter for `429/500/502/503/504`, `Retry-After` support, and `context.Context` cancellation.
- Uploads are streamed to a temporary file, hashed with SHA-256, deduplicated through `temp_storage.hash`, checked against per-type limits and content sniffing, then streamed to MAX. Stale temporary uploads expire after 7 days; upload responses include the `hash`, which clients send back in `hashes` when creating a broadcast.

The HTTP server uses read-header, read, write, and idle timeouts and shuts down gracefully on `SIGINT`/`SIGTERM`: the listener closes first, then the broadcast queue and database. Scheduled times are stored in UTC and rendered in the browser's local time.

## Database and backups

The database is stored at `DB_PATH` (default `db/eho.db`). Git ignores `db/` and `*.db`. Use `scripts/backup.sh` (see [Backups](#backups)) to take a consistent encrypted snapshot, including while the service is running; do not copy a live database file directly. Store the SQLCipher password separately in a secrets manager; an encrypted database backup cannot be restored without it.

### Schema migrations, WAL, and pooling

- Schema changes live in `migrations/*.sql` and are embedded into the binary. On startup each file is applied in its own transaction and recorded in `schema_migrations(version, applied_at)`; already applied files are skipped. `0001_init.sql` is the baseline, `0002_alter_legacy_columns.sql` adds `scheduled_messages.user_id` (and other legacy columns) through `ALTER TABLE`, and later files add indexes, backfills, and the relaxed `chats.id` check.
- The connection uses `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, and `foreign_keys=ON`. The pool stays at one connection on purpose: SQLCipher plus the scheduler and broadcast queue rely on a single writer to avoid lock contention. This is documented in `database.Open`; raise it to 2–4 only after load testing read concurrency.
- WAL creates `*.db-wal` and `*.db-shm` files next to the database; both are git-ignored. `scripts/backup.sh` uses `VACUUM INTO`, which captures committed WAL pages in a single consistent file, so a separate WAL copy is not needed for snapshots created by the script.
- `chats.id` is validated in Go by `database.NormalizeChatID`: 1–64 characters, no spaces or control characters. The database `CHECK` only enforces the same length range.

### Pagination, import, and export

- `GET /db/get_messages?limit=&offset=&date_from=&date_to=` returns `{ messages, total, limit, offset }`; dates use `YYYY-MM-DD`. `limit` defaults to 50 (max 500). The frontend loads 50 at a time and appends pages with «Показать ещё».
- `GET /db/get_search?limit=&offset=` (also accepts the legacy `POST` filters) returns `{ chats, total, limit, offset }` and defaults to 1000 rows (max 5000), so the select-all UI keeps working.
- Excel import validates the whole sheet before writing: row numbers and messages are returned in `errors`, duplicate IDs inside the file are detected, and row contents are never logged. Writes use an upsert inside one transaction and report `added` and `updated` counts.
- Excel export requires `table=chats` or `table=messages`; any other value returns HTTP 400. The messages sheet contains `unic_id`, text, date, and a compact attachment list.

## Tests and CI

- Unit and integration tests use `testify`. Database-backed suites (`auth`, `database_module`, `handlers`, `internal/queue`) create an encrypted SQLCipher database in `t.TempDir()` and require `CGO_ENABLED=1` plus a C compiler; they never touch `DB_PATH` or existing `.db` files. Pure suites and the MAX API client tests also run with `CGO_ENABLED=0`.
- `internal/maxapi` and `internal/queue` tests run against `httptest.Server` and cover success, `429` retry, `500` failure, timeout, partial failure, retry, cancellation, and stuck-job recovery.
- Run the same checks locally as CI:

  ```powershell
  gofmt -l .          # must print nothing
  go vet ./...
  go build ./...
  go test ./...
  go test -race ./...
  golangci-lint run
  node scripts/check-static.mjs EHO_Center/static/script.js "DAN 2/static/script.js"
  ```

- GitHub Actions (`.github/workflows/ci.yml`) runs `gofmt`, `go vet`, `go build`, `go test -race`, and `golangci-lint` for both `EHO_Center/` and `DAN 2/`, builds both Docker images, starts a container and polls `/healthz`, and checks the frontend with `node --check` and `scripts/check-static.mjs`. The frontend check verifies that `escapeHtml` neutralises `<img src=x onerror=alert(1)>` and that `innerHTML` templates escape interpolated data.

## Health checks

Both endpoints are unauthenticated and return JSON, so they can be used by Docker, systemd, and load balancers:

- `GET /healthz` — liveness. Pings the SQLCipher database and returns `{ "status": "ok", "version": "<build version>", "database": "ok" }` with HTTP 200, or HTTP 503 when the database is unavailable.
- `GET /readyz` — readiness. Performs the same database check and also reports the `ready` flag, which is set after the scheduler and broadcast queue start and cleared during shutdown.

The container image has a `HEALTHCHECK` that calls `/healthz`. Set an application version at build time with `--build-arg VERSION=...` or `-ldflags "-X main.version=..."`.

## Deployment

### Docker Compose

The Compose file builds `EHO_Center/`, keeps the published port on loopback, and mounts `./db` as `/app/db`.

```bash
cp .env.example .env
# Edit .env: set MAX_BOT_TOKEN, DB_PASSWORD, ADMIN_USERNAME, and COOKIE_SECURE.
sudo install -d -m 0700 -o 10001 -g 10001 db
docker compose up -d --build
docker compose ps
curl -fsS http://127.0.0.1:3000/healthz
```

The image runs as the unprivileged user `app` (UID/GID 10001), contains only the statically linked binary, and embeds the frontend and ministry certificates. `.env`, databases, uploads, and local binaries are excluded by `.dockerignore`; secrets must be supplied at runtime through `env_file`, an orchestrator secret, or environment variables.

The host port is bound to `127.0.0.1` on purpose. To expose the service to a network, put it behind a TLS reverse proxy and set `COOKIE_SECURE=true`; do not publish the plain HTTP port on a public interface. To use the other copy, change the Compose build context to `./DAN 2`.

```bash
docker compose logs -f
docker compose down
```

### systemd

The example unit is `deploy/eho-center.service`; it runs the binary as `eho-center`, uses `/var/lib/eho-center` as the working directory, and reads secrets from `/etc/eho-center/eho-center.env`.

```bash
sudo useradd --system --home-dir /var/lib/eho-center --shell /usr/sbin/nologin eho-center
sudo install -d -m 0700 -o eho-center -g eho-center /var/lib/eho-center /etc/eho-center /opt/eho-center
go build -trimpath -o eho-center .
sudo install -m 0755 eho-center /opt/eho-center/eho-center
sudo install -m 0600 -o root -g root .env /etc/eho-center/eho-center.env
# In the env file set DB_PATH=/var/lib/eho-center/db/eho.db.
sudo install -m 0644 deploy/eho-center.service /etc/systemd/system/eho-center.service
sudo systemctl daemon-reload
sudo systemctl enable --now eho-center
sudo systemctl status eho-center
curl -fsS http://127.0.0.1:3000/healthz
```

The unit enables `ProtectSystem=strict`, `ProtectHome`, `NoNewPrivileges`, a private `/tmp`, and a state directory writable only by the service user. Browser auto-open and desktop shortcut creation are **off by default**; use `-open-browser` and `-install-shortcuts` only for interactive desktop use.

### Manual start and stop

Build the binary first, then use the scripts in the module directory:

```bash
go build -trimpath -o eho-center .
./start.sh
./stop.sh
```

`start.sh` checks that the binary exists and is executable, refuses to start a second copy, stores the child PID in `eho-center.pid`, and forwards `SIGTERM` for graceful shutdown. `stop.sh` reads the PID file, verifies the process command, and waits up to 30 seconds. Override paths with `EHO_BINARY` and `EHO_PIDFILE` when needed.

## Backups

`scripts/backup.sh` creates an encrypted snapshot of a live SQLCipher database. It uses `VACUUM INTO`, so committed WAL pages are included and the service can keep running. The script then verifies the snapshot with `PRAGMA integrity_check`, checks that `users`, `chats`, `broadcasts`, and `schema_migrations` exist, and compares user and migration counts with the source database. A backup is moved into place only after all checks pass.

The `sqlcipher` command-line client must be installed on the machine that runs the backup:

```bash
# Debian/Ubuntu
sudo apt-get install sqlcipher
# Alpine
sudo apk add sqlcipher
```

Usage:

```bash
# Uses .env and DB_PATH from the repository; writes to backups/.
scripts/backup.sh

# Verify an existing backup without touching the source database.
scripts/backup.sh --verify backups/eho-20260101T030405Z.db
```

`BACKUP_DIR` changes the destination, `BACKUP_RETENTION_DAYS` defaults to 14 days (set `0` to disable pruning), and `ENV_FILE`/`APP_DIR` help when the database is outside the default layout. Keep `DB_PASSWORD` in a secrets manager: an encrypted backup cannot be restored without the same key.

To restore, stop the service, replace the database file with a verified backup, fix ownership, and start the service:

```bash
sudo systemctl stop eho-center
sudo cp backups/eho-20260101T030405Z.db /var/lib/eho-center/db/eho.db
sudo chown eho-center:eho-center /var/lib/eho-center/db/eho.db
sudo systemctl start eho-center
curl -fsS http://127.0.0.1:3000/readyz
```

For Docker, run `docker compose stop`, replace `./db/eho.db`, set ownership to `10001:10001`, and run `docker compose start`. Never copy a live database file while the service is writing; use the script's `VACUUM INTO` snapshot instead.

## Roles and access model

The first account is created at startup. If `ADMIN_PASSWORD` is unset or `CHANGE_ME`, a random password is written to the ignored local `.admin-bootstrap-password` file and the account is marked `must_change_password`; every authenticated API except `/api/change-password` and `/api/logout` is blocked until the password is changed. Change the password immediately, then delete the bootstrap file. Do not set a shared or default `admin/admin` password.

Each user owns their scheduled broadcasts and can read or delete only their own jobs (`user_id` is checked in the database layer). Chat lists and message history are shared with all authenticated users. Login attempts are rate-limited per IP and username and return HTTP 429 with `Retry-After`. Session cookies are `HttpOnly`, `SameSite=Lax`, and `Secure` when `COOKIE_SECURE=true`. State-changing requests require a CSRF token, and responses carry a restrictive Content Security Policy.

The embedded frontend vendors Marked 18.2.0 and DOMPurify 3.4.17 under each copy's `static/vendor/`; their license texts are included beside the assets. Markdown preview output is sanitized before insertion into the document, and rendered user data is escaped before `innerHTML` assignment.
