#!/usr/bin/env bash
# Проверяет, что scripts/lib/env.sh читает .env как данные, а не исполняет его.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib/env.sh
. "$SCRIPT_DIR/lib/env.sh"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

assert_eq() {
    local expected="$1" actual="$2" label="$3"
    [[ "$actual" == "$expected" ]] || fail "$label: expected [$expected], got [$actual]"
}

marker="${TMPDIR:-/tmp}/eho-env-executed-$$"
tmp_env=""
rm -f "$marker"
trap 'rm -f "${env_file:-}" "$tmp_env" "$marker"' EXIT

env_file="$(mktemp)"
cat >"$env_file" <<'EOF'
# комментарий не должен мешать
DB_PASSWORD=pa$$word`touch /tmp/eho-env-executed-MARKER`
QUOTED_PATH='db/eho #1.db'
export BACKUP_RETENTION_DAYS=21
BACKUP_DIR="/var/backups/eho center"
DB_PATH=first.db
DB_PATH=last-wins.db
EOF
# Подставляем реальный маркер в значение: если файл исполнят, появится файл.
sed -i "s|/tmp/eho-env-executed-MARKER|$marker|" "$env_file"
printf 'APP_DIR=/opt/eho\r\n' >>"$env_file"

assert_eq "pa\$\$word\`touch $marker\`" "$(read_env_value DB_PASSWORD "$env_file")" "DB_PASSWORD"
assert_eq 'db/eho #1.db' "$(read_env_value QUOTED_PATH "$env_file")" "QUOTED_PATH (quotes, spaces, #)"
assert_eq '21' "$(read_env_value BACKUP_RETENTION_DAYS "$env_file")" "export KEY"
assert_eq '/var/backups/eho center' "$(read_env_value BACKUP_DIR "$env_file")" "BACKUP_DIR (spaces)"
assert_eq '/opt/eho' "$(read_env_value APP_DIR "$env_file")" "CRLF"
assert_eq 'last-wins.db' "$(read_env_value DB_PATH "$env_file")" "last value wins"
assert_eq '' "$(read_env_value MISSING "$env_file")" "missing key"
assert_eq '' "$(read_env_value DB_PASSWORD "$env_file.missing")" "missing file"

[[ ! -e "$marker" ]] || fail ".env был исполнен: найден $marker"

# Приоритет окружения над .env и выбор режима — через --print-config,
# который не требует sqlcipher и не трогает базу.
tmp_env="$(mktemp)"
cat >"$tmp_env" <<'EOF'
BACKUP_MODE=host
DB_PATH=db/from-file.db
DB_PASSWORD=file-password
BACKUP_DIR=/from/file
EOF

backup_script="$SCRIPT_DIR/backup.sh"
out="$(ENV_FILE="$tmp_env" BACKUP_MODE=docker DB_PASSWORD=secret \
    DB_PATH=/app/db/eho.db BACKUP_DIR=/srv/backups bash "$backup_script" --print-config)"
[[ "$out" == *"mode=docker"* ]] || fail "env BACKUP_MODE должен перекрывать .env"
[[ "$out" == *"db=/app/db/eho.db"* ]] || fail "env DB_PATH должен перекрывать .env"
[[ "$out" == *"backup_dir=/srv/backups"* ]] || fail "env BACKUP_DIR должен перекрывать .env"
[[ "$out" != *"secret"* ]] || fail "--print-config не должен печатать пароль"

out="$(ENV_FILE="$tmp_env" BACKUP_MODE= bash "$backup_script" --print-config)"
[[ "$out" == *"mode=host"* ]] || fail "пустой env BACKUP_MODE должен браться из .env"

# drvfs (/mnt/c): chmod не защищает бэкапы, скрипт советует каталог в WSL.
out="$(ENV_FILE="$tmp_env" BACKUP_MODE=host DB_PASSWORD=secret \
    BACKUP_DIR=/mnt/c/backups bash "$backup_script" --print-config 2>&1)"
[[ "$out" == *"права файлов бэкапа на этом диске не защищены"* ]] || fail "нет предупреждения для /mnt/c"
[[ "$out" == *"~/eho-backups"* ]] || fail "нет совета хранить бэкапы в ~/eho-backups"

out="$(ENV_FILE="$tmp_env" BACKUP_MODE=host DB_PASSWORD=secret \
    BACKUP_DIR=/srv/backups bash "$backup_script" --print-config 2>&1)"
[[ "$out" != *"не защищены"* ]] || fail "предупреждение не должно появляться вне /mnt"

if ENV_FILE="$tmp_env" BACKUP_MODE=bogus bash "$backup_script" --print-config >/dev/null 2>&1; then
    fail "недопустимый BACKUP_MODE должен завершаться ошибкой"
fi

echo "backup env parser: ok"
