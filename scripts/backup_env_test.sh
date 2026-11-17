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
rm -f "$marker"
trap 'rm -f "$env_file" "$marker"' EXIT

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

echo "backup env parser: ok"
