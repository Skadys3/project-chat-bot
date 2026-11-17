#!/usr/bin/env bash
# Безопасное чтение KEY=VALUE из .env.
#
# Файл никогда не исполняется: значение извлекается через grep и разбор
# строки, поэтому "$(команда)", обратные кавычки и кавычки остаются
# обычным текстом. Последнее вхождение ключа побеждает.

# read_env_value KEY [FILE] — печатает значение без завершающего перевода строки.
read_env_value() {
    local key="$1"
    local file="${2:-}"
    [[ -n "$key" && -n "$file" && -f "$file" ]] || return 0

    local line value
    line="$(grep -E "^[[:space:]]*(export[[:space:]]+)?${key}[[:space:]]*=" "$file" | tail -n 1 || true)"
    [[ -n "$line" ]] || return 0

    value="${line#*=}"
    value="${value%$'\r'}"
    value="${value#"${value%%[![:space:]]*}"}"
    value="${value%"${value##*[![:space:]]}"}"

    # Снимаем только парные кавычки; содержимое не интерпретируется.
    case "$value" in
        \"*\") value="${value#\"}"; value="${value%\"}" ;;
        \'*\') value="${value#\'}"; value="${value%\'}" ;;
    esac

    printf '%s' "$value"
}
