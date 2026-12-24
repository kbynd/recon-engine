#!/usr/bin/env bash
# Launches a complete local production-identical Beta stack (without Docker):
#   - Ephemeral PostgreSQL (synchronous_commit=on, max_connections=200) on :15432
#   - Ephemeral NATS JetStream on :14222
#   - Real embedded TigerBeetle (v0.16.78)
#   - recon-engine on :8080 (micro-batcher ON, auth ON, /metrics, /admin, OutboxRelay)
#   - travel-adapter on :8090 (authenticated with a scoped travel-in API key!)
#
# Usage:
#   ./scripts/start_beta_local.sh
#   # Then in Terminal 2: PROM_PORT=9091 ./scripts/start_soak_obs.sh
#   # Then in Terminal 3: BASE_URL=http://127.0.0.1:8080 ADAPTER_URL=http://127.0.0.1:8090 ADMIN_KEY=beta-local-admin ./scripts/beta_smoke.sh
#   # Or soak test:       API_KEY=beta-local-admin WAVES=15 WAVE_DURATION=60s ./scripts/run_soak.sh
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
WORK_DIR="${BETA_WORK_DIR:-/tmp/recon-beta-local}"
PG_PORT="${PG_PORT:-15432}"
NATS_PORT="${NATS_PORT:-14222}"
ENGINE_PORT="${ENGINE_PORT:-8080}"
ADAPTER_PORT="${ADAPTER_PORT:-8090}"
ADMIN_KEY="${ADMIN_KEY:-beta-local-admin}"
DB_DSN="postgres://$(whoami)@127.0.0.1:${PG_PORT}/recon_beta?sslmode=disable"

ENGINE_PID=""
ADAPTER_PID=""
NATS_PID=""
PG_STARTED=0

cleanup() {
  echo ""
  echo "Stopping Beta stack..."
  [[ -n "$ADAPTER_PID" ]] && kill "$ADAPTER_PID" 2>/dev/null || true
  [[ -n "$ENGINE_PID" ]] && kill "$ENGINE_PID" 2>/dev/null || true
  [[ -n "$NATS_PID" ]] && kill "$NATS_PID" 2>/dev/null || true
  wait "$ADAPTER_PID" "$ENGINE_PID" "$NATS_PID" 2>/dev/null || true
  if [[ "$PG_STARTED" -eq 1 ]]; then
    pg_ctl -D "$WORK_DIR/pg" -m fast stop >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT INT TERM

mkdir -p "$WORK_DIR/bin" "$WORK_DIR/tb" "$WORK_DIR/nats"

if [[ "${SKIP_BUILD:-0}" != "1" ]]; then
  echo "Building recon-engine and travel-adapter..."
  (cd "$REPO_ROOT/src" && go build -ldflags="-extldflags=-Wl,-ld_classic" -o "$WORK_DIR/bin/recon-engine" ./cmd/recon-engine)
  (cd "$REPO_ROOT/adapters/travel" && go build -o "$WORK_DIR/bin/travel-adapter" ./cmd/travel-adapter)
fi

if [[ ! -f "$WORK_DIR/pg/PG_VERSION" ]]; then
  echo "Initializing PostgreSQL in $WORK_DIR/pg..."
  mkdir -p "$WORK_DIR/pg"
  initdb -D "$WORK_DIR/pg" -A trust --no-locale --encoding=UTF8 >"$WORK_DIR/pg-init.log" 2>&1
fi
pg_ctl -D "$WORK_DIR/pg" -l "$WORK_DIR/postgres.log" \
  -o "-h 127.0.0.1 -p ${PG_PORT} -k ${WORK_DIR}/pg -c max_connections=200 -c shared_buffers=256MB -c synchronous_commit=on" \
  start >/dev/null
PG_STARTED=1
createdb -h 127.0.0.1 -p "${PG_PORT}" recon_beta 2>/dev/null || true

echo "Starting NATS JetStream on 127.0.0.1:${NATS_PORT}..."
nats-server -js -sd "$WORK_DIR/nats" -a 127.0.0.1 -p "${NATS_PORT}" >"$WORK_DIR/nats.log" 2>&1 &
NATS_PID=$!
sleep 0.5

echo "Starting recon-engine on 127.0.0.1:${ENGINE_PORT}..."
"$WORK_DIR/bin/recon-engine" \
  --tenant="travel-in:${REPO_ROOT}/configs/travel" \
  --tenant="travel-eu:${REPO_ROOT}/configs/travel" \
  --tb-data="$WORK_DIR/tb" \
  --db="$DB_DSN" \
  --db-max-conns=64 \
  --nats="nats://127.0.0.1:${NATS_PORT}" \
  --admin-key="$ADMIN_KEY" \
  --tb-batch=true --tb-batch-max=8188 --tb-batch-window=2ms \
  --log-format=off --pprof \
  --listen="127.0.0.1:${ENGINE_PORT}" >"$WORK_DIR/recon-engine.log" 2>&1 &
ENGINE_PID=$!

for i in $(seq 1 180); do
  if curl -sf "http://127.0.0.1:${ENGINE_PORT}/healthz" >/dev/null 2>&1; then break; fi
  if ! kill -0 "$ENGINE_PID" 2>/dev/null; then
    echo "ERROR: recon-engine exited early:" >&2
    cat "$WORK_DIR/recon-engine.log" >&2
    exit 1
  fi
  sleep 0.5
done

# Issue a scoped travel-in API key for travel-adapter
ADAPTER_KEY=$(curl -sf -X POST "http://127.0.0.1:${ENGINE_PORT}/v1/admin/tenants/travel-in/keys" \
  -H "Authorization: Bearer ${ADMIN_KEY}" -H "Content-Type: application/json" \
  -d '{"label":"travel-adapter-local"}' | python3 -c 'import json,sys; print(json.load(sys.stdin)["api_key"])')

echo "Starting travel-adapter on 127.0.0.1:${ADAPTER_PORT}..."
"$WORK_DIR/bin/travel-adapter" \
  --engine="http://127.0.0.1:${ENGINE_PORT}" \
  --tenant=travel-in \
  --api-key="$ADAPTER_KEY" \
  --db="$DB_DSN" \
  --listen="127.0.0.1:${ADAPTER_PORT}" >"$WORK_DIR/travel-adapter.log" 2>&1 &
ADAPTER_PID=$!
sleep 0.5

echo ""
echo "=================================================================="
echo "  Full Local Beta Stack Ready!"
echo "  recon-engine:    http://127.0.0.1:${ENGINE_PORT}  (/admin | /metrics)"
echo "  travel-adapter:  http://127.0.0.1:${ADAPTER_PORT}  (/healthz)"
echo "  Postgres:        ${DB_DSN}"
echo "  NATS JetStream:  nats://127.0.0.1:${NATS_PORT}"
echo "  Admin Key:       ${ADMIN_KEY}"
echo "  Adapter Key:     ${ADAPTER_KEY}"
echo "  Logs:            ${WORK_DIR}/*.log"
echo "=================================================================="
echo "Press Ctrl-C to stop all services cleanly."

wait "$ENGINE_PID" "$ADAPTER_PID"
