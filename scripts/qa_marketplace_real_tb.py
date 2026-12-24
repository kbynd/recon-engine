import sys
import concurrent.futures
import json
import os
import signal
import subprocess
import time
import urllib.error
import urllib.request

env = os.environ.copy()
env["USE_REAL_TB"] = "1"
env["TB_ADDR"] = ""
env["ENGINE_PORT"] = "18083"
env["MARKET_PORT"] = "18098"
env["TB_DATA_DIR"] = "/tmp/tb-qa-hunt"

os.system("rm -rf /tmp/tb-qa-hunt")
logf = open("/tmp/tb-qa-hunt.log", "w")
proc = subprocess.Popen(
    ["./scripts/start_marketplace_demo.sh"],
    env=env,
    stdout=logf,
    stderr=subprocess.STDOUT,
    start_new_session=True,
)


def call(method, path, body=None, base="http://127.0.0.1:18098"):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + path, data=data, method=method)
    if data:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=15) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, {"raw": raw.decode("utf-8", "replace")}


bugs = []


def check(name, cond, detail=""):
    if cond:
        print(f"PASS  {name}" + (f" ({detail})" if detail else ""))
    else:
        print(f"BUG!  {name}: {detail}")
        bugs.append((name, detail))


try:
    for _ in range(180):
        if proc.poll() is not None:
            logf.flush()
            raise RuntimeError("exited early:\n" + open("/tmp/tb-qa-hunt.log").read())
        try:
            st, state = call("GET", "/api/state")
            if st == 200:
                break
        except Exception:
            time.sleep(0.5)
    else:
        raise RuntimeError("timed out")

    d0, d1, d2 = state["stay_dates"]

    # S1: Concurrent Overbooking Race — 12 threads racing for TAJ-GOA VILLA on d2 (5 rooms available)
    call("POST", "/api/agents/agt-mmt/fund", {"amount": 500000000})
    call("POST", "/api/agents/agt-der/fund", {"amount": 5000000})

    def race_book(i):
        ag = ["agt-mmt", "agt-der", "agt-expedia"][i % 3]
        mode = "card" if ag == "agt-expedia" else "wallet"
        return call(
            "POST",
            "/api/bookings/instant",
            {
                "agent_id": ag,
                "supplier_id": "sup-taj",
                "hotel_code": "TAJ-GOA",
                "room_type": "VILLA",
                "business_date": d2,
                "rooms": 1,
                "payment_mode": mode,
            },
        )

    with concurrent.futures.ThreadPoolExecutor(max_workers=12) as ex:
        results = list(ex.map(race_book, range(12)))
    oks = [r for st, r in results if st == 200]
    fails = [r for st, r in results if st != 200]
    st, s1 = call("GET", "/api/state")
    villa = [
        x
        for x in s1["inventory"]
        if x["hotel_code"] == "TAJ-GOA" and x["room_type"] == "VILLA" and x["business_date"] == d2
    ][0]
    check(
        "S1_concurrent_overbook_race",
        len(oks) == 5 and len(fails) == 7 and villa["available"] == 0 and villa["on_hold"] == 0,
        f"oks={len(oks)} fails={len(fails)} avail={villa['available']} hold={villa['on_hold']}",
    )

    # S2: Matrix vs SupplierInventory consistency AFTER cancelling one of the race bookings!
    ref_cancel = oks[0]["booking_ref"]
    st, _ = call("POST", f"/api/bookings/{ref_cancel}/cancel")
    assert st == 200
    st, s2 = call("GET", "/api/state")
    mat_taj = sum(c["confirmed_rooms"] for c in s2["matrix"] if c["supplier_id"] == "sup-taj")
    sup_taj = [s for s in s2["suppliers"] if s["id"] == "sup-taj"][0]
    net_occ = sup_taj["total_allotted"] - sup_taj["total_available"] - sup_taj["total_on_hold"]
    check(
        "S2_matrix_matches_supplier_confirmed_after_cancel",
        mat_taj == sup_taj["total_confirmed"],
        f"matrix_confirmed={mat_taj} vs supplier.total_confirmed={sup_taj['total_confirmed']} (allotted-avail-hold={net_occ})",
    )

    # S3: Hold -> Void -> Re-book lifecycle
    st, h3 = call(
        "POST",
        "/api/bookings/hold",
        {
            "agent_id": "agt-mmt",
            "supplier_id": "sup-hilton",
            "hotel_code": "HIL-NYC",
            "room_type": "QUEEN",
            "business_date": d2,
            "rooms": 10,
        },
    )
    assert st == 200, h3
    st, blocked = call(
        "POST",
        "/api/bookings/hold",
        {
            "agent_id": "agt-der",
            "supplier_id": "sup-hilton",
            "hotel_code": "HIL-NYC",
            "room_type": "QUEEN",
            "business_date": d2,
            "rooms": 1,
        },
    )
    check("S3a_hold_exhausts_pool", st == 409, f"status={st} err={blocked}")
    st, v3 = call("POST", f"/api/bookings/{h3['booking_ref']}/void")
    assert st == 200 and v3["status"] == "VOIDED"
    st, h3b = call(
        "POST",
        "/api/bookings/hold",
        {
            "agent_id": "agt-der",
            "supplier_id": "sup-hilton",
            "hotel_code": "HIL-NYC",
            "room_type": "QUEEN",
            "business_date": d2,
            "rooms": 2,
        },
    )
    check("S3b_void_releases_for_other_agent", st == 200, f"ref={h3b.get('booking_ref')}")
    call("POST", f"/api/bookings/{h3b['booking_ref']}/void")

    # S4: Wallet credit limit enforcement
    st, s4 = call("GET", "/api/state")
    tc = [a for a in s4["agents"] if a["id"] == "agt-thomascook"][0]
    call(
        "POST",
        "/api/suppliers/sup-accor/allotment",
        {"hotel_code": "ACC-LON", "room_type": "LUXURY", "business_date": d2, "rooms": 30, "revoke": False},
    )
    rooms_over = int(tc["wallet_available"] // 24000) + 3
    st, h_over = call(
        "POST",
        "/api/bookings/hold",
        {
            "agent_id": "agt-thomascook",
            "supplier_id": "sup-accor",
            "hotel_code": "ACC-LON",
            "room_type": "LUXURY",
            "business_date": d2,
            "rooms": rooms_over,
            "payment_mode": "wallet",
        },
    )
    assert st == 200, h_over
    st, pay_fail = call("POST", f"/api/bookings/{h_over['booking_ref']}/confirm")
    check(
        "S4a_wallet_limit_blocks_confirm",
        st == 409 and "TransferExceedsCredits" in pay_fail.get("error", ""),
        f"st={st} err={pay_fail}",
    )
    st, before_ib = call("GET", "/api/state")
    accor_before = [x for x in before_ib["inventory"] if x["hotel_code"] == "ACC-LON" and x["business_date"] == d2][0]["on_hold"]
    st, ib_fail = call(
        "POST",
        "/api/bookings/instant",
        {
            "agent_id": "agt-thomascook",
            "supplier_id": "sup-accor",
            "hotel_code": "ACC-LON",
            "room_type": "LUXURY",
            "business_date": d2,
            "rooms": rooms_over,
            "payment_mode": "wallet",
        },
    )
    st, after_ib = call("GET", "/api/state")
    accor_after = [x for x in after_ib["inventory"] if x["hotel_code"] == "ACC-LON" and x["business_date"] == d2][0]["on_hold"]
    check(
        "S4b_instant_book_wallet_fail_no_leaked_hold",
        bool(ib_fail.get("error")) and accor_before == accor_after,
        f"hold_before={accor_before} hold_after={accor_after}",
    )
    call("POST", "/api/agents/agt-thomascook/fund", {"amount": h_over["gross_charged"] + 100000})
    st, pay_ok = call("POST", f"/api/bookings/{h_over['booking_ref']}/confirm")
    check("S4c_confirm_succeeds_after_wallet_topup", st == 200 and pay_ok["status"] == "CONFIRMED", f"st={st} res={pay_ok}")

    # S5: Allotment Revocation Guard under confirmed & held rooms
    st, rev_fail = call(
        "POST",
        "/api/suppliers/sup-taj/allotment",
        {"hotel_code": "TAJ-GOA", "room_type": "VILLA", "business_date": d2, "rooms": 2, "revoke": True},
    )
    check(
        "S5a_revoke_booked_rooms_blocked",
        st == 409 and "TransferExceedsCredits" in rev_fail.get("error", ""),
        f"st={st} err={rev_fail}",
    )
    st, rev_ok = call(
        "POST",
        "/api/suppliers/sup-taj/allotment",
        {"hotel_code": "TAJ-GOA", "room_type": "VILLA", "business_date": d2, "rooms": 1, "revoke": True},
    )
    check("S5b_revoke_exact_available_succeeds", st == 200, f"st={st} res={rev_ok}")

    # S6: Card-mode booking + cancel lifecycle (Expedia US)
    st, b_card = call(
        "POST",
        "/api/bookings/instant",
        {
            "agent_id": "agt-expedia",
            "supplier_id": "sup-hilton",
            "hotel_code": "HIL-NYC",
            "room_type": "QUEEN",
            "business_date": d2,
            "rooms": 2,
            "payment_mode": "card",
        },
    )
    assert st == 200 and b_card["payment_mode"] == "card"
    st, c_card = call("POST", f"/api/bookings/{b_card['booking_ref']}/cancel")
    check("S6_card_mode_book_and_cancel", st == 200 and c_card["status"] == "CANCELLED", f"st={st} res={c_card}")

    # S7: Post-Commission-Payout Cancellation Bug Check!
    st, pc = call("POST", "/api/agents/agt-mmt/pay-commission")
    check("S7a_pay_commission_ok", st == 200 and pc["amount"] > 0, f"st={st} res={pc}")
    st, pc2 = call("POST", "/api/agents/agt-mmt/pay-commission")
    check("S7b_double_pay_commission_blocked", st == 409, f"st={st} res={pc2}")
    st, c_post_comm = call("POST", "/api/bookings/BKG-SEED-001/cancel")
    check("S7c_cancel_after_commission_paid", st == 200, f"st={st} err={c_post_comm}")

    # S8: Post-FX-Settlement & Post-Supplier-Settlement Cancellation Bug Check!
    st, fx_s = call("POST", "/api/fx/settle", {"sell_currency": "GBP", "supplier_currency": "EUR"})
    check("S8a_fx_settle_ok", st == 200, f"st={st} res={fx_s}")
    st, sup_s = call("POST", "/api/suppliers/sup-marriott/settle")
    check("S8b_supplier_settle_ok", st == 200, f"st={st} res={sup_s}")
    st, c_post_settle = call("POST", "/api/bookings/BKG-SEED-002/cancel")
    check("S8c_cancel_after_fx_and_supplier_settled", st == 200, f"st={st} err={c_post_settle}")

    # S9: Double-cancel blocked
    st, c_dup = call("POST", f"/api/bookings/{ref_cancel}/cancel")
    check("S9_double_cancel_blocked", st == 409, f"st={st} err={c_dup}")

    # S10: P1 Drift -> T7 Write-down -> Verify SupplierInventory & P2 proof!
    st, rec1 = call("POST", "/api/reconcile", {"simulate_drift": True})
    check("S10a_p1_drift_recon_runs", st == 200 and rec1.get("session", {}).get("status") == "COMPLETED", f"st={st}")
    st, s10 = call("GET", "/api/state")
    open_ex = [e for e in s10["exceptions"] if e["resolution_status"] == "OPEN"]
    check("S10b_p1_exception_opened", len(open_ex) >= 1, f"open={len(open_ex)}")
    if open_ex:
        ex_id = str(open_ex[0]["id"])
        st, res_t7 = call(
            "POST",
            f"/api/reconcile/exceptions/{ex_id}/resolve",
            {
                "resolution": "CORRECTED",
                "supplier_id": "sup-taj",
                "hotel_code": "TAJ-GOA",
                "room_type": "DELUXE",
                "business_date": d0,
                "delta": 2,
                "correction_type": "supplier_writedown",
            },
        )
        check("S10c_t7_writedown_resolved", st == 200, f"st={st} res={res_t7}")

    # S11: Full P2 / P4 / P5 Reconciliation after ALL chaos above!
    st, rec = call("POST", "/api/reconcile", {"simulate_drift": False})
    check(
        "S11_final_reconciliation_all_proofs_pass",
        st == 200 and rec.get("session", {}).get("status") == "COMPLETED",
        f"st={st} session={rec.get('session')}",
    )

    # S12: PaymentGatewayMirror == 0 across all legal markets!
    st, s12 = call("GET", "/api/state")
    check(
        "S12_all_gateway_mirrors_zero",
        all(m["gateway_net"] == 0 for m in s12["markets"]),
        str([(m["legal_market"], m["gateway_net"]) for m in s12["markets"]]),
    )

    print("\n=== SUMMARY: bugs found =", len(bugs), "===")
    for name, d in bugs:
        print(" -", name, ":", d)
finally:
    try:
        os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
    except Exception:
        pass
    try:
        proc.wait(timeout=10)
    except Exception:
        os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
    logf.close()
    os.system("rm -rf /tmp/tb-qa-hunt /tmp/tb-qa-hunt.log")

sys.exit(1 if bugs else 0)
