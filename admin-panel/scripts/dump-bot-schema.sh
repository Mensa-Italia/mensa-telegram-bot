#!/usr/bin/env bash
# Regenerates testdata/bot_schema.sql from the bot's own AutoMigrate. Needs Docker.
#
#   ./scripts/dump-bot-schema.sh          # rewrite the file
#   ./scripts/dump-bot-schema.sh --check  # fail if the bot's schema changed (CI)
set -euo pipefail
cd "$(dirname "$0")/.."

name="schemadump-$$"
port="${SCHEMADUMP_PORT:-55433}"
out="$(mktemp)"
trap 'docker rm -f "$name" >/dev/null 2>&1 || true; rm -f "$out"' EXIT

docker run -d --name "$name" -e POSTGRES_USER=mensa -e POSTGRES_PASSWORD=x -e POSTGRES_DB=mensa \
  -p "127.0.0.1:$port:5432" postgres:16-alpine >/dev/null
for _ in $(seq 60); do
  docker exec "$name" pg_isready -U mensa -d mensa -h 127.0.0.1 >/dev/null 2>&1 && break
  sleep 1
done

(cd tools/schemadump && DATABASE_URL="postgres://mensa:x@127.0.0.1:$port/mensa?sslmode=disable" LOG_LEVEL=error go run .)

{
  echo "-- The bot's schema, as its own GORM AutoMigrate creates it. GENERATED: do not edit."
  echo "-- Regenerate with ./scripts/dump-bot-schema.sh (CI fails if it is stale)."
  docker exec "$name" pg_dump -U mensa -d mensa --schema-only --no-owner --no-privileges \
    | grep -v -E '^(--|SET |SELECT pg_catalog|\\restrict|\\unrestrict)' | cat -s
} > "$out"

if [[ "${1:-}" == "--check" ]]; then
  if ! diff -u testdata/bot_schema.sql "$out"; then
    echo "::error::the bot's schema changed: run admin-panel/scripts/dump-bot-schema.sh, then check the panel's queries still fit"
    exit 1
  fi
  echo "bot schema unchanged"
else
  cp "$out" testdata/bot_schema.sql
  echo "wrote testdata/bot_schema.sql"
fi
