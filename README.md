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
