#!/usr/bin/env sh
# Writes one compressed, consistent PostgreSQL backup and removes old ones.
#   BACKUP_DATABASE_URL   database to back up. Leave the password out, because
#                         the URL is visible in the process list. Put it in the
#                         file named by PGPASSFILE instead.
#   BACKUP_DIR            default /var/backups/gateway
#   BACKUP_KEEP_DAYS      default 14
#   BACKUP_COPY_COMMAND   optional program that receives the file path, to copy
#                         it off this server
set -eu
umask 077

: "${BACKUP_DATABASE_URL:?is required}"
dir="${BACKUP_DIR:-/var/backups/gateway}"
keep="${BACKUP_KEEP_DAYS:-14}"
case "$keep" in ''|*[!0-9]*) echo "BACKUP_KEEP_DAYS must be a number" >&2; exit 2 ;; esac

mkdir -p "$dir"
file="$dir/gateway-$(date -u +%Y%m%dT%H%M%SZ).dump"
trap 'rm -f "$file.partial"' EXIT
pg_dump --dbname="$BACKUP_DATABASE_URL" --format=custom --no-owner --no-privileges --file="$file.partial"
pg_restore --list "$file.partial" >/dev/null
mv "$file.partial" "$file"
if [ -n "${BACKUP_COPY_COMMAND:-}" ]; then
  "$BACKUP_COPY_COMMAND" "$file"
fi
# Runs only after a successful backup, so old files survive a broken job.
find "$dir" -maxdepth 1 -type f -name 'gateway-*.dump' -mtime "+$keep" -delete
echo "$file"
