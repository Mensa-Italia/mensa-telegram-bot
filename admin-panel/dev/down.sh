#!/usr/bin/env bash
# Removes everything dev/up.sh created.
docker rm -f mensa-admin-dev-pg mensa-admin-dev-panel >/dev/null 2>&1 || true
docker network rm mensa-admin-dev >/dev/null 2>&1 || true
echo "removed"
