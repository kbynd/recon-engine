package b2btravel

scenarios: {
	// 1. Two travel agents compete for rooms from one supplier; third agent overbooking is blocked by TigerBeetle
	multi_agent_competing_for_supplier_inventory: {
		description: "MakeMyTrip B2B and Yatra Corporate book rooms from Taj Hotels; a 3rd overbooking hold fails atomically"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 1001
				payload: {
					supplier_id:   "sup-taj"
					hotel_code:    "TAJ-GOA"
					room_type:     "DELUXE"
					business_date: "2026-12-28"
					rooms:         5
					contract_id:   "CTR-TAJ-2026"
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 1002
				payload: {
					booking_ref:   "BKG-MMT-01"
					agent_id:      "agt-mmt"
					supplier_id:   "sup-taj"
					hotel_code:    "TAJ-GOA"
					room_type:     "DELUXE"
					business_date: "2026-12-28"
					room_count:    3
				}
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 1003
				payload: {
					rows: [{ correlated_event_id: 1002 }]
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 1004
				payload: {
					booking_ref:   "BKG-YATRA-01"
					agent_id:      "agt-yatra"
					supplier_id:   "sup-taj"
					hotel_code:    "TAJ-GOA"
					room_type:     "DELUXE"
					business_date: "2026-12-28"
					room_count:    2
				}
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 1005
				payload: {
					rows: [{ correlated_event_id: 1004 }]
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 1006
				payload: {
					booking_ref:   "BKG-EXP-OVERBOOK"
					agent_id:      "agt-expedia"
					supplier_id:   "sup-taj"
					hotel_code:    "TAJ-GOA"
					room_type:     "DELUXE"
					business_date: "2026-12-28"
					room_count:    1
				}
				expect_error: "TransferExceedsCredits"
			},
		]
		assert_accounts: [
			{
				account: "SupplierInventory"
				params: { supplier_id: "sup-taj", business_date: "2026-12-28", hotel_code: "TAJ-GOA", room_type: "DELUXE" }
				views: { available: 0, confirmed: 5, on_hold: 0 }
			},
			{
				account: "AgentSupplierBookings"
				params: { agent_id: "agt-mmt", supplier_id: "sup-taj", business_date: "2026-12-28", hotel_code: "TAJ-GOA", room_type: "DELUXE" }
				views: { confirmed_rooms: 3, held_rooms: 0 }
			},
			{
				account: "AgentSupplierBookings"
				params: { agent_id: "agt-yatra", supplier_id: "sup-taj", business_date: "2026-12-28", hotel_code: "TAJ-GOA", room_type: "DELUXE" }
				views: { confirmed_rooms: 2, held_rooms: 0 }
			},
		]
	}

	// 2. Prepaid Agent Wallet hard-enforces credit limit, splits commission + supplier payable + margin + tax
	agent_wallet_credit_limit_and_commission: {
		description: "Prepaid agent books within deposit limit; a 2nd booking exceeding remaining wallet balance is rejected atomically"
		steps: [
			{
				flow:     "AgentWalletFunded"
				event_id: 2001
				payload: {
					agent_id:     "agt-mmt"
					legal_market: "IN"
					amount:       1500000 // INR 15,000.00
					funding_ref:  "WIRE-MMT-001"
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 2002
				payload: {
					booking_ref:         "BKG-MMT-101"
					agent_id:            "agt-mmt"
					supplier_id:         "sup-taj"
					legal_market:        "IN"
					supplier_currency:   "INR"
					payment_mode:        "wallet"
					correlated_event_id: 2002
					gross_charged:       1118000 // 8500 supplier + 1000 agent comm + 1000 markup + 680 tax? Wait: 850000+100000+100000+68000 = 1118000
					supplier_cost:       850000
					agent_commission:    100000
					platform_markup:     100000
					tax_amount:          68000
					booking_date:        "2026-12-24"
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 2003
				payload: {
					booking_ref:         "BKG-MMT-102-OVERLIMIT"
					agent_id:            "agt-mmt"
					supplier_id:         "sup-taj"
					legal_market:        "IN"
					supplier_currency:   "INR"
					payment_mode:        "wallet"
					correlated_event_id: 2003
					gross_charged:       1118000 // exceeds remaining 382,000 paise
					supplier_cost:       850000
					agent_commission:    100000
					platform_markup:     100000
					tax_amount:          68000
					booking_date:        "2026-12-24"
				}
				expect_error: "TransferExceedsCredits"
			},
			{
				flow:     "AgentCommissionPaid"
				event_id: 2004
				payload: {
					agent_id:     "agt-mmt"
					legal_market: "IN"
					amount:       100000
					payout_ref:   "COMM-MMT-DEC"
				}
			},
		]
		assert_accounts: [
			{
				account: "AgentWallet"
				params: { agent_id: "agt-mmt", legal_market: "IN", sell_currency: "INR" }
				views: { available_balance: 382000, total_funded: 1500000, total_spent: 1118000 }
			},
			{
				account: "AgentCommissionPayable"
				params: { agent_id: "agt-mmt", legal_market: "IN", sell_currency: "INR" }
				views: { payable: 0, total_earned: 100000, total_paid: 100000 }
			},
			{
				account: "SupplierPayable"
				params: { supplier_id: "sup-taj", booking_date: "2026-12-24", supplier_currency: "INR" }
				views: { net_balance: 850000 }
			},
			{
				account: "PaymentGatewayMirror"
				params: { legal_market: "IN", sell_currency: "INR" }
				views: { net_balance: 0 }
			},
		]
	}

	// 3. Atomic cancellation releases rooms AND refunds wallet; double-cancellation is blocked atomically!
	atomic_cancel_blocks_double_refund: {
		description: "Cancelling a confirmed booking releases rooms back to supplier and refunds agent wallet; a duplicate cancel is rejected"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 3001
				payload: {
					supplier_id:   "sup-marriott"
					hotel_code:    "MAR-BER"
					room_type:     "KING"
					business_date: "2026-12-29"
					rooms:         4
					contract_id:   "CTR-MAR-2026"
				}
			},
			{
				flow:     "AgentWalletFunded"
				event_id: 3002
				payload: {
					agent_id:     "agt-der"
					legal_market: "DE"
					amount:       100000
					funding_ref:  "SEPA-DER-01"
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 3003
				payload: {
					booking_ref:   "BKG-DER-01"
					agent_id:      "agt-der"
					supplier_id:   "sup-marriott"
					hotel_code:    "MAR-BER"
					room_type:     "KING"
					business_date: "2026-12-29"
					room_count:    2
				}
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 3004
				payload: {
					rows: [{ correlated_event_id: 3003 }]
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 3005
				payload: {
					booking_ref:         "BKG-DER-01"
					agent_id:            "agt-der"
					supplier_id:         "sup-marriott"
					legal_market:        "DE"
					supplier_currency:   "EUR"
					payment_mode:        "wallet"
					correlated_event_id: 3003
					gross_charged:       43800
					supplier_cost:       35000
					agent_commission:    3000
					platform_markup:     5000
					tax_amount:          800
					booking_date:        "2026-12-24"
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 3006
				payload: {
					booking_ref:         "BKG-DER-01"
					agent_id:            "agt-der"
					supplier_id:         "sup-marriott"
					hotel_code:          "MAR-BER"
					room_type:           "KING"
					business_date:       "2026-12-29"
					rooms:               2
					legal_market:        "DE"
					supplier_currency:   "EUR"
					payment_mode:        "wallet"
					correlated_event_id: 3003
					gross_refunded:      43800
					supplier_refund:     35000
					commission_reversal: 3000
					markup_reversal:     5000
					tax_reversal:        800
					booking_date:        "2026-12-24"
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 3007
				payload: {
					booking_ref:         "BKG-DER-01"
					agent_id:            "agt-der"
					supplier_id:         "sup-marriott"
					hotel_code:          "MAR-BER"
					room_type:           "KING"
					business_date:       "2026-12-29"
					rooms:               2
					legal_market:        "DE"
					supplier_currency:   "EUR"
					payment_mode:        "wallet"
					correlated_event_id: 3003
					gross_refunded:      43800
					supplier_refund:     35000
					commission_reversal: 3000
					markup_reversal:     5000
					tax_reversal:        800
					booking_date:        "2026-12-24"
				}
				expect_error: "TransferExceedsCredits"
			},
		]
		assert_accounts: [
			{
				account: "SupplierInventory"
				params: { supplier_id: "sup-marriott", business_date: "2026-12-29", hotel_code: "MAR-BER", room_type: "KING" }
				views: { available: 4, confirmed: 2 }
			},
			{
				account: "AgentSupplierBookings"
				params: { agent_id: "agt-der", supplier_id: "sup-marriott", business_date: "2026-12-29", hotel_code: "MAR-BER", room_type: "KING" }
				views: { confirmed_rooms: 0, gross_booked: 2, cancelled_rooms: 2 }
			},
			{
				account: "AgentWallet"
				params: { agent_id: "agt-der", legal_market: "DE", sell_currency: "EUR" }
				views: { available_balance: 100000 }
			},
		]
	}

	// 4. Cross-currency B2B booking (UK Agent in GBP booking European Supplier in EUR) + FX Settlement + Supplier Settlement
	cross_currency_uk_agent_eur_supplier_and_settlement: {
		description: "UK Agent pays in GBP for a Marriott EUR room; Treasury settles FX with gain and settles supplier in EUR"
		steps: [
			{
				flow:     "AgentWalletFunded"
				event_id: 4001
				payload: {
					agent_id:     "agt-thomascook"
					legal_market: "GB"
					amount:       500000
					funding_ref:  "FPS-TC-01"
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 4002
				payload: {
					booking_ref:         "BKG-TC-EUR-01"
					agent_id:            "agt-thomascook"
					supplier_id:         "sup-marriott"
					legal_market:        "GB"
					supplier_currency:   "EUR"
					payment_mode:        "wallet"
					correlated_event_id: 4002
					gross_charged:       24400 // GBP 244.00
					supplier_cost:       20000 // EUR 200.00
					supplier_cost_sell:  17500 // GBP 175.00
					agent_commission:    2500  // GBP 25.00
					platform_markup:     3500  // GBP 35.00
					tax_amount:          900   // GBP 9.00
					booking_date:        "2026-12-24"
				}
			},
			{
				flow:     "FXSettled"
				event_id: 4003
				payload: {
					sell_currency:      "GBP"
					supplier_currency:  "EUR"
					fx_date:            "2026-12-24"
					booked_sell_amount: 17500
					actual_sell_amount: 17200
					buy_amount:         20000
					fx_gain_amount:     300
					fx_loss_amount:     0
				}
			},
			{
				flow:     "SupplierSettlementRun"
				event_id: 4004
				payload: {
					supplier_id:       "sup-marriott"
					contract_id:       "CTR-MAR-2026"
					period_ref:        "2026-12-W4"
					supplier_currency: "EUR"
					rows: [{ correlated_event_id: 4002, amount: 20000, booking_date: "2026-12-24" }]
				}
			},
		]
		assert_accounts: [
			{
				account: "FXTransitSell"
				params: { sell_currency: "GBP", supplier_currency: "EUR", booking_date: "2026-12-24" }
				views: { net_balance: 0 }
			},
			{
				account: "FXTransitBuy"
				params: { supplier_currency: "EUR", sell_currency: "GBP", booking_date: "2026-12-24" }
				views: { net_exposure: 0 }
			},
			{
				account: "FXGainLoss"
				params: { sell_currency: "GBP", supplier_currency: "EUR", booking_date: "2026-12-24" }
				views: { net_gain: 300 }
			},
			{
				account: "SupplierPayable"
				params: { supplier_id: "sup-marriott", booking_date: "2026-12-24", supplier_currency: "EUR" }
				views: { net_balance: 0, total_accrued: 20000, total_settled: 20000 }
			},
			{
				account: "SupplierBankMirror"
				params: { supplier_id: "sup-marriott", supplier_currency: "EUR" }
				views: { total_wired: 20000 }
			},
			{
				account: "SettlementClearing"
				params: { clearing_key: "CTR-MAR-2026", period_ref: "2026-12-W4", supplier_currency: "EUR" }
				views: { net_balance: 0 }
			},
		]
	}

	// 5. Post-FX, Post-Supplier-Settlement, and Post-Commission-Payout Cancellation routes to clawbacks & FXRefundTransit cleanly
	post_settlement_and_post_commission_cancellation: {
		description: "Cancelling a cross-FX booking after FX settlement, supplier wire, and agent commission payout records SupplierReceivable, AgentCommissionClawback, and FXRefundTransit pools"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 5001
				payload: {
					supplier_id:   "sup-marriott"
					hotel_code:    "MAR-PAR"
					room_type:     "DELUXE"
					business_date: "2026-12-30"
					rooms:         4
					contract_id:   "CTR-MAR-2026"
				}
			},
			{
				flow:     "AgentWalletFunded"
				event_id: 5002
				payload: {
					agent_id:     "agt-thomascook"
					legal_market: "GB"
					amount:       500000
					funding_ref:  "FPS-TC-02"
				}
			},
			{
				flow:     "InventoryHeld"
				event_id: 5003
				payload: {
					booking_ref:   "BKG-TC-POST"
					agent_id:      "agt-thomascook"
					supplier_id:   "sup-marriott"
					hotel_code:    "MAR-PAR"
					room_type:     "DELUXE"
					business_date: "2026-12-30"
					room_count:    2
				}
			},
			{
				flow:     "InventoryConfirmed"
				event_id: 5004
				payload: {
					rows: [{ correlated_event_id: 5003 }]
				}
			},
			{
				flow:     "BookingPaid"
				event_id: 5005
				payload: {
					booking_ref:         "BKG-TC-POST"
					agent_id:            "agt-thomascook"
					supplier_id:         "sup-marriott"
					legal_market:        "GB"
					supplier_currency:   "EUR"
					payment_mode:        "wallet"
					correlated_event_id: 5003
					gross_charged:       24400
					supplier_cost:       20000
					supplier_cost_sell:  17500
					agent_commission:    2500
					platform_markup:     3500
					tax_amount:          900
					booking_date:        "2026-12-24"
				}
			},
			{
				flow:     "FXSettled"
				event_id: 5006
				payload: {
					sell_currency:      "GBP"
					supplier_currency:  "EUR"
					fx_date:            "2026-12-24"
					booked_sell_amount: 17500
					actual_sell_amount: 17500
					buy_amount:         20000
				}
			},
			{
				flow:     "SupplierSettlementRun"
				event_id: 5007
				payload: {
					supplier_id:       "sup-marriott"
					contract_id:       "CTR-MAR-2026"
					period_ref:        "2026-12-W4"
					supplier_currency: "EUR"
					rows: [{ correlated_event_id: 5005, amount: 20000, booking_date: "2026-12-24" }]
				}
			},
			{
				flow:     "AgentCommissionPaid"
				event_id: 5008
				payload: {
					agent_id:     "agt-thomascook"
					legal_market: "GB"
					amount:       2500
					payout_ref:   "COMM-TC-01"
				}
			},
			{
				flow:     "BookingCancelled"
				event_id: 5009
				payload: {
					booking_ref:              "BKG-TC-POST"
					agent_id:                 "agt-thomascook"
					supplier_id:              "sup-marriott"
					hotel_code:               "MAR-PAR"
					room_type:                "DELUXE"
					business_date:            "2026-12-30"
					rooms:                    2
					legal_market:             "GB"
					supplier_currency:        "EUR"
					payment_mode:             "wallet"
					correlated_event_id:      5003
					gross_refunded:           24400
					supplier_refund:          20000
					supplier_refund_sell:     17500
					commission_reversal:      2500
					markup_reversal:          3500
					tax_reversal:             900
					post_supplier_settlement: true
					post_fx_settlement:       true
					post_commission_payout:   true
					booking_date:             "2026-12-24"
				}
			},
		]
		assert_accounts: [
			{
				account: "SupplierReceivable"
				params: { supplier_id: "sup-marriott", supplier_currency: "EUR" }
				views: { owed_by_supplier: 20000 }
			},
			{
				account: "AgentCommissionClawback"
				params: { agent_id: "agt-thomascook", legal_market: "GB", sell_currency: "GBP" }
				views: { owed_by_agent: 2500 }
			},
			{
				account: "FXRefundTransitSell"
				params: { sell_currency: "GBP", supplier_currency: "EUR", booking_date: "2026-12-24" }
				views: { net_deficit: 17500 }
			},
			{
				account: "FXRefundTransitBuy"
				params: { supplier_currency: "EUR", sell_currency: "GBP", booking_date: "2026-12-24" }
				views: { net_pool: 20000 }
			},
			{
				account: "AgentWallet"
				params: { agent_id: "agt-thomascook", legal_market: "GB", sell_currency: "GBP" }
				views: { available_balance: 500000 }
			},
			{
				account: "PaymentGatewayMirror"
				params: { legal_market: "GB", sell_currency: "GBP" }
				views: { net_balance: 0 }
			},
		]
	}

	// 6. Cutover Opening Balance Migration followed by live post-cutover cancellation, FX settlement, and supplier settlement
	opening_balance_migration_and_post_cutover_ops: {
		description: "Migrates pre-cutover inventory, agent balances, supplier payables, and open FX positions, then executes live post-cutover operations with all proofs passing"
		steps: [
			{
				flow:     "AllotmentLoaded"
				event_id: 6001
				payload: {
					supplier_id:   "sup-marriott"
					hotel_code:    "MAR-PAR"
					room_type:     "DELUXE"
					business_date: "2027-01-10"
					rooms:         10
					contract_id:   "CTR-MAR-2026"
				}
			},
			{
				flow:     "OpeningInventoryMigrated"
				event_id: 6002
				payload: {
					migration_batch: "CUTOVER-2026-12"
					agent_id:        "agt-thomascook"
					supplier_id:     "sup-marriott"
					hotel_code:      "MAR-PAR"
					room_type:       "DELUXE"
					business_date:   "2027-01-10"
					confirmed_rooms: 3
				}
			},
			{
				flow:     "OpeningAgentBalanceMigrated"
				event_id: 6003
				payload: {
					migration_batch:    "CUTOVER-2026-12"
					agent_id:           "agt-thomascook"
					legal_market:       "GB"
					wallet_balance:     250000
					commission_payable: 15000
				}
			},
			{
				flow:     "OpeningSupplierBalanceMigrated"
				event_id: 6004
				payload: {
					migration_batch:   "CUTOVER-2026-12"
					supplier_id:       "sup-marriott"
					supplier_currency: "EUR"
					booking_date:      "2026-12-24"
					payable_balance:   78000
				}
			},
			{
				flow:     "OpeningFXPositionMigrated"
				event_id: 6005
				payload: {
					migration_batch:   "CUTOVER-2026-12"
					legal_market:      "GB"
					supplier_currency: "EUR"
					booking_date:      "2026-12-24"
					sell_amount:       66000
					buy_amount:        78000
				}
			},
			// Post-cutover: Treasury settles the migrated FX exposure cleanly!
			{
				flow:     "FXSettled"
				event_id: 6006
				payload: {
					sell_currency:      "GBP"
					supplier_currency:  "EUR"
					fx_date:            "2026-12-24"
					booked_sell_amount: 66000
					actual_sell_amount: 65500
					buy_amount:         78000
					fx_gain_amount:     500
				}
			},
			// Post-cutover: Wire migrated SupplierPayable through SettlementClearing (I7)!
			{
				flow:     "SupplierSettlementRun"
				event_id: 6007
				payload: {
					supplier_id:       "sup-marriott"
					contract_id:       "CTR-MAR-2026"
					period_ref:        "2026-12-MIG"
					supplier_currency: "EUR"
					rows: [{ correlated_event_id: 6004, amount: 78000, booking_date: "2026-12-24" }]
				}
			},
		]
		assert_accounts: [
			{
				account: "SupplierInventory"
				params: { supplier_id: "sup-marriott", business_date: "2027-01-10", hotel_code: "MAR-PAR", room_type: "DELUXE" }
				views: { available: 7 }
			},
			{
				account: "AgentSupplierBookings"
				params: { agent_id: "agt-thomascook", supplier_id: "sup-marriott", business_date: "2027-01-10", hotel_code: "MAR-PAR", room_type: "DELUXE" }
				views: { confirmed_rooms: 3 }
			},
			{
				account: "AgentWallet"
				params: { agent_id: "agt-thomascook", legal_market: "GB", sell_currency: "GBP" }
				views: { available_balance: 250000 }
			},
			{
				account: "AgentCommissionPayable"
				params: { agent_id: "agt-thomascook", legal_market: "GB", sell_currency: "GBP" }
				views: { payable: 15000 }
			},
			{
				account: "MigrationEquitySell"
				params: { migration_batch: "CUTOVER-2026-12", legal_market: "GB", sell_currency: "GBP" }
				views: { net_seeded: 331000 } // 250000 wallet + 15000 comm + 66000 FX sell
			},
			{
				account: "SupplierPayable"
				params: { supplier_id: "sup-marriott", booking_date: "2026-12-24", supplier_currency: "EUR" }
				views: { net_balance: 0, total_settled: 78000 }
			},
			{
				account: "FXGainLoss"
				params: { sell_currency: "GBP", supplier_currency: "EUR", booking_date: "2026-12-24" }
				views: { net_gain: 500 }
			},
		]
	}
}
