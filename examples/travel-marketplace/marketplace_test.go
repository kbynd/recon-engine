package marketplace

import "testing"

func TestComputeQuote_InvariantI4BalanceAcrossAllPairs(t *testing.T) {
	suppliers, agents := DefaultCatalog()
	for _, s := range suppliers {
		for _, h := range s.Hotels {
			for _, rt := range h.RoomTypes {
				for _, a := range agents {
					for _, rooms := range []int64{1, 2, 5} {
						q := ComputeQuote(rt.SupplierNetRate, rooms, s.Currency, a)
						sum := q.SupplierCostSell + q.AgentCommission + q.PlatformMarkup + q.TaxAmount
						if sum != q.GrossCharged {
							t.Fatalf("%s -> %s (%s/%s x%d): I4 mismatch sum=%d gross=%d",
								a.ID, s.ID, h.Code, rt.Code, rooms, sum, q.GrossCharged)
						}
						if s.Currency == a.Currency && q.SupplierCost != q.SupplierCostSell {
							t.Fatalf("same-currency cost mismatch: %d != %d", q.SupplierCost, q.SupplierCostSell)
						}
						if s.Currency != a.Currency && !q.IsCrossFX {
							t.Fatalf("expected IsCrossFX=true for %s -> %s", a.Currency, s.Currency)
						}
					}
				}
			}
		}
	}
}
