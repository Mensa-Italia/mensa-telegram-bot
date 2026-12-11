#!/usr/bin/env bash
# Local test bench for the admin panel (plain docker, no compose needed). NOT production.
#
#   ./dev/up.sh            # build and start, then open http://localhost:8081/admin
#   ./dev/down.sh          # remove everything it created
#
# Postgres starts with the bot's REAL schema (testdata/bot_schema.sql), ~640 fake members,
# and the production role (db/role.sql). The panel connects AS THAT ROLE, as in production.
#
# Sign-in: with no BOT_TOKEN the link is printed here instead of sent. Enter one of
# ADMIN_TELEGRAM_IDS (default 111) on the login page. To get it on Telegram instead:
#
#   BOT_TOKEN=<token> ADMIN_TELEGRAM_IDS=<your id> ./dev/up.sh
#
# (press Start on that bot once). The panel only ever calls sendMessage, so even the
# production bot's token is safe here: it does not compete with the running bot.
set -euo pipefail
cd "$(dirname "$0")/.."

net=mensa-admin-dev
pg=mensa-admin-dev-pg
app=mensa-admin-dev-panel
fakebot=mensa-admin-dev-fakebot
relay=mensa-admin-dev-relay

docker network inspect "$net" >/dev/null 2>&1 || docker network create "$net" >/dev/null
docker rm -f "$pg" "$app" "$fakebot" "$relay" >/dev/null 2>&1 || true

echo "→ postgres with the bot's schema and fake data"
docker run -d --name "$pg" --network "$net" \
  -e POSTGRES_DB=mensa -e POSTGRES_USER=mensa -e POSTGRES_PASSWORD=dev \
  -v "$PWD/testdata/bot_schema.sql:/docker-entrypoint-initdb.d/01-schema.sql:ro" \
  -v "$PWD/dev/seed.sql:/docker-entrypoint-initdb.d/02-seed.sql:ro" \
  postgres:16-alpine >/dev/null
for _ in $(seq 60); do
  # -h forces TCP: the init phase only listens on the socket, so this waits for the real start.
  docker exec "$pg" pg_isready -h 127.0.0.1 -U mensa -d mensa >/dev/null 2>&1 && break
  sleep 1
done
docker exec -i "$pg" psql -q -v ON_ERROR_STOP=1 -U mensa -d mensa -v pw="'devpanel'" < db/role.sql

echo "→ building the panel image"
docker build -q -t mensa-admin-panel:dev . >/dev/null

echo "→ a fake bot that logs like the real one, and the log relay reading it"
docker run -d --name "$fakebot" --network "$net" alpine:3 sh -c '
  i=0; while true; do i=$((i+1))
    ts=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    case $((i % 9)) in
      0) echo "{\"timestamp\":\"$ts\",\"level\":\"WARN\",\"message\":\"Join request from an unregistered user buffered\",\"caller\":\"join_request_handler.go:88\",\"fields\":{\"user_id\":$((900000+i)),\"group_id\":-1001}}";;
      4) echo "{\"timestamp\":\"$ts\",\"level\":\"ERROR\",\"message\":\"Failed to approve join request\",\"caller\":\"approve_handler.go:61\",\"fields\":{\"error\":\"Bad Request: HIDE_REQUESTER_MISSING\",\"user_id\":$((800000+i))}}";;
      *) echo "{\"timestamp\":\"$ts\",\"level\":\"INFO\",\"message\":\"Join request approved\",\"caller\":\"join_request_handler.go:120\",\"fields\":{\"user_id\":$((100000+i)),\"group_id\":-1002}}";;
    esac; sleep 2; done' >/dev/null
# The relay holds the Docker socket; here it reads a container (no Swarm locally).
docker run -d --name "$relay" --network "$net" --user 0 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -e HTTP_ADDR=:8082 -e LOG_RELAY_CONTAINER="$fakebot" mensa-admin-panel:dev -logrelay >/dev/null

echo "→ starting the panel"
docker run -d --name "$app" --network "$net" -p 127.0.0.1:8081:8081 \
  -e DB_HOST="$pg" -e DB_USER=mensa_admin -e DB_PASSWORD=devpanel -e DB_NAME=mensa \
  -e PUBLIC_URL=http://localhost:8081/admin \
  -e LOG_RELAY_URL="http://$relay:8082" \
  -e ADMIN_TELEGRAM_IDS="${ADMIN_TELEGRAM_IDS:-111}" \
  -e BOT_TOKEN="${BOT_TOKEN:-}" \
  -e DEV_LOG_LINKS="$([ -z "${BOT_TOKEN:-}" ] && echo true || echo false)" \
  mensa-admin-panel:dev >/dev/null

sleep 3
# Fake history for the Trends page (the panel has created its tables by now).
docker exec -i "$pg" psql -q -U mensa -d mensa < dev/history.sql
docker logs "$app" 2>&1 | tail -3
echo
echo "Open http://localhost:8081/admin  (logs: docker logs -f $app)"
