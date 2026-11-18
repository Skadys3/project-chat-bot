#!/usr/bin/env bash
# Creates and verifies an encrypted SQLCipher backup of the application database.
#
# The sqlcipher command-line client must be installed for host backups (for
# example: Debian/Ubuntu `sudo apt-get install sqlcipher`,
# Alpine `sudo apk add sqlcipher`). Docker backups use the application image
# and do not need sqlcipher on the host.
#
# Usage:
#   scripts/backup.sh
#   scripts/backup.sh --verify backups/eho-20260101T030405Z.db
#   scripts/backup.sh --print-config
#
# Environment (usually read from the repository root .env without executing it):
#   DB_PATH                 default db/eho.db
#   DB_PASSWORD             required
#   BACKUP_DIR              default <repo>/backups (host path, mounted at
#                           /backups in Docker via docker-compose.yml).
#                           Avoid /mnt/<letter> (drvfs): chmod does not protect
#                           files there; use ~/eho-backups inside WSL.
#   BACKUP_MODE             auto (default), host or docker
#   BACKUP_RETENTION_DAYS   default 14 (0 disables pruning)
#   APP_DIR                 directory used to resolve a relative DB_PATH
#   ENV_FILE                default <repo>/.env
#   BOOTSTRAP_PASSWORD_FILE optional override used by the application, not here
#
# Priority: variables already present in the environment win over values from
# .env; .env is never executed. When run from cron or systemd, remember that
# EnvironmentFile/cron may provide a different DB_PASSWORD or DB_PATH than
# .env, and environment values take precedence.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
ENV_FILE="${ENV_FILE:-$ROOT_DIR/.env}"
COMPOSE_SERVICE="eho-center"
BACKUP_CONTAINER_DIR="/backups"

# .env читается как данные, а не исполняется: значения с "$(...)",
# обратными кавычками и кавычками не ломают скрипт. Переменные окружения
# имеют приоритет над файлом.
# shellcheck source=lib/env.sh
. "$SCRIPT_DIR/lib/env.sh"

DB_PASSWORD="${DB_PASSWORD:-$(read_env_value DB_PASSWORD "$ENV_FILE")}"
DB_PATH="${DB_PATH:-$(read_env_value DB_PATH "$ENV_FILE")}"
BACKUP_DIR="${BACKUP_DIR:-$(read_env_value BACKUP_DIR "$ENV_FILE")}"
BACKUP_DIR="${BACKUP_DIR:-$ROOT_DIR/backups}"
BACKUP_MODE="${BACKUP_MODE:-$(read_env_value BACKUP_MODE "$ENV_FILE")}"
BACKUP_MODE="${BACKUP_MODE:-auto}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-$(read_env_value BACKUP_RETENTION_DAYS "$ENV_FILE")}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
APP_DIR="${APP_DIR:-$(read_env_value APP_DIR "$ENV_FILE")}"
APP_DIR="${APP_DIR:-$ROOT_DIR}"

usage() {
    cat <<'EOF'
Usage: scripts/backup.sh [--verify FILE] [--print-config]

Without arguments, creates a verified encrypted backup in BACKUP_DIR.
--verify FILE opens an existing backup, runs PRAGMA integrity_check, and
checks that the required tables are present.
--print-config prints the resolved mode, DB path and backup directory.

BACKUP_MODE: auto (default), host or docker. In auto mode the script uses
Docker when the compose service is running.
EOF
}

die() {
    echo "backup: $*" >&2
    exit 1
}

# auto выбирает Docker, только если compose-сервис уже запущен: иначе это
# обычная установка (systemd или локальный запуск) с файлом БД на хосте.
detect_mode() {
    local requested="${BACKUP_MODE:-auto}"
    case "$requested" in
        host|docker)
            printf '%s' "$requested"
            ;;
        auto)
            if command -v docker >/dev/null 2>&1 &&
                (cd "$ROOT_DIR" && docker compose ps --status running --services 2>/dev/null | grep -qx "$COMPOSE_SERVICE"); then
                printf 'docker'
            else
                printf 'host'
            fi
            ;;
        *)
            die "BACKUP_MODE must be auto, host or docker (got: $requested)"
            ;;
    esac
}

# /mnt/<буква> — диск Windows (drvfs): chmod не защищает файлы, а бэкап
# должен быть недоступен другим пользователям. Предупреждаем, но не падаем.
warn_if_windows_backup_dir() {
    case "$BACKUP_DIR" in
        /mnt/[A-Za-z]|/mnt/[A-Za-z]/*)
            echo "backup: ВНИМАНИЕ: BACKUP_DIR=$BACKUP_DIR на диске Windows (/mnt/...): права файлов бэкапа на этом диске не защищены; лучше хранить бэкапы в каталоге внутри WSL (~/eho-backups) и копировать на другой диск." >&2
            ;;
    esac
}

MODE="backup"
VERIFY_FILE=""
case "${1:-}" in
    --help|-h)
        usage
        exit 0
        ;;
    --verify)
        [[ -n "${2:-}" ]] || die "--verify requires a file path"
        MODE="verify"
        VERIFY_FILE="$2"
        ;;
    --print-config)
        MODE="config"
        ;;
    "")
        ;;
    *)
        usage >&2
        exit 2
        ;;
esac

BACKUP_MODE_RESOLVED="$(detect_mode)"
warn_if_windows_backup_dir

if [[ "$MODE" == "config" ]]; then
    echo "mode=$BACKUP_MODE_RESOLVED"
    echo "db=$DB_PATH"
    echo "backup_dir=$BACKUP_DIR"
    echo "env_file=$ENV_FILE"
    exit 0
fi

DB_PASSWORD="${DB_PASSWORD:-}"
DB_PATH="${DB_PATH:-db/eho.db}"

if [[ -z "$DB_PASSWORD" || "$DB_PASSWORD" == "CHANGE_ME" ]]; then
    die "DB_PASSWORD is required and must not be CHANGE_ME"
fi
[[ "$BACKUP_RETENTION_DAYS" =~ ^[0-9]+$ ]] || die "BACKUP_RETENTION_DAYS must be a non-negative integer"

# The application opens the database with PRAGMA key = "<passphrase>", so
# SQLCipher derives the encryption key from the passphrase with PBKDF2.
# Replicate that here (single quotes, escaped by doubling) instead of passing
# the password bytes as a raw key. The SQL travels on stdin so the passphrase
# never appears in a process listing.
[[ "$DB_PASSWORD" != *$'\n'* ]] || die "DB_PASSWORD must not contain a newline"
KEY_SQL="$(printf '%s' "$DB_PASSWORD" | sed "s/'/''/g")"

run_sql() {
    local db="$1"
    local sql="$2"
    printf '%s\n' \
        "PRAGMA key = '${KEY_SQL}';" \
        "PRAGMA busy_timeout = 5000;" \
        "$sql" | sqlcipher -batch -bail "$db"
}

count_rows() {
    local db="$1"
    local table="$2"
    run_sql "$db" "SELECT COUNT(*) FROM ${table};" | tail -n 1 | tr -d '[:space:]'
}

verify_db() {
    local db="$1"
    local integrity
    integrity="$(run_sql "$db" "PRAGMA integrity_check;" | tail -n 1 | tr -d '[:space:]')"
    [[ "$integrity" == "ok" ]] || die "integrity_check failed for $db: $integrity"

    local tables
    tables="$(run_sql "$db" \
        "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('users','chats','broadcasts','schema_migrations');" \
        | tail -n 1 | tr -d '[:space:]')"
    [[ "$tables" == "4" ]] || die "backup $db is missing required tables (found $tables/4)"
}

resolve_db_path() {
    local path="$1"
    if [[ "$path" = /* ]]; then
        printf '%s' "$path"
        return
    fi
    local candidate
    for candidate in "$ROOT_DIR/$path" "$ROOT_DIR/eho-center/$path" "$ROOT_DIR/eho-center-legacy/$path" "$APP_DIR/$path"; do
        if [[ -f "$candidate" ]]; then
            printf '%s' "$candidate"
            return
        fi
    done
    printf '%s' "$APP_DIR/$path"
}

if [[ "$MODE" == "verify" ]]; then
    if [[ "$VERIFY_FILE" != /* && -f "$ROOT_DIR/$VERIFY_FILE" ]]; then
        VERIFY_FILE="$ROOT_DIR/$VERIFY_FILE"
    fi
    [[ -f "$VERIFY_FILE" ]] || die "backup file not found: $VERIFY_FILE"
    if [[ "$BACKUP_MODE_RESOLVED" == "docker" ]]; then
        command -v docker >/dev/null 2>&1 || die "docker not found"
        container_file="$BACKUP_CONTAINER_DIR/$(basename -- "$VERIFY_FILE")"
        (cd "$ROOT_DIR" && BACKUP_DIR="$(dirname -- "$VERIFY_FILE")" docker compose run --rm -T \
            "$COMPOSE_SERVICE" -verify-backup "$container_file")
        echo "verified: $VERIFY_FILE"
        exit 0
    fi
    if ! command -v sqlcipher >/dev/null 2>&1; then
        die "sqlcipher CLI not found; install it or use BACKUP_MODE=docker"
    fi
    verify_db "$VERIFY_FILE"
    echo "verified: $VERIFY_FILE"
    exit 0
fi

if [[ "$BACKUP_MODE_RESOLVED" == "docker" ]]; then
    command -v docker >/dev/null 2>&1 || die "docker not found"
    [[ -d "$BACKUP_DIR" ]] || die "BACKUP_DIR does not exist: $BACKUP_DIR; create it with: sudo install -d -m 0700 -o 10001 -g 10001 '$BACKUP_DIR'"

    timestamp="$(date -u +%Y%m%dT%H%M%SZ)"
    target="$BACKUP_DIR/eho-$timestamp.db"
    tmp_host="$BACKUP_DIR/.eho-$timestamp.db.partial"
    tmp_container="$BACKUP_CONTAINER_DIR/.eho-$timestamp.db.partial"
    [[ ! -e "$target" ]] || die "backup already exists: $target"

    compose_run() {
        # BACKUP_DIR передаётся явно: compose подставляет его в bind-mount
        # /backups, и путь на хосте должен совпасть с каталогом скрипта.
        (cd "$ROOT_DIR" && BACKUP_DIR="$BACKUP_DIR" docker compose run --rm -T "$COMPOSE_SERVICE" "$@")
    }

    trap 'rm -f "$tmp_host"' EXIT INT TERM
    # VACUUM INTO выполняется внутри контейнера приложением: sqlcipher CLI в
    # образе нет, а снимок должен включать зафиксированные страницы WAL.
    compose_run -vacuum-into "$tmp_container" >/dev/null
    compose_run -verify-backup "$tmp_container"
    mv "$tmp_host" "$target"
    trap - EXIT INT TERM

    if ((BACKUP_RETENTION_DAYS > 0)); then
        find "$BACKUP_DIR" -maxdepth 1 -type f -name 'eho-*.db' \
            -mtime +"$BACKUP_RETENTION_DAYS" -exec rm -f {} + 2>/dev/null ||
            echo "backup: retention skipped, cannot delete old files in $BACKUP_DIR" >&2
    fi

    echo "created: $target"
    echo "verified: integrity_check=ok, required tables present (in container)"
    exit 0
fi

if ! command -v sqlcipher >/dev/null 2>&1; then
    die "sqlcipher CLI not found; install it before running host backups"
fi

DB_PATH="$(resolve_db_path "$DB_PATH")"
[[ -f "$DB_PATH" ]] || die "database not found: $DB_PATH"

umask 077
mkdir -p "$BACKUP_DIR"
chmod 700 "$BACKUP_DIR"

timestamp="$(date -u +%Y%m%dT%H%M%SZ)"
target="$BACKUP_DIR/eho-$timestamp.db"
tmp="$BACKUP_DIR/.eho-$timestamp.db.partial"
[[ ! -e "$target" ]] || die "backup already exists: $target"

cleanup() {
    rm -f "$tmp"
}
trap cleanup EXIT INT TERM

# VACUUM INTO takes a consistent snapshot including committed WAL pages and
# writes it with the same SQLCipher key.
escaped_tmp="$(printf '%s' "$tmp" | sed "s/'/''/g")"
run_sql "$DB_PATH" "VACUUM INTO '$escaped_tmp';" >/dev/null

verify_db "$tmp"

source_users="$(count_rows "$DB_PATH" users)"
backup_users="$(count_rows "$tmp" users)"
source_migrations="$(count_rows "$DB_PATH" schema_migrations)"
backup_migrations="$(count_rows "$tmp" schema_migrations)"
[[ "$source_users" == "$backup_users" ]] || die "user count mismatch after restore check"
[[ "$source_migrations" == "$backup_migrations" ]] || die "migration count mismatch after restore check"

chmod 600 "$tmp"
mv "$tmp" "$target"
trap - EXIT INT TERM

if ((BACKUP_RETENTION_DAYS > 0)); then
    find "$BACKUP_DIR" -maxdepth 1 -type f -name 'eho-*.db' \
        -mtime +"$BACKUP_RETENTION_DAYS" -exec rm -f {} +
fi

echo "created: $target"
echo "verified: integrity_check=ok, users=$backup_users, migrations=$backup_migrations"
