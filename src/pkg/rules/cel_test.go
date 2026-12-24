package rules_test

import (
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
	"github.com/travel-recon/recon/pkg/rules"
)

func TestCompileAndEval_PreCheckP3(t *testing.T) {
	env, err := rules.NewEnvBuilder().
		Var("vendor_cost", cel.IntType).
		Var("markup_amount", cel.IntType).
		Var("gst_amount", cel.IntType).
		Var("gross_collected", cel.IntType).
		Build()
	if err != nil {
		t.Fatalf("Build env: %v", err)
	}

	prg, err := rules.Compile(env, "vendor_cost + markup_amount + gst_amount == gross_collected", cel.BoolType)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	ok, err := prg.EvalBool(map[string]any{
		"vendor_cost":     int64(8000),
		"markup_amount":   int64(1695),
		"gst_amount":      int64(305),
		"gross_collected": int64(10000),
	})
	if err != nil || !ok {
		t.Fatalf("expected true, got ok=%v err=%v", ok, err)
	}

	ok, err = prg.EvalBool(map[string]any{
		"vendor_cost":     int64(8000),
		"markup_amount":   int64(1000),
		"gst_amount":      int64(305),
		"gross_collected": int64(10000),
	})
	if err != nil || ok {
		t.Fatalf("expected false, got ok=%v err=%v", ok, err)
	}
}

func TestCompile_RejectsFloatOutput(t *testing.T) {
	env, err := rules.NewEnvBuilder().Build()
	if err != nil {
		t.Fatalf("Build env: %v", err)
	}
	_, err = rules.Compile(env, "10.5", nil)
	if err == nil || !strings.Contains(err.Error(), "floating-point") {
		t.Fatalf("expected float rejection error, got: %v", err)
	}
}

func TestHelpers_CoalesceAndSumField(t *testing.T) {
	env, err := rules.NewEnvBuilder().
		Var("booking_date", cel.StringType).
		Var("gst_rate_bps", cel.IntType).
		Var("rows", cel.ListType(cel.MapType(cel.StringType, cel.DynType))).
		Build()
	if err != nil {
		t.Fatalf("Build env: %v", err)
	}

	pStr, err := rules.Compile(env, `coalesce(booking_date, "2026-06-01")`, cel.StringType)
	if err != nil {
		t.Fatalf("compile coalesce: %v", err)
	}
	got, err := pStr.EvalString(map[string]any{"booking_date": ""})
	if err != nil || got != "2026-06-01" {
		t.Fatalf("coalesce empty: got %q, err=%v", got, err)
	}

	pInt, err := rules.Compile(env, `coalesce_int(gst_rate_bps, 1800)`, cel.IntType)
	if err != nil {
		t.Fatalf("compile coalesce_int: %v", err)
	}
	gotInt, err := pInt.EvalInt64(map[string]any{"gst_rate_bps": int64(0)})
	if err != nil || gotInt != 1800 {
		t.Fatalf("coalesce_int zero: got %d, err=%v", gotInt, err)
	}

	pSum, err := rules.Compile(env, `sum_field(rows, "amount")`, cel.IntType)
	if err != nil {
		t.Fatalf("compile sum_field: %v", err)
	}
	gotSum, err := pSum.EvalInt64(map[string]any{
		"rows": []map[string]any{
			{"amount": int64(8000)},
			{"amount": int64(9000)},
		},
	})
	if err != nil || gotSum != 17000 {
		t.Fatalf("sum_field: got %d, err=%v", gotSum, err)
	}
}

func TestViewEnvAndSumView(t *testing.T) {
	vEnv, err := rules.ViewEnv()
	if err != nil {
		t.Fatalf("ViewEnv: %v", err)
	}
	pView, err := rules.Compile(vEnv, "credits_posted - debits_posted - debits_pending", cel.IntType)
	if err != nil {
		t.Fatalf("Compile view: %v", err)
	}
	avail, err := pView.EvalInt64(map[string]any{
		"credits_posted":  int64(10),
		"debits_posted":   int64(2),
		"credits_pending": int64(0),
		"debits_pending":  int64(3),
	})
	if err != nil || avail != 5 {
		t.Fatalf("view avail=%d err=%v, want 5", avail, err)
	}

	pEnv, err := rules.NewEnvBuilder().WithBalanceFunctions().Build()
	if err != nil {
		t.Fatalf("proof env: %v", err)
	}
	pProof, err := rules.Compile(pEnv, `sum_view(accounts, "VendorInventory", "confirmed") == sum_view(accounts, "InventoryTransit", "credits_posted")`, cel.BoolType)
	if err != nil {
		t.Fatalf("Compile proof: %v", err)
	}
	ok, err := pProof.EvalBool(map[string]any{
		"accounts": map[string][]map[string]int64{
			"VendorInventory":  {{"confirmed": 3}, {"confirmed": 4}},
			"InventoryTransit": {{"credits_posted": 7}},
		},
	})
	if err != nil || !ok {
		t.Fatalf("proof eval ok=%v err=%v, want true", ok, err)
	}
}
