#!/usr/bin/env sh
# Restores a backup into a new, temporary database, verifies the schema and
# compares row counts, then drops that database. It never writes to the source.
#   db_restore_drill.sh <file.dump>
#   DRILL_SERVER_URL   server to restore on, with a role that may create databases
#                      Keep passwords in PGPASSFILE, not in these URLs
#   DRILL_SOURCE_URL   optional source database to compare row counts with
set -eu
umask 077

file="${1:?usage: db_restore_drill.sh <file.dump>}"
: "${DRILL_SERVER_URL:?is required}"
verify="${GATEWAY_DB_COMMAND:-./gateway-db}"
name="gateway_drill_$(date +%s)_$$"
# Replace the database name in postgres://user@host/name?options.
base="${DRILL_SERVER_URL%%\?*}"
options="${DRILL_SERVER_URL#"$base"}"
case "$base" in postgres*://*/*) ;; *) echo "DRILL_SERVER_URL must look like postgres://user@host/database" >&2; exit 2 ;; esac
target="${base%/*}/$name$options"

started=$(date +%s)
psql -X -q -v ON_ERROR_STOP=1 -d "$DRILL_SERVER_URL" -c "CREATE DATABASE $name"
trap 'psql -X -q -d "$DRILL_SERVER_URL" -c "DROP DATABASE IF EXISTS $name" >/dev/null' EXIT
pg_restore --exit-on-error --no-owner --no-privileges -d "$target" "$file"
APP_ENV=development DATABASE_DRIVER=postgres DATABASE_URL="$target" "$verify" verify

counts() {
  for table in merchants domains wallets payment_sessions transactions deposits ledger_entries withdrawal_requests webhook_deliveries; do
    printf '%s %s\n' "$table" "$(psql -X -A -t -v ON_ERROR_STOP=1 -d "$1" -c "SELECT count(*) FROM $table")"
  done
}
restored=$(counts "$target")
echo "$restored"
if [ -n "${DRILL_SOURCE_URL:-}" ] && [ "$restored" != "$(counts "$DRILL_SOURCE_URL")" ]; then
  echo "Row counts differ from the source. Expected if it changed after the backup." >&2
  exit 1
fi
echo "Restore drill passed in $(($(date +%s) - started)) seconds"
