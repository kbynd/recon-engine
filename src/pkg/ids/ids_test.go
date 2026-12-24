package ids_test

import (
	"testing"

	"github.com/travel-recon/recon/pkg/ids"
)

// --- Determinism ---

func TestDeriveAccountID_Deterministic(t *testing.T) {
	keys := []string{"inventory", "vendor-1", "2025-01-15", "HTL01", "DBL"}
	first := ids.DeriveAccountID(keys...)
	for range 10 {
		if ids.DeriveAccountID(keys...).Bytes() != first.Bytes() {
			t.Fatal("DeriveAccountID is not deterministic")
		}
	}
}

func TestDeriveTransferID_Deterministic(t *testing.T) {
	first := ids.DeriveTransferID(1001, 0, ids.LegInventoryHold)
	for range 10 {
		if ids.DeriveTransferID(1001, 0, ids.LegInventoryHold).Bytes() != first.Bytes() {
			t.Fatal("DeriveTransferID is not deterministic")
		}
	}
}

// --- Non-zero ---

func TestDeriveAccountID_AllCanonicalCallsNonZero(t *testing.T) {
	cases := []struct {
		name string
		keys []string
	}{
		{"VendorInventory", []string{"inventory", "vendor-1", "2025-01-15", "HTL01", "DBL"}},
		{"InventorySource", []string{"inventory_source", "vendor-1"}},
		{"InventoryTransit", []string{"inventory_transit"}},
		{"CustomerCollected", []string{"customer_collected", "BK-001"}},
		{"VendorPayable", []string{"vendor_payable", "vendor-1", "2026-01-01", "INR"}},
		{"PlatformRevenue", []string{"platform_revenue", "2026-01-01", "INR"}},
		{"GSTPayable", []string{"gst_payable", "2026-01-01", "1800"}},
		{"SettlementClearing", []string{"settlement_clearing", "vendor-1", "2025-Q1"}},
		{"PaymentGatewayMirror", []string{"payment_gateway_mirror"}},
		{"BankMirror", []string{"bank_mirror", "vendor-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := ids.DeriveAccountID(tc.keys...)
			if id.Bytes() == ([16]byte{}) {
				t.Errorf("DeriveAccountID(%v) returned zero ID", tc.keys)
			}
		})
	}
}

func TestDeriveTransferID_AllLegConstantsNonZero(t *testing.T) {
	legs := []string{
		ids.LegAllotmentLoad, ids.LegAllotmentRevoke,
		ids.LegInventoryHold, ids.LegInventoryConfirm, ids.LegInventoryVoid,
		ids.LegInventoryCancel, ids.LegInventoryCorrect,
		ids.LegPaymentCollect, ids.LegVendorCost, ids.LegPlatformMarkup, ids.LegGSTCapture,
		ids.LegRefundGuest, ids.LegVendorCostReverse, ids.LegMarkupReverse, ids.LegGSTReverse,
		ids.LegSettlementWirePay, ids.LegSettlementWireOut, ids.LegFinancialCorrect,
	}
	for _, leg := range legs {
		t.Run(leg, func(t *testing.T) {
			id := ids.DeriveTransferID(1, 0, leg)
			if id.Bytes() == ([16]byte{}) {
				t.Errorf("DeriveTransferID(1, 0, %q) returned zero ID", leg)
			}
		})
	}
}

// --- Distinctness ---

func TestDeriveAccountID_SeparatorCollisionResistance(t *testing.T) {
	// Keys are joined with \x00. Verify that a single key containing \x00
	// does not collide with two separate keys that produce the same byte sequence.
	// ("ab", "c") must not equal ("a", "bc") — boundary must be unambiguous.
	abc := ids.DeriveAccountID("ab", "c")
	abc2 := ids.DeriveAccountID("a", "bc")
	if abc.Bytes() == abc2.Bytes() {
		t.Error("separator collision: DeriveAccountID(\"ab\",\"c\") == DeriveAccountID(\"a\",\"bc\")")
	}

	// Single key must not equal two-key combination that concatenates the same bytes.
	single := ids.DeriveAccountID("inventory_transit")
	split := ids.DeriveAccountID("inventory", "transit")
	if single.Bytes() == split.Bytes() {
		t.Error("separator collision: single key equals split-key with same bytes")
	}
}

func TestDeriveAccountID_AllCanonicalPrefixesDistinct(t *testing.T) {
	prefixes := []string{
		"inventory", "inventory_source", "inventory_transit",
		"customer_collected", "vendor_payable", "platform_revenue",
		"gst_payable", "settlement_clearing", "payment_gateway_mirror", "bank_mirror",
	}
	seen := make(map[[16]byte]string)
	for _, p := range prefixes {
		b := ids.DeriveAccountID(p).Bytes()
		if prev, exists := seen[b]; exists {
			t.Errorf("collision between prefix %q and %q", p, prev)
		}
		seen[b] = p
	}
}

func TestDeriveTransferID_AllLegConstantsDistinct(t *testing.T) {
	legs := []string{
		ids.LegAllotmentLoad, ids.LegAllotmentRevoke,
		ids.LegInventoryHold, ids.LegInventoryConfirm, ids.LegInventoryVoid,
		ids.LegInventoryCancel, ids.LegInventoryCorrect,
		ids.LegPaymentCollect, ids.LegVendorCost, ids.LegPlatformMarkup, ids.LegGSTCapture,
		ids.LegRefundGuest, ids.LegVendorCostReverse, ids.LegMarkupReverse, ids.LegGSTReverse,
		ids.LegSettlementWirePay, ids.LegSettlementWireOut, ids.LegFinancialCorrect,
	}
	seen := make(map[[16]byte]string)
	for _, leg := range legs {
		b := ids.DeriveTransferID(1, 0, leg).Bytes()
		if prev, exists := seen[b]; exists {
			t.Errorf("collision between leg %q and %q", leg, prev)
		}
		seen[b] = leg
	}
}

func TestDeriveTransferID_EventIDDistinct(t *testing.T) {
	a := ids.DeriveTransferID(1, 0, ids.LegInventoryHold)
	b := ids.DeriveTransferID(2, 0, ids.LegInventoryHold)
	if a.Bytes() == b.Bytes() {
		t.Error("different eventIDs produced the same transfer ID")
	}
}

func TestDeriveTransferID_CorrelatedEventIDDistinct(t *testing.T) {
	// Fan-out guarantee: same event, two different holds → two different transfer IDs
	a := ids.DeriveTransferID(1001, 100, ids.LegInventoryConfirm)
	b := ids.DeriveTransferID(1001, 200, ids.LegInventoryConfirm)
	if a.Bytes() == b.Bytes() {
		t.Error("different correlatedEventIDs produced the same transfer ID")
	}
}

// --- Golden values ---
// These lock in the exact byte output of the hash algorithm.
// A failure here means the derivation algorithm changed — a breaking migration.

func TestDeriveAccountID_GoldenValues(t *testing.T) {
	cases := []struct {
		name string
		keys []string
		want [16]byte
	}{
		{
			name: "inventory_transit",
			keys: []string{"inventory_transit"},
			want: [16]byte{0xf0, 0x1e, 0x99, 0xe9, 0x92, 0x29, 0x02, 0x35, 0xb3, 0x2e, 0xb8, 0x14, 0x60, 0x05, 0x37, 0xc3},
		},
		{
			name: "vendor_inventory",
			keys: []string{"inventory", "vendor-1", "2025-01-15", "HTL01", "DBL"},
			want: [16]byte{0x18, 0x18, 0x29, 0x43, 0xaf, 0x55, 0xff, 0xb2, 0x22, 0xf1, 0x9c, 0x61, 0x96, 0xff, 0x30, 0xc5},
		},
		{
			name: "vendor_payable_inr",
			keys: []string{"vendor_payable", "vendor-1", "2026-01-01", "INR"},
			want: [16]byte{0xfb, 0xf7, 0x99, 0x6a, 0xb7, 0x98, 0xa1, 0xcd, 0x83, 0x4a, 0x7d, 0x96, 0x70, 0x1e, 0xf3, 0x9c},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ids.DeriveAccountID(tc.keys...).Bytes()
			t.Logf("golden: %#v", got)
			if tc.want != ([16]byte{}) && got != tc.want {
				t.Errorf("got %x, want %x", got, tc.want)
			}
		})
	}
}

func TestDeriveTransferID_GoldenValues(t *testing.T) {
	cases := []struct {
		name              string
		eventID           uint64
		correlatedEventID uint64
		legType           string
		want              [16]byte
	}{
		{
			name:              "hold_standalone",
			eventID:           1001,
			correlatedEventID: 0,
			legType:           ids.LegInventoryHold,
			want:              [16]byte{0xed, 0x69, 0xaf, 0x76, 0xb9, 0x80, 0xdf, 0x1c, 0x4b, 0x16, 0x87, 0x25, 0x87, 0x66, 0xb3, 0x90},
		},
		{
			name:              "confirm_correlated",
			eventID:           1002,
			correlatedEventID: 1001,
			legType:           ids.LegInventoryConfirm,
			want:              [16]byte{0xfc, 0xcf, 0x12, 0x6f, 0x01, 0x4a, 0x21, 0x86, 0xd1, 0xeb, 0xa0, 0xa2, 0xf3, 0x50, 0xc3, 0x4d},
		},
		{
			name:              "void_correlated",
			eventID:           1003,
			correlatedEventID: 1001,
			legType:           ids.LegInventoryVoid,
			want:              [16]byte{0x69, 0xa5, 0xc9, 0x54, 0x08, 0x0f, 0xc0, 0x3a, 0xdc, 0xdf, 0xa5, 0x9d, 0x8c, 0xa8, 0xae, 0xc7},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ids.DeriveTransferID(tc.eventID, tc.correlatedEventID, tc.legType).Bytes()
			t.Logf("golden: %#v", got)
			if tc.want != ([16]byte{}) && got != tc.want {
				t.Errorf("got %x, want %x", got, tc.want)
			}
		})
	}
}
