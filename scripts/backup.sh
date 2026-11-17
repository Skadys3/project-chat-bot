#!/usr/bin/env bash
# Creates and verifies an encrypted SQLCipher backup of the application database.
#
# The sqlcipher command-line client must be installed (for example:
#   Debian/Ubuntu: sudo apt-get install sqlcipher
#   Alpine:        sudo apk add sqlcipher
#   macOS:         brew install sqlcipher
#
# Usage:
#   scripts/backup.sh
#   scripts/backup.sh --verify backups/eho-20260101T030405Z.db
#
# Environment (usually read from the repository root .env without executing it):
#   DB_PATH                 default db/eho.db
#   DB_PASSWORD             required
#   BACKUP_DIR              default <repo>/backups
#   BACKUP_RETENTION_DAYS   default 14 (0 disables pruning)
#   APP_DIR                 directory used to resolve a relative DB_PATH
#   ENV_FILE                default <repo>/.env
#   BOOTSTRAP_PASSWORD_FILE optional override used by the application, not here
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
ENV_FILE="${ENV_FILE:-$ROOT_DIR/.env}"

# .env читается как данные, а не исполняется: значения с "$(...)",
# обратными кавычками и кавычками не ломают скрипт. Переменные окружения
# имеют приоритет над файлом.
# shellcheck source=lib/env.sh
. "$SCRIPT_DIR/lib/env.sh"

DB_PASSWORD="${DB_PASSWORD:-$(read_env_value DB_PASSWORD "$ENV_FILE")}"
DB_PATH="${DB_PATH:-$(read_env_value DB_PATH "$ENV_FILE")}"
BACKUP_DIR="${BACKUP_DIR:-$(read_env_value BACKUP_DIR "$ENV_FILE")}"
BACKUP_DIR="${BACKUP_DIR:-$ROOT_DIR/backups}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-$(read_env_value BACKUP_RETENTION_DAYS "$ENV_FILE")}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
APP_DIR="${APP_DIR:-$(read_env_value APP_DIR "$ENV_FILE")}"
APP_DIR="${APP_DIR:-$ROOT_DIR}"

usage() {
    cat <<'EOF'
Usage: scripts/backup.sh [--verify FILE]

Without arguments, creates a verified encrypted backup in BACKUP_DIR.
--verify FILE opens an existing backup, runs PRAGMA integrity_check, and
checks that the required tables are present.
EOF
}

die() {
    echo "backup: $*" >&2
    exit 1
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
    "")
        ;;
    *)
        usage >&2
        exit 2
        ;;
esac

DB_PASSWORD="${DB_PASSWORD:-}"
DB_PATH="${DB_PATH:-db/eho.db}"

if [[ -z "$DB_PASSWORD" || "$DB_PASSWORD" == "CHANGE_ME" ]]; then
    die "DB_PASSWORD is required and must not be CHANGE_ME"
fi
if ! command -v sqlcipher >/dev/null 2>&1; then
    die "sqlcipher CLI not found; install it before running backups"
fi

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
    verify_db "$VERIFY_FILE"
    echo "verified: $VERIFY_FILE"
    exit 0
fi

DB_PATH="$(resolve_db_path "$DB_PATH")"
[[ -f "$DB_PATH" ]] || die "database not found: $DB_PATH"
[[ "$BACKUP_RETENTION_DAYS" =~ ^[0-9]+$ ]] || die "BACKUP_RETENTION_DAYS must be a non-negative integer"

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

if (( BACKUP_RETENTION_DAYS > 0 )); then
    find "$BACKUP_DIR" -maxdepth 1 -type f -name 'eho-*.db' \
        -mtime +"$BACKUP_RETENTION_DAYS" -exec rm -f {} +
fi

echo "created: $target"
echo "verified: integrity_check=ok, users=$backup_users, migrations=$backup_migrations"
