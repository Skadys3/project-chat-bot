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

The database is stored at `DB_PATH` (default `db/eho.db`). Git ignores `db/` and `*.db`. Stop the application before copying the database to a protected backup location. Store the SQLCipher password separately in a secrets manager; an encrypted database backup cannot be restored without it.

### Schema migrations, WAL, and pooling

- Schema changes live in `migrations/*.sql` and are embedded into the binary. On startup each file is applied in its own transaction and recorded in `schema_migrations(version, applied_at)`; already applied files are skipped. `0001_init.sql` is the baseline, `0002_alter_legacy_columns.sql` adds `scheduled_messages.user_id` (and other legacy columns) through `ALTER TABLE`, and later files add indexes, backfills, and the relaxed `chats.id` check.
- The connection uses `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, and `foreign_keys=ON`. The pool stays at one connection on purpose: SQLCipher plus the scheduler and broadcast queue rely on a single writer to avoid lock contention. This is documented in `database.Open`; raise it to 2–4 only after load testing read concurrency.
- WAL creates `*.db-wal` and `*.db-shm` files next to the database; both are git-ignored. Back up the encrypted database together with these files, or checkpoint before copying.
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

- GitHub Actions (`.github/workflows/ci.yml`) runs `gofmt`, `go vet`, `go build`, `go test -race`, and `golangci-lint` for both `EHO_Center/` and `DAN 2/`, builds the Docker image, and checks the frontend with `node --check` and `scripts/check-static.mjs`. The frontend check verifies that `escapeHtml` neutralises `<img src=x onerror=alert(1)>` and that `innerHTML` templates escape interpolated data.

## Docker

The `EHO_Center/` Dockerfile excludes `.env`, databases, and local binaries from its build context. Build the image from the repository root:

```powershell
docker build -f .\EHO_Center\Dockerfile -t eho-center .\EHO_Center
```

Pass runtime secrets through environment variables or a secrets mechanism supported by the deployment platform. Do not bake them into the image.

The embedded frontend vendors Marked 18.2.0 and DOMPurify 3.4.17 under each copy's `static/vendor/`; their license texts are included beside the assets. Markdown preview output is sanitized before insertion into the document.
### Модель доступа

У каждого пользователя свои отложенные рассылки: чтение и удаление ограничены `user_id` владельца. История сообщений и список чатов хранятся в общей базе и доступны всем аутентифицированным пользователям приложения.
