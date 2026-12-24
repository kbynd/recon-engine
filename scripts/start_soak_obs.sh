#!/usr/bin/env bash
# Starts local Prometheus (:9090) and Grafana (:3001) aligned with
# recon-engine (:8080) and deploy/docker-compose.beta.yml.
#
# Standard Port Map (aligned across scripts, local configs, and Docker Compose):
#   recon-engine:    127.0.0.1:8080  (/metrics, /admin, /v1/...)
#   travel-adapter:  127.0.0.1:8090
#   prometheus:      127.0.0.1:9090  (scrapes 127.0.0.1:8080/metrics every 2s)
#   grafana:         127.0.0.1:3001  (auto-provisioned -> Prometheus :9090)
#
# Usage:
#   ./scripts/start_soak_obs.sh
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
RECON_HOST="${RECON_HOST:-127.0.0.1}"
RECON_PORT="${RECON_PORT:-8080}"
PROM_PORT="${PROM_PORT:-9090}"
GRAFANA_PORT="${GRAFANA_PORT:-3001}"
WORK_DIR="${OBS_WORK_DIR:-/tmp/recon-soak-obs}"

PROM_PID=""
GRAF_PID=""

cleanup() {
  echo ""
  echo "Stopping Grafana and Prometheus..."
  [[ -n "$GRAF_PID" ]] && kill "$GRAF_PID" 2>/dev/null || true
  [[ -n "$PROM_PID" ]] && kill "$PROM_PID" 2>/dev/null || true
  wait "$GRAF_PID" "$PROM_PID" 2>/dev/null || true
}
trap cleanup EXIT INT TERM

# Start with fresh Grafana SQLite state so datasource URL & dashboard always match current ports.
rm -rf "$WORK_DIR/grafana/data" "$WORK_DIR/dashboards"
mkdir -p "$WORK_DIR/prom-data" "$WORK_DIR/grafana/data" "$WORK_DIR/grafana/logs" "$WORK_DIR/grafana/plugins" "$WORK_DIR/dashboards"
cp "$REPO_ROOT/grafana/dashboard.json" "$WORK_DIR/dashboards/recon-engine.json"

cat >"$WORK_DIR/prometheus.yml" <<EOF
global:
  scrape_interval: 2s
  evaluation_interval: 10s

rule_files:
  - ${REPO_ROOT}/grafana/alerts.yaml

scrape_configs:
  - job_name: recon-engine
    metrics_path: /metrics
    static_configs:
      - targets: ["${RECON_HOST}:${RECON_PORT}"]
EOF

GRAFANA_HOME=""
for cand in /usr/local/opt/grafana/share/grafana /opt/homebrew/opt/grafana/share/grafana /usr/share/grafana; do
  if [[ -d "$cand" ]]; then
    GRAFANA_HOME="$cand"
    break
  fi
done
if [[ -z "$GRAFANA_HOME" ]]; then
  echo "ERROR: could not find Grafana share directory" >&2
  exit 1
fi

echo "Starting Prometheus on http://127.0.0.1:${PROM_PORT} (scraping ${RECON_HOST}:${RECON_PORT}/metrics)..."
prometheus \
  --config.file="$WORK_DIR/prometheus.yml" \
  --storage.tsdb.path="$WORK_DIR/prom-data" \
  --web.listen-address="127.0.0.1:${PROM_PORT}" \
  >"$WORK_DIR/prometheus.log" 2>&1 &
PROM_PID=$!

echo "Starting Grafana on http://127.0.0.1:${GRAFANA_PORT}..."
PROMETHEUS_URL="http://127.0.0.1:${PROM_PORT}" \
GRAFANA_DASHBOARDS_DIR="$WORK_DIR/dashboards" \
GF_SERVER_HTTP_ADDR="127.0.0.1" \
GF_SERVER_HTTP_PORT="${GRAFANA_PORT}" \
GF_DATABASE_WAL="true" \
GF_DATABASE_QUERY_RETRIES="10" \
GF_PLUGINS_PREINSTALL_DISABLED="true" \
GF_ANALYTICS_CHECK_FOR_UPDATES="false" \
GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES="false" \
GF_PATHS_DATA="$WORK_DIR/grafana/data" \
GF_PATHS_LOGS="$WORK_DIR/grafana/logs" \
GF_PATHS_PLUGINS="$WORK_DIR/grafana/plugins" \
GF_PATHS_PROVISIONING="$REPO_ROOT/grafana/provisioning" \
GF_AUTH_ANONYMOUS_ENABLED="true" \
GF_AUTH_ANONYMOUS_ORG_ROLE="Admin" \
GF_SECURITY_ADMIN_USER="admin" \
GF_SECURITY_ADMIN_PASSWORD="admin" \
GF_USERS_DEFAULT_THEME="dark" \
grafana server --homepath "$GRAFANA_HOME" \
  >"$WORK_DIR/grafana.log" 2>&1 &
GRAF_PID=$!

for i in $(seq 1 60); do
  if ! kill -0 "$PROM_PID" 2>/dev/null; then
    echo "ERROR: Prometheus exited early (is port ${PROM_PORT} still in use?):" >&2
    cat "$WORK_DIR/prometheus.log" >&2
    exit 1
  fi
  if ! kill -0 "$GRAF_PID" 2>/dev/null; then
    echo "ERROR: Grafana exited early (is port ${GRAFANA_PORT} still in use?):" >&2
    cat "$WORK_DIR/grafana.log" >&2
    exit 1
  fi
  if curl -sf "http://127.0.0.1:${PROM_PORT}/-/ready" >/dev/null 2>&1 && \
     curl -sf "http://127.0.0.1:${GRAFANA_PORT}/api/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done

sleep 2
DS_URL=$(curl -sf "http://127.0.0.1:${GRAFANA_PORT}/api/datasources/uid/prometheus" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("url",""))' 2>/dev/null || echo "unknown")
TGT_HEALTH=$(curl -sf "http://127.0.0.1:${PROM_PORT}/api/v1/targets" | python3 -c 'import json,sys; t=json.load(sys.stdin)["data"]["activeTargets"]; print(t[0]["health"] if t else "none")' 2>/dev/null || echo "unknown")

echo ""
echo "=================================================================="
echo "  Soak Test Observability Stack Ready (Ports Aligned)!"
echo "  recon-engine:  http://${RECON_HOST}:${RECON_PORT}/metrics  (scrape: ${TGT_HEALTH})"
echo "  Prometheus:    http://127.0.0.1:${PROM_PORT}  (Targets: /targets | Alerts: /alerts)"
echo "  Grafana:       http://127.0.0.1:${GRAFANA_PORT}/d/recon-engine-beta  (ds: ${DS_URL})"
echo "  Logs:          ${WORK_DIR}/{prometheus,grafana}.log"
echo "=================================================================="
echo "Press Ctrl-C to stop."

wait "$PROM_PID" "$GRAF_PID"
