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

## Docker

The `EHO_Center/` Dockerfile excludes `.env`, databases, and local binaries from its build context. Build the image from the repository root:

```powershell
docker build -f .\EHO_Center\Dockerfile -t eho-center .\EHO_Center
```

Pass runtime secrets through environment variables or a secrets mechanism supported by the deployment platform. Do not bake them into the image.

The embedded frontend vendors Marked 18.2.0 and DOMPurify 3.4.17 under each copy's `static/vendor/`; their license texts are included beside the assets. Markdown preview output is sanitized before insertion into the document.
### Модель доступа

У каждого пользователя свои отложенные рассылки: чтение и удаление ограничены `user_id` владельца. История сообщений и список чатов хранятся в общей базе и доступны всем аутентифицированным пользователям приложения.
