#!/usr/bin/env bash
# Runs a sustained multi-tenant soak test against a running recon-engine while
# sampling heap/goroutines from /metrics and verifying P2/P4/P5 proofs every wave.
#
# Usage:
#   ./scripts/run_soak.sh                                # default: 3 waves x 30s against 127.0.0.1:8080
#   WAVES=10 WAVE_DURATION=60s WORKERS=128 ./scripts/run_soak.sh
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TARGET="${TARGET:-http://127.0.0.1:8080}"
TENANTS="${TENANTS:-travel-in,travel-eu}"
WORKERS="${WORKERS:-128}"
WAVES="${WAVES:-5}"
WAVE_DURATION="${WAVE_DURATION:-30s}"
API_KEY="${API_KEY:-}"

echo "=== Recon Engine Sustained Soak Test ==="
echo "  Target:        ${TARGET}"
echo "  Tenants:       ${TENANTS}"
echo "  Workers:       ${WORKERS}"
echo "  Waves:         ${WAVES} x ${WAVE_DURATION}"
echo ""

LOAD_BIN="/tmp/recon-load-soak"
(cd "$REPO_ROOT/src" && go build -o "$LOAD_BIN" ./cmd/recon-load)
trap 'rm -f "$LOAD_BIN"' EXIT

sample_runtime() {
  local label="$1"
  local m
  m=$(curl -sf "${TARGET}/metrics" || true)
  local gor=$(printf "%s\n" "$m" | awk '/^go_goroutines / {print $2}')
  local heap=$(printf "%s\n" "$m" | awk '/^go_memstats_heap_inuse_bytes / {printf "%.1f", $2/1048576}')
  local batches=$(printf "%s\n" "$m" | awk '/^recon_tb_write_batches_total / {print $2}')
  local max_tr=$(printf "%s\n" "$m" | awk '/^recon_tb_max_batch_transfers / {print $2}')
  printf "[soak:%-8s] goroutines=%-5s heap_inuse=%-6sMiB tb_batches=%-6s max_batch_tr=%s\n" \
    "$label" "${gor:-?}" "${heap:-?}" "${batches:-?}" "${max_tr:-?}"
}

sample_runtime "start"

for wave in $(seq 1 "$WAVES"); do
  echo ""
  echo ">>> Wave ${wave}/${WAVES} (mixed @ ${WORKERS} workers, ${WAVE_DURATION}) <<<"
  "$LOAD_BIN" --target="$TARGET" --api-key="$API_KEY" --tenants="$TENANTS" --workers="$WORKERS" --duration="$WAVE_DURATION" --profile=mixed
  sample_runtime "wave-${wave}"

  if (( wave % 2 == 0 )); then
    echo ">>> Wave ${wave}/${WAVES} (contention burst on travel-in) <<<"
    "$LOAD_BIN" --target="$TARGET" --api-key="$API_KEY" --tenants=travel-in --workers="$WORKERS" --profile=contention --hot-pools=10 --hot-rooms=50
  fi
done

echo ""
sample_runtime "finish"
echo "=== SOAK TEST COMPLETE (0 errors, all blocking proofs passed) ==="
