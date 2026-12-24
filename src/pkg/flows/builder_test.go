package flows_test

import (
	"reflect"
	"testing"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/flows"
	"github.com/travel-recon/recon/pkg/ids"
)

func TestBuilder_IdempotentAccountsLinkedAndPendingIR(t *testing.T) {
	b := flows.NewBuilder(100, 50)
	a := b.Account("acct_a", "k1").Name("AcctA").Code(10).Ledger(700).DebitsMustNotExceedCredits()
	aDup := b.Account("acct_a", "k1")
	if a != aDup {
		t.Fatal("Account() must deduplicate identical key parts")
	}
	c := b.Account("acct_c", "k2").Name("AcctC").Code(11).Ledger(700).CreditsMustNotExceedDebits()

	b.LinkedTransfer("leg_a").Debit(a).Credit(c).Amount(500).Code(101)
	b.Transfer("leg_b").Debit(c).Credit(a).Amount(500).Code(102)
	b.PendingTransfer("leg_hold").Debit(a).Credit(c).Amount(100).Code(20)
	b.PostTransfer("leg_post", "leg_hold", 100).Amount(100).Code(20).Ledger(700)
	b.VoidTransfer("leg_void", "leg_hold", 100).Code(20).Ledger(700)

	plan := b.Build()
	if len(plan.Accounts) != 2 || len(plan.AccountMetas) != 2 {
		t.Fatalf("expected 2 accounts & metas, got %d / %d", len(plan.Accounts), len(plan.AccountMetas))
	}
	if !reflect.DeepEqual(plan.AccountMetas[0].KeyParts, []string{"acct_a", "k1"}) {
		t.Errorf("unexpected KeyParts: %v", plan.AccountMetas[0].KeyParts)
	}
	if plan.AccountMetas[0].Name != "AcctA" {
		t.Errorf("unexpected Name: %q", plan.AccountMetas[0].Name)
	}
	if len(plan.Transfers) != 5 {
		t.Fatalf("expected 5 transfers, got %d", len(plan.Transfers))
	}
	if !plan.Transfers[0].TransferFlags().Linked || plan.Transfers[1].TransferFlags().Linked {
		t.Error("expected leg_a Linked=true and leg_b Linked=false")
	}
	if !plan.Transfers[2].TransferFlags().Pending {
		t.Error("expected leg_hold Pending=true")
	}
	wantPendingID := ids.DeriveTransferID(100, 0, "leg_hold")
	if plan.Transfers[3].PendingID != wantPendingID || !plan.Transfers[3].TransferFlags().PostPendingTransfer {
		t.Error("PostTransfer mismatch")
	}
	if plan.Transfers[4].PendingID != wantPendingID || !plan.Transfers[4].TransferFlags().VoidPendingTransfer {
		t.Error("VoidTransfer mismatch")
	}
	if plan.Transfers[0].Amount != types.ToUint128(500) {
		t.Errorf("unexpected amount: %v", plan.Transfers[0].Amount)
	}
}
