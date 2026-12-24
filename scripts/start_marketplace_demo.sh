#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENGINE_PORT="${ENGINE_PORT:-8080}"
MARKET_PORT="${MARKET_PORT:-8095}"
USE_REAL_TB="${USE_REAL_TB:-0}"

cleanup() {
  echo ""
  echo "Shutting down marketplace demo..."
  [[ -n "${MARKET_PID:-}" ]] && kill -TERM "$MARKET_PID" 2>/dev/null || true
  [[ -n "${ENGINE_PID:-}" ]] && kill -TERM "$ENGINE_PID" 2>/dev/null || true
  wait 2>/dev/null || true
}
trap cleanup EXIT INT TERM

echo "==> Building recon-engine and travel-marketplace..."
LDFLAG=()
if [[ "$(uname -s)" == "Darwin" && "$(uname -m)" == "x86_64" ]]; then
  LDFLAG=(-ldflags="-extldflags=-Wl,-ld_classic")
fi

(cd "$ROOT_DIR/src" && go build "${LDFLAG[@]}" -o /tmp/recon-engine-demo ./cmd/recon-engine)
(cd "$ROOT_DIR/examples/travel-marketplace" && go build -o /tmp/travel-marketplace-demo ./cmd/travel-marketplace)

ENGINE_ARGS=(
  --tenant="b2b-travel:$ROOT_DIR/configs/b2b_travel"
  --tenant="travel-in:$ROOT_DIR/configs/travel"
  --listen="127.0.0.1:$ENGINE_PORT"
  --dev-no-auth
)
if [[ "$USE_REAL_TB" == "1" ]]; then
  if [[ -n "${TB_ADDR:-}" ]]; then
    echo "==> Checking external TigerBeetle at $TB_ADDR..."
    TB_HOST="${TB_ADDR%:*}"
    TB_PORT="${TB_ADDR##*:}"
    if ! nc -z -w 2 "$TB_HOST" "$TB_PORT" 2>/dev/null; then
      echo "ERROR: TB_ADDR=$TB_ADDR is not reachable (nothing listening on $TB_ADDR)." >&2
      echo "Hint: Start TigerBeetle on $TB_ADDR, OR run without TB_ADDR to use embedded TigerBeetle automatically:" >&2
      echo "      TB_ADDR= USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh" >&2
      exit 1
    fi
    echo "==> Starting recon-engine with external TigerBeetle ($TB_ADDR) on http://127.0.0.1:$ENGINE_PORT"
    ENGINE_ARGS+=(--tb-addr="$TB_ADDR")
  else
    TB_DATA_DIR="${TB_DATA_DIR:-/tmp/tb-marketplace-demo}"
    echo "==> Starting recon-engine with REAL embedded TigerBeetle ($TB_DATA_DIR) on http://127.0.0.1:$ENGINE_PORT"
    ENGINE_ARGS+=(--tb-data="$TB_DATA_DIR")
  fi
else
  echo "==> Starting recon-engine (simulator mode) on http://127.0.0.1:$ENGINE_PORT"
  ENGINE_ARGS+=(--sim)
fi

/tmp/recon-engine-demo "${ENGINE_ARGS[@]}" &
ENGINE_PID=$!

echo "==> Starting GlobalBed Exchange (B2B Travel Marketplace) on http://127.0.0.1:$MARKET_PORT"
/tmp/travel-marketplace-demo \
  --engine="http://127.0.0.1:$ENGINE_PORT" \
  --tenant="b2b-travel" \
  --listen="127.0.0.1:$MARKET_PORT" &
MARKET_PID=$!

echo ""
echo "==================================================================="
echo "  GlobalBed Exchange (B2B Marketplace): http://127.0.0.1:$MARKET_PORT"
echo "  Recon Engine /admin UI:               http://127.0.0.1:$ENGINE_PORT/admin"
echo "  OpenAPI 3.0.3 Spec (b2b-travel):      http://127.0.0.1:$ENGINE_PORT/v1/tenants/b2b-travel/openapi.json?version=3.0"
echo "==================================================================="
echo "Press Ctrl+C to stop."

wait "$MARKET_PID"
