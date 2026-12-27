#!/bin/sh
# Starts the development stack, prepares it, and checks it.
set -e
cd "$(dirname "$0")"
docker compose -f compose.yaml up -d rqlite1 rqlite2 rqlite3 keyservice cache nats rustfs clickhouse mailpit
docker compose -f compose.yaml up keyservice-init cache-init rustfs-init
# The trace store starts the slowest: it makes its databases and starts anew before it answers.
n=0
until curl -s -m 3 'http://127.0.0.1:8123/?user=odin-dev&password=odin-dev-secret' --data-binary 'SHOW DATABASES' | grep -qx saga; do
  n=$((n + 1))
  if [ "$n" -gt 90 ]; then echo "the trace store did not answer"; exit 1; fi
  sleep 1
done
./check.sh
