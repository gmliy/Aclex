#!/usr/bin/env bash
# Safe .env parser for Aclex shell scripts.
#
# Never `source .env`: a value containing $(...) or backticks would be
# executed as shell code. This parser only reads KEY=VALUE lines as data:
#   - blank lines and lines starting with # are skipped
#   - an optional leading "export " is accepted
#   - keys must match [A-Za-z_][A-Za-z0-9_]*, anything else is skipped
#   - one pair of surrounding single/double quotes is stripped
#   - no variable expansion, no command substitution, ever
# Usage: load_env_file path/to/.env

load_env_file() {
  local file="$1"
  [[ -f "$file" ]] || return 0
  local line key value
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    # Trim leading whitespace
    line="${line#"${line%%[![:space:]]*}"}"
    [[ -z "$line" || "$line" == \#* ]] && continue
    [[ "$line" == export\ * ]] && line="${line#export }"
    [[ "$line" == *=* ]] || continue
    key="${line%%=*}"
    value="${line#*=}"
    # Trim whitespace around the key
    key="${key%"${key##*[![:space:]]}"}"
    [[ "$key" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || continue
    # Trim surrounding whitespace of unquoted values
    value="${value#"${value%%[![:space:]]*}"}"
    value="${value%"${value##*[![:space:]]}"}"
    # Strip one pair of surrounding quotes (contents stay literal)
    if [[ ${#value} -ge 2 ]]; then
      if [[ "$value" == \"*\" || "$value" == \'*\' ]]; then
        value="${value:1:${#value}-2}"
      fi
    fi
    export "${key}=${value}"
  done < "$file"
}
