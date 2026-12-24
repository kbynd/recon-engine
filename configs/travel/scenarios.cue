package travel

scenarios: {
	inventory_full_lifecycle: {
		description: "T1 load -> T2 revoke -> T3 hold -> overbook rejected -> T4 confirm -> T6 cancel -> allotment isolated"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 100
				payload: {
					vendor_id: "v-alpha", hotel_code: "TAJ-MUM", room_type: "STD",
					business_date: "2026-06-01", rooms: 10, contract_id: "CTR-1",
				}
			},
			{
				flow:     "AllotmentRevoked"
				event_id: 101
				payload: {
					vendor_id: "v-alpha", hotel_code: "TAJ-MUM", room_type: "STD",
					business_date: "2026-06-01", rooms: 3, amendment_id: "AMD-1", correlated_event_id: 100,
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 102
				payload: {
					booking_ref: "BK-1", vendor_id: "v-alpha", hotel_code: "TAJ-MUM",
					room_type: "STD", business_date: "2026-06-01", room_count: 4,
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 103
				payload: {
					booking_ref: "BK-OVER", vendor_id: "v-alpha", hotel_code: "TAJ-MUM",
					room_type: "STD", business_date: "2026-06-01", room_count: 4,
				}
				expect_error: "TransferExceedsCredits"
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 104
				payload: {
					rows: [{ correlated_event_id: 102, room_count: 4 }]
				}
			},
			{
				flow:     "InventoryCancel"
				event_id: 105
				payload: {
					booking_ref: "BK-1", vendor_id: "v-alpha", hotel_code: "TAJ-MUM",
					room_type: "STD", business_date: "2026-06-01", room_count: 2, correlated_event_id: 104,
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorAllotment"
				params: { vendor_id: "v-alpha", business_date: "2026-06-01", hotel_code: "TAJ-MUM", room_type: "STD" }
				credits_posted: 10
				debits_posted:  3
				views: { net_allotment: 7 }
			},
			{
				account: "VendorInventory"
				params: { vendor_id: "v-alpha", business_date: "2026-06-01", hotel_code: "TAJ-MUM", room_type: "STD" }
				views: { available: 5, on_hold: 0 }
			},
		]
	}

	hold_and_void_lifecycle: {
		description: "T3 hold -> T5 void restores full availability; double-void rejected"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 200
				payload: {
					vendor_id: "v-beta", hotel_code: "OYO-DEL", room_type: "STD",
					business_date: "2026-06-02", rooms: 5, contract_id: "CTR-2",
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 201
				payload: {
					booking_ref: "BK-2", vendor_id: "v-beta", hotel_code: "OYO-DEL",
					room_type: "STD", business_date: "2026-06-02", room_count: 5,
				}
			},
			{
				flow:     "InventoryVoided"
				event_id: 202
				payload: { rows: [{ correlated_event_id: 201 }] }
			},
			{
				flow:         "InventoryVoided"
				event_id:     203
				payload:      { rows: [{ correlated_event_id: 201 }] }
				expect_error: "TransferPendingTransferAlreadyVoided"
			},
		]
		assert_accounts: [
			{
				account: "VendorInventory"
				params: { vendor_id: "v-beta", business_date: "2026-06-02", hotel_code: "OYO-DEL", room_type: "STD" }
				views: { available: 5, on_hold: 0, confirmed: 0 }
			},
		]
	}

	financial_same_currency_and_guards: {
		description: "Unknown market rejected; P3 mismatch rejected; valid IN/INR BookingPaid leaves GW=0 and net margin=markup"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 299
				payload: {
					booking_ref: "BK-NO-MKT", legal_market: "ZZ", vendor_id: "v-alpha",
					correlated_event_id: 10, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-06-01",
				}
				expect_error: "not found in table"
			},
			{
				flow:     "BookingPaid"
				event_id: 300
				payload: {
					booking_ref: "BK-BAD", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 10, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1000, tax_amount: 305, booking_date: "2026-06-01",
				}
				expect_error: "P3_amounts_balance"
			},
			{
				flow:     "BookingPaid"
				event_id: 301
				payload: {
					booking_ref: "BK-301", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 10, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-06-01",
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-301", legal_market: "IN", sell_currency: "INR" }
				views: { collected: 10000, refunded: 0, net_collected: 10000 }
			},
			{
				account: "PaymentGatewayMirror"
				params: { legal_market: "IN", sell_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-alpha", booking_date: "2026-06-01", vendor_currency: "INR" }
				views: { net_balance: 8000 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "IN", booking_date: "2026-06-01", sell_currency: "INR" }
				views: { gross_margin: 2000, net_margin: 1695 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "IN", booking_date: "2026-06-01", tax_tier: "1800", sell_currency: "INR" }
				views: { net_liability: 305 }
			},
		]
	}

	financial_cancel_and_overrefund_guard: {
		description: "T9 cancels T8 cleanly to 0; over-refund rejected by CustomerCollected CreditsMustNotExceedDebits"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 400
				payload: {
					booking_ref: "BK-400", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 11, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-06-01",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 401
				payload: {
					booking_ref: "BK-400", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 400, refund_amount: 10000, vendor_refund_amount: 8000,
					markup_refund_amount: 1695, tax_refund_amount: 305, booking_date: "2026-06-01",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 402
				payload: {
					booking_ref: "BK-400", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 400, refund_amount: 100, vendor_refund_amount: 0,
					markup_refund_amount: 100, tax_refund_amount: 0, booking_date: "2026-06-01",
				}
				expect_error: "TransferExceedsDebits"
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-400", legal_market: "IN", sell_currency: "INR" }
				views: { collected: 10000, refunded: 10000, net_collected: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-alpha", booking_date: "2026-06-01", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "IN", booking_date: "2026-06-01", sell_currency: "INR" }
				views: { net_margin: 0 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "IN", booking_date: "2026-06-01", tax_tier: "1800", sell_currency: "INR" }
				views: { net_liability: 0 }
			},
			{
				account: "PaymentGatewayMirror"
				params: { legal_market: "IN", sell_currency: "INR" }
				views: { net_balance: 0 }
			},
		]
	}

	cross_currency_booking_and_fx_settlement_gain: {
		description: "Guest pays in DE (EUR, 19% VAT) for an INR-contracted vendor; atomic 5-leg cross-ledger commit; treasury settles FX with gain"
		steps: [
			// Missing vendor_cost_sell on cross-currency booking must be rejected.
			{
				flow:     "BookingPaid"
				event_id: 800
				payload: {
					booking_ref: "BK-FX-BAD", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 50,
					gross_collected: 10000, vendor_cost: 720000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-10",
				}
				expect_error: "P3_amounts_balance"
			},
			// Valid cross-currency booking: €100.00 collected (€80.00 vendor equiv, €16.81 net markup, €3.19 DE VAT) -> ₹7,200.00 INR owed to vendor.
			{
				flow:     "BookingPaid"
				event_id: 801
				payload: {
					booking_ref: "BK-FX-1", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 51,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 720000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-10",
				}
			},
			// Treasury buys ₹7,200.00 for €79.00 at spot -> €1.00 realized FX gain, both FXTransit accounts zeroed.
			{
				flow:     "FXSettled"
				event_id: 802
				payload: {
					sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-10",
					booked_sell_amount: 8000, actual_sell_amount: 7900, buy_amount: 720000,
					fx_gain_amount: 100,
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-FX-1", legal_market: "DE", sell_currency: "EUR" }
				views: { collected: 10000, net_collected: 10000 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "DE", booking_date: "2026-06-10", sell_currency: "EUR" }
				views: { gross_margin: 2000, net_margin: 1681 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "DE", booking_date: "2026-06-10", tax_tier: "1900", sell_currency: "EUR" }
				views: { net_liability: 319 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-taj", booking_date: "2026-06-10", vendor_currency: "INR" }
				views: { net_balance: 720000 }
			},
			{
				account: "FXTransitSell"
				params: { sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-10" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitBuy"
				params: { vendor_currency: "INR", sell_currency: "EUR", booking_date: "2026-06-10" }
				views: { net_exposure: 0 }
			},
			{
				account: "FXGainLoss"
				params: { sell_currency: "EUR", booking_date: "2026-06-10" }
				views: { net_gain_loss: 100 }
			},
			{
				account: "FXTreasurySellMirror"
				params: { sell_currency: "EUR" }
				views: { total_sold: 7900 }
			},
			{
				account: "FXTreasuryBuyMirror"
				params: { vendor_currency: "INR" }
				views: { total_bought: 720000 }
			},
		]
	}

	cross_currency_fx_settlement_loss: {
		description: "Guest pays in GB (GBP, 20% VAT) for USD vendor; treasury settles at worse spot booking realized FX loss"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 850
				payload: {
					booking_ref: "BK-GB-1", legal_market: "GB", vendor_id: "v-hilton-us",
					vendor_currency: "USD", correlated_event_id: 60,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 10400,
					markup_amount: 1667, tax_amount: 333, booking_date: "2026-06-11",
				}
			},
			{
				flow:     "FXSettled"
				event_id: 851
				payload: {
					sell_currency: "GBP", vendor_currency: "USD", booking_date: "2026-06-11",
					booked_sell_amount: 8000, actual_sell_amount: 8150, buy_amount: 10400,
					fx_loss_amount: 150,
				}
			},
		]
		assert_accounts: [
			{
				account: "FXTransitSell"
				params: { sell_currency: "GBP", vendor_currency: "USD", booking_date: "2026-06-11" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitBuy"
				params: { vendor_currency: "USD", sell_currency: "GBP", booking_date: "2026-06-11" }
				views: { net_exposure: 0 }
			},
			{
				account: "FXGainLoss"
				params: { sell_currency: "GBP", booking_date: "2026-06-11" }
				views: { net_gain_loss: -150 }
			},
			{
				account: "FXTreasurySellMirror"
				params: { sell_currency: "GBP" }
				views: { total_sold: 8150 }
			},
		]
	}

	cross_currency_cancellation: {
		description: "Cross-currency DE(EUR)/INR booking cancelled cleanly zeroes both FXTransitSell, FXTransitBuy, and VendorPayable"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 900
				payload: {
					booking_ref: "BK-FX-CXL", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 70,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 720000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-12",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 901
				payload: {
					booking_ref: "BK-FX-CXL", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 900,
					refund_amount: 10000, vendor_refund_sell: 8000, vendor_refund_amount: 720000,
					markup_refund_amount: 1681, tax_refund_amount: 319, booking_date: "2026-06-12",
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-FX-CXL", legal_market: "DE", sell_currency: "EUR" }
				views: { net_collected: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-taj", booking_date: "2026-06-12", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitSell"
				params: { sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-12" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitBuy"
				params: { vendor_currency: "INR", sell_currency: "EUR", booking_date: "2026-06-12" }
				views: { net_exposure: 0 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "DE", booking_date: "2026-06-12", sell_currency: "EUR" }
				views: { net_margin: 0 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "DE", booking_date: "2026-06-12", tax_tier: "1900", sell_currency: "EUR" }
				views: { net_liability: 0 }
			},
		]
	}

	multi_market_same_currency_isolation: {
		description: "DE (19% VAT) and FR (20% VAT) share LedgerEUR but keep strictly separate legal-entity revenue and tax books"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 950
				payload: {
					booking_ref: "BK-DE-1", legal_market: "DE", vendor_id: "v-eu",
					correlated_event_id: 80, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-15",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 951
				payload: {
					booking_ref: "BK-FR-1", legal_market: "FR", vendor_id: "v-eu",
					correlated_event_id: 81, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1667, tax_amount: 333, booking_date: "2026-06-15",
				}
			},
		]
		assert_accounts: [
			{
				account: "PlatformRevenue"
				params: { legal_market: "DE", booking_date: "2026-06-15", sell_currency: "EUR" }
				views: { net_margin: 1681 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "DE", booking_date: "2026-06-15", tax_tier: "1900", sell_currency: "EUR" }
				views: { net_liability: 319 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "FR", booking_date: "2026-06-15", sell_currency: "EUR" }
				views: { net_margin: 1667 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "FR", booking_date: "2026-06-15", tax_tier: "2000", sell_currency: "EUR" }
				views: { net_liability: 333 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-eu", booking_date: "2026-06-15", vendor_currency: "EUR" }
				views: { net_balance: 16000 }
			},
		]
	}

	settlement_run_fan_in: {
		description: "T10 settles two bookings across dates in vendor_currency and zeroes VendorPayable & SettlementClearing (I7)"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 500
				payload: {
					booking_ref: "BK-500", legal_market: "IN", vendor_id: "v-gamma",
					correlated_event_id: 21, gross_collected: 8000, vendor_cost: 8000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-06-01",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 501
				payload: {
					booking_ref: "BK-501", legal_market: "IN", vendor_id: "v-gamma",
					correlated_event_id: 22, gross_collected: 9000, vendor_cost: 9000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-06-02",
				}
			},
			{
				flow:     "SettlementRun"
				event_id: 502
				payload: {
					vendor_id: "v-gamma", period_ref: "2026-W23", vendor_currency: "INR",
					rows: [
						{ correlated_event_id: 500, amount: 8000, booking_date: "2026-06-01" },
						{ correlated_event_id: 501, amount: 9000, booking_date: "2026-06-02" },
					]
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorPayable"
				params: { vendor_id: "v-gamma", booking_date: "2026-06-01", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-gamma", booking_date: "2026-06-02", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "SettlementClearing"
				params: { clearing_key: "v-gamma", period_ref: "2026-W23", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "BankMirror"
				params: { vendor_id: "v-gamma", vendor_currency: "INR" }
				views: { total_wired: 17000 }
			},
		]
	}

	reconciliation_t7_correction: {
		description: "T7 additive forward correction fixes over-counted booking and under-counted allotment without mutation (I6)"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 600
				payload: {
					vendor_id: "v-alpha", hotel_code: "TAJ-MUM", room_type: "DLX",
					business_date: "2026-06-05", rooms: 5, contract_id: "CTR-6",
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 601
				payload: {
					booking_ref: "BK-601", vendor_id: "v-alpha", hotel_code: "TAJ-MUM",
					room_type: "DLX", business_date: "2026-06-05", room_count: 2,
				}
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 602
				payload: { rows: [{ correlated_event_id: 601, room_count: 2 }] }
			},
			{
				flow:     "InventoryCorrection"
				event_id: 603
				payload: {
					correction_type: "over_counted_bookings",
					vendor_id: "v-alpha", hotel_code: "TAJ-MUM", room_type: "DLX",
					business_date: "2026-06-05", delta: 1, session_id: 9001,
				}
			},
			{
				flow:     "InventoryCorrection"
				event_id: 604
				payload: {
					correction_type: "under_counted_allotment",
					vendor_id: "v-alpha", hotel_code: "TAJ-MUM", room_type: "DLX",
					business_date: "2026-06-05", delta: 3, session_id: 9001,
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorAllotment"
				params: { vendor_id: "v-alpha", business_date: "2026-06-05", hotel_code: "TAJ-MUM", room_type: "DLX" }
				views: { net_allotment: 8 }
			},
			{
				account: "VendorInventory"
				params: { vendor_id: "v-alpha", business_date: "2026-06-05", hotel_code: "TAJ-MUM", room_type: "DLX" }
				views: { available: 7 }
			},
		]
	}

	contract_closed_rollup_and_idempotency: {
		description: "ContractClosed rolls up daily VendorPayable in USD; duplicate event_ids do not double-count"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 700
				payload: {
					booking_ref: "BK-700", legal_market: "US", vendor_id: "v-usd",
					correlated_event_id: 31, gross_collected: 10000, vendor_cost: 7000,
					markup_amount: 3000, tax_amount: 0, booking_date: "2026-06-01",
				}
			},
			// Duplicate replay of event_id 700 must be idempotent!
			{
				flow:     "BookingPaid"
				event_id: 700
				payload: {
					booking_ref: "BK-700", legal_market: "US", vendor_id: "v-usd",
					correlated_event_id: 31, gross_collected: 10000, vendor_cost: 7000,
					markup_amount: 3000, tax_amount: 0, booking_date: "2026-06-01",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 701
				payload: {
					booking_ref: "BK-701", legal_market: "US", vendor_id: "v-usd",
					correlated_event_id: 32, gross_collected: 8000, vendor_cost: 8000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-06-02",
				}
			},
			{
				flow:     "ContractClosed"
				event_id: 702
				payload: {
					vendor_id: "v-usd", contract_id: "CTR-USD-1", vendor_currency: "USD",
					reason: "offboarded",
					rows: [
						{ booking_date: "2026-06-01", amount: 7000 },
						{ booking_date: "2026-06-02", amount: 8000 },
					]
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorPayable"
				params: { vendor_id: "v-usd", booking_date: "2026-06-01", vendor_currency: "USD" }
				views: { net_balance: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-usd", booking_date: "2026-06-02", vendor_currency: "USD" }
				views: { net_balance: 0 }
			},
			{
				account: "ContractSettlementBalance"
				params: { contract_id: "CTR-USD-1", vendor_currency: "USD" }
				views: { net_balance: 15000 }
			},
		]
	}

	// =========================================================================
	// Tier 1 — Deep Functional Marketplace Scenarios
	// =========================================================================

	multi_market_netted_fx_batch: {
		description: "DE (19% VAT) + FR (20% VAT) both book INR vendor: isolated DE/FR legal books, pooled into ONE EUR->INR FXSettled batch"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1100
				payload: {
					booking_ref: "BK-DE-NET", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 101,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 720000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-15",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 1101
				payload: {
					booking_ref: "BK-FR-NET", legal_market: "FR", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 102,
					gross_collected: 15000, vendor_cost_sell: 12000, vendor_cost: 1080000,
					markup_amount: 2500, tax_amount: 500, booking_date: "2026-06-15",
				}
			},
			// Single Treasury FX batch covers €200.00 -> ₹18,000.00 across both DE and FR with €2.50 FX gain.
			{
				flow:     "FXSettled"
				event_id: 1102
				payload: {
					sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-15",
					booked_sell_amount: 20000, actual_sell_amount: 19750, buy_amount: 1800000,
					fx_gain_amount: 250,
				}
			},
		]
		assert_accounts: [
			{
				account: "PlatformRevenue"
				params: { legal_market: "DE", booking_date: "2026-06-15", sell_currency: "EUR" }
				views: { net_margin: 1681 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "DE", booking_date: "2026-06-15", tax_tier: "1900", sell_currency: "EUR" }
				views: { net_liability: 319 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "FR", booking_date: "2026-06-15", sell_currency: "EUR" }
				views: { net_margin: 2500 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "FR", booking_date: "2026-06-15", tax_tier: "2000", sell_currency: "EUR" }
				views: { net_liability: 500 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-taj", booking_date: "2026-06-15", vendor_currency: "INR" }
				views: { net_balance: 1800000 }
			},
			{
				account: "FXTransitSell"
				params: { sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-15" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitBuy"
				params: { vendor_currency: "INR", sell_currency: "EUR", booking_date: "2026-06-15" }
				views: { net_exposure: 0 }
			},
			{
				account: "FXGainLoss"
				params: { sell_currency: "EUR", booking_date: "2026-06-15" }
				views: { net_gain_loss: 250 }
			},
		]
	}

	tri_currency_single_vendor_payout: {
		description: "GB(GBP) + US(USD) + IN(INR) guests all book INR vendor -> aggregated into one INR SettlementRun"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1200
				payload: {
					booking_ref: "BK-TRI-GB", legal_market: "GB", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 1,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 840000,
					markup_amount: 1667, tax_amount: 333, booking_date: "2026-06-16",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 1201
				payload: {
					booking_ref: "BK-TRI-US", legal_market: "US", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 2,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 660000,
					markup_amount: 2000, tax_amount: 0, booking_date: "2026-06-16",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 1202
				payload: {
					booking_ref: "BK-TRI-IN", legal_market: "IN", vendor_id: "v-taj",
					correlated_event_id: 3,
					gross_collected: 600000, vendor_cost: 500000,
					markup_amount: 84746, tax_amount: 15254, booking_date: "2026-06-16",
				}
			},
			{
				flow:     "SettlementRun"
				event_id: 1203
				payload: {
					vendor_id: "v-taj", period_ref: "2026-W25", vendor_currency: "INR",
					rows: [
						{ correlated_event_id: 1200, amount: 840000, booking_date: "2026-06-16" },
						{ correlated_event_id: 1201, amount: 660000, booking_date: "2026-06-16" },
						{ correlated_event_id: 1202, amount: 500000, booking_date: "2026-06-16" },
					]
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorPayable"
				params: { vendor_id: "v-taj", booking_date: "2026-06-16", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "BankMirror"
				params: { vendor_id: "v-taj", vendor_currency: "INR" }
				views: { total_wired: 2000000 }
			},
		]
	}

	cross_currency_partial_cancellation: {
		description: "DE/EUR->INR booking cancelled with 50% penalty; remaining FX exposure settles cleanly to 0"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1300
				payload: {
					booking_ref: "BK-FX-PART", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 1,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 720000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-17",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 1301
				payload: {
					booking_ref: "BK-FX-PART", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 1300,
					refund_amount: 5000, vendor_refund_sell: 4000, vendor_refund_amount: 360000,
					markup_refund_amount: 840, tax_refund_amount: 160, booking_date: "2026-06-17",
				}
			},
			{
				flow:     "FXSettled"
				event_id: 1302
				payload: {
					sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-17",
					booked_sell_amount: 4000, actual_sell_amount: 4000, buy_amount: 360000,
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-FX-PART", legal_market: "DE", sell_currency: "EUR" }
				views: { collected: 10000, refunded: 5000, net_collected: 5000 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-taj", booking_date: "2026-06-17", vendor_currency: "INR" }
				views: { net_balance: 360000 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "DE", booking_date: "2026-06-17", sell_currency: "EUR" }
				views: { net_margin: 841 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "DE", booking_date: "2026-06-17", tax_tier: "1900", sell_currency: "EUR" }
				views: { net_liability: 159 }
			},
			{
				account: "FXTransitSell"
				params: { sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-17" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitBuy"
				params: { vendor_currency: "INR", sell_currency: "EUR", booking_date: "2026-06-17" }
				views: { net_exposure: 0 }
			},
		]
	}

	partial_penalty_cancellation: {
		description: "Late domestic cancellation retains 50% vendor fee and 50% platform margin + proportional GST"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1400
				payload: {
					booking_ref: "BK-PEN-1", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-06-18",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 1401
				payload: {
					booking_ref: "BK-PEN-1", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1400, refund_amount: 5000, vendor_refund_amount: 4000,
					markup_refund_amount: 848, tax_refund_amount: 152, booking_date: "2026-06-18",
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-PEN-1", legal_market: "IN", sell_currency: "INR" }
				views: { collected: 10000, refunded: 5000, net_collected: 5000 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-alpha", booking_date: "2026-06-18", vendor_currency: "INR" }
				views: { net_balance: 4000 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "IN", booking_date: "2026-06-18", sell_currency: "INR" }
				views: { net_margin: 847 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "IN", booking_date: "2026-06-18", tax_tier: "1800", sell_currency: "INR" }
				views: { net_liability: 153 }
			},
		]
	}

	sequential_multi_tranche_refunds_and_cap: {
		description: "Two sequential partial refunds exhaust collected balance; third 1-paise refund blocked by TB CreditsMustNotExceedDebits"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1500
				payload: {
					booking_ref: "BK-SEQ-1", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-06-19",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 1501
				payload: {
					booking_ref: "BK-SEQ-1", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1500, refund_amount: 4000, vendor_refund_amount: 3200,
					markup_refund_amount: 678, tax_refund_amount: 122, booking_date: "2026-06-19",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 1502
				payload: {
					booking_ref: "BK-SEQ-1", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1500, refund_amount: 6000, vendor_refund_amount: 4800,
					markup_refund_amount: 1017, tax_refund_amount: 183, booking_date: "2026-06-19",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 1503
				payload: {
					booking_ref: "BK-SEQ-1", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1500, refund_amount: 1, vendor_refund_amount: 0,
					markup_refund_amount: 1, tax_refund_amount: 0, booking_date: "2026-06-19",
				}
				expect_error: "TransferExceedsDebits"
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-SEQ-1", legal_market: "IN", sell_currency: "INR" }
				views: { collected: 10000, refunded: 10000, net_collected: 0 }
			},
		]
	}

	partial_hold_confirm_and_batch_fanout: {
		description: "Hold 3 rooms -> partial confirm 2 releases 1 back to available; batch confirm posts 2 holds in one event"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 1600
				payload: {
					vendor_id: "v-alpha", hotel_code: "H-PART", room_type: "STD",
					business_date: "2026-06-20", rooms: 10, contract_id: "C-16",
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 1601
				payload: {
					booking_ref: "BK-P1", vendor_id: "v-alpha", hotel_code: "H-PART",
					room_type: "STD", business_date: "2026-06-20", room_count: 3,
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 1602
				payload: {
					booking_ref: "BK-P2", vendor_id: "v-alpha", hotel_code: "H-PART",
					room_type: "STD", business_date: "2026-06-20", room_count: 2,
				}
			},
			// Batch confirm: partial post 2 of 3 on hold 1601 + full post (0 = full) on hold 1602!
			{
				flow:     "InventoryConfirmed"
				event_id: 1603
				payload: {
					rows: [
						{ correlated_event_id: 1601, room_count: 2 },
						{ correlated_event_id: 1602, room_count: 0 },
					]
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorInventory"
				params: { vendor_id: "v-alpha", business_date: "2026-06-20", hotel_code: "H-PART", room_type: "STD" }
				views: { available: 6, confirmed: 4, on_hold: 0 }
			},
		]
	}

	allotment_revocation_guard_under_holds_and_confirms: {
		description: "Cannot revoke rooms already held or confirmed; atomic linked rollback preserves VendorAllotment"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 1700
				payload: {
					vendor_id: "v-rev", hotel_code: "H-REV", room_type: "STD",
					business_date: "2026-06-21", rooms: 10, contract_id: "C-17",
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 1701
				payload: {
					booking_ref: "BK-R1", vendor_id: "v-rev", hotel_code: "H-REV",
					room_type: "STD", business_date: "2026-06-21", room_count: 3,
				}
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 1702
				payload: { rows: [{ correlated_event_id: 1701, room_count: 3 }] }
			},
			{
				flow:     "InventoryHeld"
				event_id: 1703
				payload: {
					booking_ref: "BK-R2", vendor_id: "v-rev", hotel_code: "H-REV",
					room_type: "STD", business_date: "2026-06-21", room_count: 4,
				}
			},
			// Only 3 rooms available; revoking 5 MUST fail and roll back VendorAllotment too!
			{
				flow:     "AllotmentRevoked"
				event_id: 1704
				payload: {
					vendor_id: "v-rev", hotel_code: "H-REV", room_type: "STD",
					business_date: "2026-06-21", rooms: 5, amendment_id: "AMD-BAD", correlated_event_id: 1700,
				}
				expect_error: "TransferExceedsCredits"
			},
			// Revoking 3 succeeds; then voiding hold 1703 restores 4 rooms to available while VendorAllotment stays 7.
			{
				flow:     "AllotmentRevoked"
				event_id: 1705
				payload: {
					vendor_id: "v-rev", hotel_code: "H-REV", room_type: "STD",
					business_date: "2026-06-21", rooms: 3, amendment_id: "AMD-OK", correlated_event_id: 1700,
				}
			},
			{
				flow:     "InventoryVoided"
				event_id: 1706
				payload: { rows: [{ correlated_event_id: 1703 }] }
			},
		]
		assert_accounts: [
			{
				account: "VendorAllotment"
				params: { vendor_id: "v-rev", business_date: "2026-06-21", hotel_code: "H-REV", room_type: "STD" }
				views: { net_allotment: 7 }
			},
			{
				account: "VendorInventory"
				params: { vendor_id: "v-rev", business_date: "2026-06-21", hotel_code: "H-REV", room_type: "STD" }
				// debits_posted = 3 confirmed + 3 revoked = 6; available = 10 - 6 - 0 = 4 (net booked = net_allotment 7 - avail 4 = 3)
				debits_posted: 6
				views: { available: 4, on_hold: 0 }
			},
		]
	}

	partial_multi_date_settlement_and_overpay_guard: {
		description: "Settle checked-out date Jun 01 leaving future Jun 15 payable; over-settlement by 1 paise rejected atomically"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1800
				payload: {
					booking_ref: "BK-SET-A", legal_market: "IN", vendor_id: "v-set",
					correlated_event_id: 1, gross_collected: 8000, vendor_cost: 8000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-06-01",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 1801
				payload: {
					booking_ref: "BK-SET-B", legal_market: "IN", vendor_id: "v-set",
					correlated_event_id: 2, gross_collected: 9000, vendor_cost: 9000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-06-15",
				}
			},
			{
				flow:     "SettlementRun"
				event_id: 1802
				payload: {
					vendor_id: "v-set", period_ref: "2026-W23", vendor_currency: "INR",
					rows: [{ correlated_event_id: 1800, amount: 8000, booking_date: "2026-06-01" }]
				}
			},
			// Over-settlement of Jun 15 by 1 paise must fail with SettlementClearing untouched!
			{
				flow:     "SettlementRun"
				event_id: 1803
				payload: {
					vendor_id: "v-set", period_ref: "2026-W24", vendor_currency: "INR",
					rows: [{ correlated_event_id: 1801, amount: 9001, booking_date: "2026-06-15" }]
				}
				expect_error: "TransferExceedsCredits"
			},
		]
		assert_accounts: [
			{
				account: "VendorPayable"
				params: { vendor_id: "v-set", booking_date: "2026-06-01", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-set", booking_date: "2026-06-15", vendor_currency: "INR" }
				views: { net_balance: 9000 }
			},
			{
				account: "SettlementClearing"
				params: { clearing_key: "v-set", period_ref: "2026-W24", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
		]
	}

	multi_slab_gst_same_day: {
		description: "India 12% (1200 bps) and 18% (1800 bps) GST tiers on the same day segregate into separate TaxPayable accounts"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 1900
				payload: {
					booking_ref: "BK-GST-12", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 1, gross_collected: 5000, vendor_cost: 4000,
					markup_amount: 893, tax_amount: 107, booking_date: "2026-06-22", tax_rate_bps: 1200,
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 1901
				payload: {
					booking_ref: "BK-GST-18", legal_market: "IN", vendor_id: "v-alpha",
					correlated_event_id: 2, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-06-22", tax_rate_bps: 1800,
				}
			},
		]
		assert_accounts: [
			{
				account: "TaxPayable"
				params: { legal_market: "IN", booking_date: "2026-06-22", tax_tier: "1200", sell_currency: "INR" }
				views: { net_liability: 107 }
			},
			{
				account: "TaxPayable"
				params: { legal_market: "IN", booking_date: "2026-06-22", tax_tier: "1800", sell_currency: "INR" }
				views: { net_liability: 305 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "IN", booking_date: "2026-06-22", sell_currency: "INR" }
				views: { net_margin: 2588 }
			},
		]
	}

	// =========================================================================
	// Tier 2 — Advanced Marketplace Flows (Atomic Multi-Night, Contract Payout,
	// Goodwill Subsidy, Vendor Clawback, Chargeback Disputes, Post-FX Refunds)
	// =========================================================================

	atomic_multi_night_hold_rollback_and_confirm: {
		description: "3-night stay fails atomically when night 3 is sold out (0 partial holds); succeeds and confirms all 3 once loaded"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 2000
				payload: { vendor_id: "v-mn", hotel_code: "H-MN", room_type: "STD", business_date: "2026-07-01", rooms: 2, contract_id: "C-MN" }
			},
			{
				flow:     "AllotmentLoaded"
				event_id: 2001
				payload: { vendor_id: "v-mn", hotel_code: "H-MN", room_type: "STD", business_date: "2026-07-02", rooms: 2, contract_id: "C-MN" }
			},
			// Night 3 (2026-07-03) has 0 rooms -> atomic MultiNightHeld must roll back nights 1 & 2!
			{
				flow:     "MultiNightHeld"
				event_id: 2002
				payload: {
					booking_ref: "BK-MN-FAIL", vendor_id: "v-mn", hotel_code: "H-MN", room_type: "STD",
					nights: [
						{ night_index: 1, business_date: "2026-07-01", room_count: 1 },
						{ night_index: 2, business_date: "2026-07-02", room_count: 1 },
						{ night_index: 3, business_date: "2026-07-03", room_count: 1 },
					]
				}
				expect_error: "TransferExceedsCredits"
			},
			// Load night 3 now -> MultiNightHeld succeeds across all 3 nights atomically -> MultiNightConfirmed posts all 3!
			{
				flow:     "AllotmentLoaded"
				event_id: 2003
				payload: { vendor_id: "v-mn", hotel_code: "H-MN", room_type: "STD", business_date: "2026-07-03", rooms: 2, contract_id: "C-MN" }
			},
			{
				flow:     "MultiNightHeld"
				event_id: 2004
				payload: {
					booking_ref: "BK-MN-OK", vendor_id: "v-mn", hotel_code: "H-MN", room_type: "STD",
					nights: [
						{ night_index: 1, business_date: "2026-07-01", room_count: 1 },
						{ night_index: 2, business_date: "2026-07-02", room_count: 1 },
						{ night_index: 3, business_date: "2026-07-03", room_count: 1 },
					]
				}
			},
			{
				flow:     "MultiNightConfirmed"
				event_id: 2005
				payload: {
					hold_event_id: 2004,
					nights: [
						{ night_index: 1, room_count: 1 },
						{ night_index: 2, room_count: 1 },
						{ night_index: 3, room_count: 1 },
					]
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorInventory"
				params: { vendor_id: "v-mn", business_date: "2026-07-01", hotel_code: "H-MN", room_type: "STD" }
				views: { available: 1, confirmed: 1, on_hold: 0 }
			},
			{
				account: "VendorInventory"
				params: { vendor_id: "v-mn", business_date: "2026-07-02", hotel_code: "H-MN", room_type: "STD" }
				views: { available: 1, confirmed: 1, on_hold: 0 }
			},
			{
				account: "VendorInventory"
				params: { vendor_id: "v-mn", business_date: "2026-07-03", hotel_code: "H-MN", room_type: "STD" }
				views: { available: 1, confirmed: 1, on_hold: 0 }
			},
		]
	}

	contract_closed_and_final_balance_settled: {
		description: "ContractClosed rolls up balances -> over-settlement blocked -> ContractBalanceSettled zeroes both accounts"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 2100
				payload: {
					booking_ref: "BK-CC-1", legal_market: "US", vendor_id: "v-close",
					correlated_event_id: 1, gross_collected: 7000, vendor_cost: 7000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-07-01",
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 2101
				payload: {
					booking_ref: "BK-CC-2", legal_market: "US", vendor_id: "v-close",
					correlated_event_id: 2, gross_collected: 8000, vendor_cost: 8000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-07-02",
				}
			},
			{
				flow:     "ContractClosed"
				event_id: 2102
				payload: {
					vendor_id: "v-close", contract_id: "CTR-CLOSE-1", vendor_currency: "USD",
					reason: "superseded",
					rows: [
						{ booking_date: "2026-07-01", amount: 7000 },
						{ booking_date: "2026-07-02", amount: 8000 },
					]
				}
			},
			// Over-settling ContractSettlementBalance fails DebitsMustNotExceedCredits!
			{
				flow:     "ContractBalanceSettled"
				event_id: 2103
				payload: {
					vendor_id: "v-close", contract_id: "CTR-CLOSE-1", period_ref: "FINAL-BAD",
					vendor_currency: "USD", amount: 15001,
				}
				expect_error: "TransferExceedsCredits"
			},
			// Exact closing settlement zeroes ContractSettlementBalance & SettlementClearing!
			{
				flow:     "ContractBalanceSettled"
				event_id: 2104
				payload: {
					vendor_id: "v-close", contract_id: "CTR-CLOSE-1", period_ref: "FINAL-2026",
					vendor_currency: "USD", amount: 15000,
				}
			},
		]
		assert_accounts: [
			{
				account: "ContractSettlementBalance"
				params: { contract_id: "CTR-CLOSE-1", vendor_currency: "USD" }
				views: { net_balance: 0 }
			},
			{
				account: "SettlementClearing"
				params: { clearing_key: "CTR-CLOSE-1", period_ref: "FINAL-2026", vendor_currency: "USD" }
				views: { net_balance: 0 }
			},
			{
				account: "BankMirror"
				params: { vendor_id: "v-close", vendor_currency: "USD" }
				views: { total_wired: 15000 }
			},
		]
	}

	goodwill_subsidy_and_post_payout_clawback: {
		description: "Non-refundable goodwill refund hits PlatformSubsidy; post-payout cancel creates VendorReceivable offset against next payout"
		steps: [
			// Part A: Non-refundable booking -> platform absorbs 8000 via PlatformSubsidy while vendor keeps 8000!
			{
				flow:     "BookingPaid"
				event_id: 2200
				payload: {
					booking_ref: "BK-NRF-1", legal_market: "IN", vendor_id: "v-nrf",
					correlated_event_id: 1, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-07-05",
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 2201
				payload: {
					booking_ref: "BK-NRF-1", legal_market: "IN", vendor_id: "v-nrf",
					correlated_event_id: 2200, refund_amount: 10000, vendor_refund_amount: 0,
					subsidy_amount: 8000, markup_refund_amount: 1695, tax_refund_amount: 305,
					booking_date: "2026-07-05",
				}
			},
			// Part B: Booking paid & settled to vendor -> then cancelled with clawback_vendor=true -> VendorReceivable!
			{
				flow:     "BookingPaid"
				event_id: 2210
				payload: {
					booking_ref: "BK-CLAW-1", legal_market: "IN", vendor_id: "v-claw",
					correlated_event_id: 2, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 1695, tax_amount: 305, booking_date: "2026-07-06",
				}
			},
			{
				flow:     "SettlementRun"
				event_id: 2211
				payload: {
					vendor_id: "v-claw", period_ref: "2026-W27", vendor_currency: "INR",
					rows: [{ correlated_event_id: 2210, amount: 8000, booking_date: "2026-07-06" }]
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 2212
				payload: {
					booking_ref: "BK-CLAW-1", legal_market: "IN", vendor_id: "v-claw",
					correlated_event_id: 2210, refund_amount: 10000, vendor_refund_amount: 8000,
					markup_refund_amount: 1695, tax_refund_amount: 305, clawback_vendor: true,
					booking_date: "2026-07-06",
				}
			},
			// Next week vendor earns 12000 -> offset 8000 clawback -> wire net 4000!
			{
				flow:     "BookingPaid"
				event_id: 2213
				payload: {
					booking_ref: "BK-CLAW-2", legal_market: "IN", vendor_id: "v-claw",
					correlated_event_id: 3, gross_collected: 12000, vendor_cost: 12000,
					markup_amount: 0, tax_amount: 0, booking_date: "2026-07-13",
				}
			},
			{
				flow:     "VendorClawbackOffset"
				event_id: 2214
				payload: {
					vendor_id: "v-claw", booking_date: "2026-07-13", vendor_currency: "INR", amount: 8000,
				}
			},
			{
				flow:     "SettlementRun"
				event_id: 2215
				payload: {
					vendor_id: "v-claw", period_ref: "2026-W28", vendor_currency: "INR",
					rows: [{ correlated_event_id: 2213, amount: 4000, booking_date: "2026-07-13" }]
				}
			},
		]
		assert_accounts: [
			{
				account: "VendorPayable"
				params: { vendor_id: "v-nrf", booking_date: "2026-07-05", vendor_currency: "INR" }
				views: { net_balance: 8000 }
			},
			{
				account: "PlatformSubsidy"
				params: { legal_market: "IN", booking_date: "2026-07-05", sell_currency: "INR" }
				views: { total_subsidy: 8000 }
			},
			{
				account: "PlatformRevenue"
				params: { legal_market: "IN", booking_date: "2026-07-05", sell_currency: "INR" }
				views: { net_margin: 0 }
			},
			{
				account: "VendorReceivable"
				params: { vendor_id: "v-claw", vendor_currency: "INR" }
				views: { owed_by_vendor: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-claw", booking_date: "2026-07-13", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "BankMirror"
				params: { vendor_id: "v-claw", vendor_currency: "INR" }
				views: { total_wired: 12000 } // 8000 (W27) + 4000 net (W28)
			},
		]
	}

	chargeback_dispute_won_and_lost: {
		description: "DisputeOpened->DisputeWon clears pending reserve with 0 loss; DisputeLost posts principal + fee and credits CustomerCollected"
		steps: [
			// Booking 1: Dispute won -> 0 loss
			{
				flow:     "BookingPaid"
				event_id: 2300
				payload: {
					booking_ref: "BK-CB-WON", legal_market: "US", vendor_id: "v-us",
					correlated_event_id: 1, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 2000, tax_amount: 0, booking_date: "2026-07-10",
				}
			},
			{
				flow:     "DisputeOpened"
				event_id: 2301
				payload: { booking_ref: "BK-CB-WON", legal_market: "US", disputed_amount: 10000, booking_date: "2026-07-10" }
			},
			{
				flow:     "DisputeWon"
				event_id: 2302
				payload: { legal_market: "US", dispute_event_id: 2301 }
			},
			// Booking 2: Dispute lost with $15.00 network fee -> ChargebackLoss = 11500
			{
				flow:     "BookingPaid"
				event_id: 2310
				payload: {
					booking_ref: "BK-CB-LOST", legal_market: "US", vendor_id: "v-us",
					correlated_event_id: 2, gross_collected: 10000, vendor_cost: 8000,
					markup_amount: 2000, tax_amount: 0, booking_date: "2026-07-10",
				}
			},
			{
				flow:     "DisputeOpened"
				event_id: 2311
				payload: { booking_ref: "BK-CB-LOST", legal_market: "US", disputed_amount: 10000, booking_date: "2026-07-10" }
			},
			{
				flow:     "DisputeLost"
				event_id: 2312
				payload: {
					booking_ref: "BK-CB-LOST", legal_market: "US", dispute_event_id: 2311,
					disputed_amount: 10000, fee_amount: 1500, booking_date: "2026-07-10",
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-CB-WON", legal_market: "US", sell_currency: "USD" }
				views: { net_collected: 10000 }
			},
			{
				account: "DisputeReserve"
				params: { booking_ref: "BK-CB-WON", legal_market: "US", sell_currency: "USD" }
				views: { in_dispute: 0, net_balance: 0 }
			},
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-CB-LOST", legal_market: "US", sell_currency: "USD" }
				views: { collected: 10000, refunded: 10000, net_collected: 0 }
			},
			{
				account: "DisputeReserve"
				params: { booking_ref: "BK-CB-LOST", legal_market: "US", sell_currency: "USD" }
				views: { in_dispute: 0, net_balance: 0 }
			},
			{
				account: "ChargebackLoss"
				params: { legal_market: "US", booking_date: "2026-07-10", sell_currency: "USD" }
				views: { pending_exposure: 0, total_loss: 11500 }
			},
			{
				account: "ChargebackFeeMirror"
				params: { legal_market: "US", sell_currency: "USD" }
				views: { total_fees: 1500 }
			},
		]
	}

	post_fx_settlement_cancellation_and_slippage: {
		description: "DE/EUR->INR booking settled by Treasury on Jun 10, cancelled on Jun 12 -> FXRefundTransit -> FXRefundSettled with €1.50 slippage loss"
		steps: [
			{
				flow:     "BookingPaid"
				event_id: 2400
				payload: {
					booking_ref: "BK-PFX-1", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 1,
					gross_collected: 10000, vendor_cost_sell: 8000, vendor_cost: 720000,
					markup_amount: 1681, tax_amount: 319, booking_date: "2026-06-10",
				}
			},
			{
				flow:     "FXSettled"
				event_id: 2401
				payload: {
					sell_currency: "EUR", vendor_currency: "INR", booking_date: "2026-06-10",
					booked_sell_amount: 8000, actual_sell_amount: 8000, buy_amount: 720000,
				}
			},
			// Cancellation 2 days later after FXTransit was already zeroed -> routes through FXRefundTransit on fx_date=2026-06-12!
			{
				flow:     "BookingCancelled"
				event_id: 2402
				payload: {
					booking_ref: "BK-PFX-1", legal_market: "DE", vendor_id: "v-taj",
					vendor_currency: "INR", correlated_event_id: 2400,
					refund_amount: 10000, vendor_refund_sell: 8000, vendor_refund_amount: 720000,
					markup_refund_amount: 1681, tax_refund_amount: 319,
					post_fx_settlement: true, booking_date: "2026-06-10", fx_date: "2026-06-12",
				}
			},
			// Treasury sells returned ₹7,200.00 back for €78.50 -> €1.50 realized FX loss!
			{
				flow:     "FXRefundSettled"
				event_id: 2403
				payload: {
					sell_currency: "EUR", vendor_currency: "INR", fx_date: "2026-06-12",
					booked_sell_amount: 8000, actual_sell_amount: 7850, buy_amount: 720000,
					fx_loss_amount: 150,
				}
			},
		]
		assert_accounts: [
			{
				account: "CustomerCollected"
				params: { booking_ref: "BK-PFX-1", legal_market: "DE", sell_currency: "EUR" }
				views: { net_collected: 0 }
			},
			{
				account: "VendorPayable"
				params: { vendor_id: "v-taj", booking_date: "2026-06-10", vendor_currency: "INR" }
				views: { net_balance: 0 }
			},
			{
				account: "FXRefundTransitSell"
				params: { sell_currency: "EUR", vendor_currency: "INR", fx_date: "2026-06-12" }
				views: { net_deficit: 0 }
			},
			{
				account: "FXRefundTransitBuy"
				params: { vendor_currency: "INR", sell_currency: "EUR", fx_date: "2026-06-12" }
				views: { net_pool: 0 }
			},
			{
				account: "FXGainLoss"
				params: { sell_currency: "EUR", booking_date: "2026-06-12" }
				views: { net_gain_loss: -150 }
			},
		]
	}
}
