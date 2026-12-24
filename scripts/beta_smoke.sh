#!/usr/bin/env bash
# Automated Beta Go/No-Go Smoke Gate for recon-engine.
# Usage:
#   BASE_URL=http://127.0.0.1:8080 ADMIN_KEY=beta-admin-change-me ./scripts/beta_smoke.sh
set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
ADMIN_KEY="${ADMIN_KEY:-beta-admin-change-me}"
TENANT_A="${TENANT_A:-travel-in}"
TENANT_B="${TENANT_B:-travel-eu}"
EV_BASE="$(date +%s)000"

pass() { printf "  [PASS] %s\n" "$1"; }
fail() { printf "  [FAIL] %s\n" "$1" >&2; exit 1; }

http_code() {
  curl -sS -o /tmp/beta_smoke_body.txt -w "%{http_code}" "$@"
}

echo "=== Beta Smoke Gate -> ${BASE_URL} ==="

# 1. Health check
code=$(http_code "${BASE_URL}/healthz")
[[ "$code" == "200" ]] || fail "/healthz returned ${code}"
pass "1. /healthz 200 OK"

# 2. Unauthenticated rejection (401)
code=$(http_code "${BASE_URL}/v1/tenants")
[[ "$code" == "401" ]] || fail "expected 401 on unauthenticated /v1/tenants, got ${code}"
pass "2. Unauthenticated /v1/tenants rejected (401)"

# 3. Issue scoped API key for TENANT_A
code=$(http_code -X POST "${BASE_URL}/v1/admin/tenants/${TENANT_A}/keys" \
  -H "Authorization: Bearer ${ADMIN_KEY}" \
  -H "Content-Type: application/json" \
  -d '{"label":"beta-smoke-key"}')
[[ "$code" == "201" ]] || fail "issue key returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
KEY_ID=$(python3 -c 'import json; print(json.load(open("/tmp/beta_smoke_body.txt"))["id"])')
API_KEY=$(python3 -c 'import json; print(json.load(open("/tmp/beta_smoke_body.txt"))["api_key"])')
pass "3. Issued scoped API key for ${TENANT_A} (id=${KEY_ID})"

# 4. Cross-tenant isolation (403 Forbidden on TENANT_B)
code=$(http_code "${BASE_URL}/v1/tenants/${TENANT_B}/commands" \
  -H "Authorization: Bearer ${API_KEY}")
[[ "$code" == "403" ]] || fail "expected 403 cross-tenant rejection on ${TENANT_B}, got ${code}"
pass "4. Cross-tenant API key rejected (403 Forbidden)"

# 5. Command Catalog & OpenAPI 3.1.0
code=$(http_code "${BASE_URL}/v1/tenants/${TENANT_A}/openapi.json" \
  -H "Authorization: Bearer ${API_KEY}")
[[ "$code" == "200" ]] || fail "openapi.json returned ${code}"
python3 -c 'import json; d=json.load(open("/tmp/beta_smoke_body.txt")); assert d["openapi"]=="3.1.0" and len(d["paths"])>=21'
pass "5. OpenAPI 3.1.0 spec served with >=21 paths"

# 6. Execute business command lifecycle (Allotment -> Hold -> Confirm -> Cross-Currency FX Paid)
EV1=$((EV_BASE + 1))
EV2=$((EV_BASE + 2))
EV3=$((EV_BASE + 3))
EV4=$((EV_BASE + 4))

code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/commands/AllotmentLoaded" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" -H "X-Event-Id: ${EV1}" \
  -d '{"vendor_id":"V-SMOKE","hotel_code":"H-SMOKE","room_type":"DLX","business_date":"2026-12-01","rooms":5,"contract_id":"C-SMOKE"}')
[[ "$code" == "200" ]] || fail "AllotmentLoaded returned ${code}: $(cat /tmp/beta_smoke_body.txt)"

code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/commands/InventoryHeld" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" -H "X-Event-Id: ${EV2}" \
  -d '{"booking_ref":"BK-SMOKE","vendor_id":"V-SMOKE","hotel_code":"H-SMOKE","room_type":"DLX","business_date":"2026-12-01","room_count":2}')
[[ "$code" == "200" ]] || fail "InventoryHeld returned ${code}: $(cat /tmp/beta_smoke_body.txt)"

code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/commands/InventoryConfirmed" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" -H "X-Event-Id: ${EV3}" \
  -d "{\"rows\":[{\"correlated_event_id\":${EV2},\"room_count\":2}]}")
[[ "$code" == "200" ]] || fail "InventoryConfirmed returned ${code}: $(cat /tmp/beta_smoke_body.txt)"

code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/commands/BookingPaid" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" -H "X-Event-Id: ${EV4}" \
  -d "{\"booking_ref\":\"BK-SMOKE\",\"legal_market\":\"US\",\"vendor_id\":\"V-SMOKE\",\"vendor_currency\":\"INR\",\"correlated_event_id\":${EV2},\"gross_collected\":12000,\"vendor_cost_sell\":10000,\"markup_amount\":1500,\"tax_amount\":500,\"vendor_cost\":830000,\"booking_date\":\"2026-12-01\"}")
[[ "$code" == "200" ]] || fail "BookingPaid(FX) returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
pass "6. Executed Allotment -> Hold -> Confirm -> 5-leg Cross-Currency FX BookingPaid"

# 7. Idempotent replay returns 200 OK with idempotent=true
code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/commands/BookingPaid" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" -H "X-Event-Id: ${EV4}" \
  -d "{\"booking_ref\":\"BK-SMOKE\",\"legal_market\":\"US\",\"vendor_id\":\"V-SMOKE\",\"vendor_currency\":\"INR\",\"correlated_event_id\":${EV2},\"gross_collected\":12000,\"vendor_cost_sell\":10000,\"markup_amount\":1500,\"tax_amount\":500,\"vendor_cost\":830000,\"booking_date\":\"2026-12-01\"}")
[[ "$code" == "200" ]] || fail "idempotent replay returned ${code}"
python3 -c 'import json; assert json.load(open("/tmp/beta_smoke_body.txt")).get("idempotent") is True'
pass "7. Idempotent replay verified (I2/I6)"

# 8. Outbox pull & ack
code=$(http_code "${BASE_URL}/v1/tenants/${TENANT_A}/outbox?limit=50" \
  -H "Authorization: Bearer ${API_KEY}")
[[ "$code" == "200" ]] || fail "GET outbox returned ${code}"
ACK_JSON=$(python3 -c 'import json; d=json.load(open("/tmp/beta_smoke_body.txt")); ids=[e["id"] for e in (d.get("entries") or [])]; print(json.dumps({"ids":ids}))')
code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/outbox/ack" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" -d "${ACK_JSON}")
[[ "$code" == "200" ]] || fail "POST outbox/ack returned ${code}"
pass "8. CDC outbox pull + ack verified"

# 9. Blocking reconciliation proofs (P2/P4/P5)
code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/reconcile" \
  -H "Authorization: Bearer ${API_KEY}" -H "Content-Type: application/json" \
  -d "{\"session_ref\":\"beta-smoke-${EV_BASE}\",\"scope\":\"all\",\"triggered_by\":\"beta-smoke\"}")
[[ "$code" == "200" ]] || fail "reconcile returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
pass "9. Blocking proofs P2/P4/P5 passed (200 OK)"

# 10. Prometheus /metrics scrape (incl. outbox & scheduled lag gauges)
code=$(http_code "${BASE_URL}/metrics")
[[ "$code" == "200" ]] || fail "GET /metrics returned ${code}"
grep -q "recon_commands_total" /tmp/beta_smoke_body.txt || fail "missing recon_commands_total in /metrics"
grep -q "recon_tenants_active" /tmp/beta_smoke_body.txt || fail "missing recon_tenants_active in /metrics"
grep -q "recon_outbox_unpublished" /tmp/beta_smoke_body.txt || fail "missing recon_outbox_unpublished in /metrics"
grep -q "recon_scheduled_pending" /tmp/beta_smoke_body.txt || fail "missing recon_scheduled_pending in /metrics"
pass "10. Prometheus /metrics scrape verified (commands, tenants, outbox & scheduler lag)"

# 11. Option B SAFE validation & BREAKING change 409 Conflict guard
code=$(http_code "${BASE_URL}/v1/tenants/${TENANT_A}/admin/configs/active" -H "Authorization: Bearer ${ADMIN_KEY}")
[[ "$code" == "200" ]] || fail "GET admin/configs/active returned ${code}"
python3 - <<'PYEOF'
import json, re
d = json.load(open("/tmp/beta_smoke_body.txt"))
src = d["cue_source"]
safe_src = src.replace('GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }',
                       'GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }\n\t\tES: { currency: "EUR", tax_tier: "2100", tax_type: "VAT" }', 1)
assert safe_src != src, "failed to patch safe_src"
breaking_src = re.sub(r'(INR:\s*\{\s*code:\s*)700\b', r'\g<1>701', src, count=1)
assert breaking_src != src, "failed to patch breaking_src"
json.dump({"cue_source": safe_src}, open("/tmp/beta_safe_cfg.json", "w"))
json.dump({"cue_source": breaking_src}, open("/tmp/beta_breaking_cfg.json", "w"))
PYEOF
code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/admin/configs/validate" \
  -H "Authorization: Bearer ${ADMIN_KEY}" -H "Content-Type: application/json" --data @/tmp/beta_safe_cfg.json)
[[ "$code" == "200" ]] || fail "Option B SAFE validate returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
python3 -c 'import json; d=json.load(open("/tmp/beta_smoke_body.txt")); assert d["valid"] is True and d["has_breaking"] is False'
code=$(http_code -X POST "${BASE_URL}/v1/tenants/${TENANT_A}/admin/configs/activate" \
  -H "Authorization: Bearer ${ADMIN_KEY}" -H "Content-Type: application/json" --data @/tmp/beta_breaking_cfg.json)
[[ "$code" == "409" ]] || fail "Option B BREAKING activate should return 409 Conflict, got ${code}"
rm -f /tmp/beta_safe_cfg.json /tmp/beta_breaking_cfg.json
pass "11. Option B SAFE validation (200) & BREAKING guard (409 Conflict) verified"

# 12. Admin audit log & immediate API key revocation
code=$(http_code "${BASE_URL}/v1/admin/audit?limit=10" -H "Authorization: Bearer ${ADMIN_KEY}")
[[ "$code" == "200" ]] || fail "GET /v1/admin/audit returned ${code}"
code=$(http_code -X DELETE "${BASE_URL}/v1/admin/tenants/${TENANT_A}/keys/${KEY_ID}" \
  -H "Authorization: Bearer ${ADMIN_KEY}")
[[ "$code" == "200" ]] || fail "revoke key returned ${code}"
code=$(http_code "${BASE_URL}/v1/tenants/${TENANT_A}/commands" -H "Authorization: Bearer ${API_KEY}")
[[ "$code" == "401" ]] || fail "revoked key should return 401, got ${code}"
pass "12. Audit log & immediate key revocation verified"

# 13. Optional Travel Domain Adapter end-to-end check (when ADAPTER_URL is set)
if [[ -n "${ADAPTER_URL:-}" ]]; then
  code=$(http_code "${ADAPTER_URL}/healthz")
  [[ "$code" == "200" ]] || fail "travel-adapter /healthz returned ${code}"
  code=$(http_code -X POST "${ADAPTER_URL}/travel/vendors" -H "Content-Type: application/json" \
    -d '{"vendor_id":"V-ADAPT-SMOKE","name":"Smoke Resort","vendor_currency":"INR"}')
  [[ "$code" == "200" ]] || fail "travel-adapter create vendor returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
  code=$(http_code -X POST "${ADAPTER_URL}/travel/contracts" -H "Content-Type: application/json" \
    -d '{"contract_id":"C-ADAPT-SMOKE","vendor_id":"V-ADAPT-SMOKE","effective_from":"2026-01-01","effective_to":"2026-12-31"}')
  [[ "$code" == "200" ]] || fail "travel-adapter create contract returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
  code=$(http_code -X POST "${ADAPTER_URL}/travel/rate-plans" -H "Content-Type: application/json" \
    -d '{"rate_plan_id":"RP-ADAPT-SMOKE","contract_id":"C-ADAPT-SMOKE","vendor_id":"V-ADAPT-SMOKE","hotel_code":"H-ADAPT","room_type_code":"DLX","valid_from":"2026-01-01","valid_to":"2026-12-31","stay_window_start":"2026-01-01","stay_window_end":"2026-12-31","vendor_cost_per_room":80000,"markup_amount":20000,"tax_rate_bps":1800,"vendor_currency":"INR"}')
  [[ "$code" == "200" ]] || fail "travel-adapter create rate-plan returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
  code=$(http_code -X POST "${ADAPTER_URL}/travel/bookings/pay" -H "Content-Type: application/json" \
    -d "{\"booking_ref\":\"BK-ADAPT-${EV_BASE}\",\"legal_market\":\"IN\",\"vendor_id\":\"V-ADAPT-SMOKE\",\"hotel_code\":\"H-ADAPT\",\"room_type\":\"DLX\",\"booking_date\":\"2026-12-01\",\"stay_date\":\"2026-12-01\",\"rooms\":1,\"correlated_event_id\":${EV2}}")
  [[ "$code" == "200" ]] || fail "travel-adapter bookings/pay returned ${code}: $(cat /tmp/beta_smoke_body.txt)"
  pass "13. Travel Adapter -> recon-engine authenticated booking enrichment verified"
fi

rm -f /tmp/beta_smoke_body.txt
echo "=== ALL BETA SMOKE GATES PASSED ==="
